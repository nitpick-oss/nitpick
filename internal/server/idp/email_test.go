package idp

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
	"github.com/nitpick-oss/nitpick/internal/server"
	"github.com/nitpick-oss/nitpick/internal/server/auth"
	"github.com/nitpick-oss/nitpick/internal/server/users"
)

func isBreakglass(name string) bool { return strings.EqualFold(name, "breakglass") }

func addAccount(t *testing.T, s *users.Store, hash, name, email string, locked bool) {
	t.Helper()
	req := users.NewInviteRequest{Email: email, Roles: []string{"read"}}
	if locked {
		req.Username = name
	}
	_, tok, err := s.CreateInvite(context.Background(), req, "password:admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RedeemInviteLocal(context.Background(), tok, name, hash); err != nil {
		t.Fatal(err)
	}
}

func TestAnInviteeCannotChooseTheEmailTheIDPVouchesFor(t *testing.T) {
	hash, err := auth.HashPassword("correct-horse-battery-staple")
	if err != nil {
		t.Fatal(err)
	}
	databasetest.Each(t, append(models(), users.Models()...), func(t *databasetest.Sub) {
		store := users.NewStore(t.DB).WithStaticUsers(isBreakglass)
		addAccount(t.T, store, hash, "ceo@example.com", "", false)
		addAccount(t.T, store, hash, "ceo", "", false)
		addAccount(t.T, store, hash, "cfo", "Mallory@Example.org", false)
		addAccount(t.T, store, hash, "locked", "", true)
		addAccount(t.T, store, hash, "locked@example.net", "", true)

		wired := newSite(t.T, t.DB, siteOptions{domain: "example.com", accounts: store, resolve: store.TrustedEmail})
		unwired := newSite(t.T, t.DB, siteOptions{domain: "example.com", accounts: store})
		for _, tc := range []struct {
			user, wired, unwired string // the address given, or "" for a refusal
		}{
			{"ceo@example.com", "", ""},
			{"ceo", "", ""},
			{"cfo", "mallory@example.org", ""},
			{"locked", "locked@example.com", ""},
			{"locked@example.net", "locked@example.net", ""},
			{"breakglass", "breakglass@example.com", "breakglass@example.com"},
		} {
			for name, side := range map[string]struct {
				s    *site
				want string
			}{"with a resolver": {wired, tc.wired}, "with none": {unwired, tc.unwired}} {
				c := side.s.browser()
				side.s.signIn(c, tc.user, "/ui/", "staff")
				p := newPKCE()
				_, q := side.s.authorize(c, authorizeQuery(p, nil))
				if side.want == "" {
					if q.Get("error") != "access_denied" || q.Get("code") != "" {
						t.Errorf("%s %s: answered %v, want a refusal", tc.user, name, q)
					}
					continue
				}
				status, tok := side.s.redeem(exchange(q.Get("code"), p), true)
				if status != 200 {
					t.Errorf("%s %s: token = %d %v, from %v", tc.user, name, status, tok, q)
					continue
				}
				claims := side.s.verify(tok["id_token"].(string))
				if claims["email"] != side.want || claims["email_verified"] != true {
					t.Errorf("%s %s: email = %v, want %s", tc.user, name, claims["email"], side.want)
				}
			}
		}
	})
}

func TestAnEmailThatCannotBeResolvedOrVerifiedGivesNoCode(t *testing.T) {
	for want, resolve := range map[string]func(context.Context, server.Identity) (string, bool, error){
		"server_error": func(context.Context, server.Identity) (string, bool, error) {
			return "alice@example.com", true, errors.New("the database is gone")
		},
		"access_denied": func(context.Context, server.Identity) (string, bool, error) {
			return "alice@example.com", false, nil
		},
	} {
		eachSite(t, siteOptions{domain: "example.com", resolve: resolve}, func(t *databasetest.Sub, s *site) {
			c := s.browser()
			s.signIn(c, "alice", "/ui/", "staff")
			_, q := s.authorize(c, authorizeQuery(newPKCE(), nil))
			if q.Get("error") != want || q.Get("code") != "" {
				t.Errorf("answered %v, want %s and no code", q, want)
			}
		})
	}
}
