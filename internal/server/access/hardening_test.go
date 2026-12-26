package access

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
	"github.com/nitpick-oss/nitpick/internal/server"
	"github.com/nitpick-oss/nitpick/internal/server/auth"
	"github.com/nitpick-oss/nitpick/internal/server/users"
)

func userModels() []any { return append(models(), users.Models()...) }

func userHash(t *testing.T) string {
	t.Helper()
	h, err := auth.HashPassword("correct-horse-battery-staple")
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// userAdmin is the component over real stores, with rules from the configuration file.
func userAdmin(t *databasetest.Sub, rules ...server.RoleRule) (*Component, *users.Store) {
	t.Helper()
	roles, err := server.NewRoleMap(rules)
	if err != nil {
		t.Fatal(err)
	}
	store := users.NewStore(t.DB)
	c := NewComponent(tokenStore(t), []server.Role{RoleAdmin, "insights"}, []string{"password"}, roles).
		WithUsers(UserAdminConfig{Store: store, LocalEnabled: true})
	return c, store
}

func redeem(s *users.Store, hash, locked, chosen string) (users.User, error) {
	_, tok, err := s.CreateInvite(bg, users.NewInviteRequest{Username: locked, Roles: []string{"insights"}}, "password:admin")
	if err != nil {
		return users.User{}, err
	}
	res, err := s.RedeemInviteLocal(bg, tok, chosen, hash)
	return res.User, err
}

func TestUnlockedInviteCannotClaimAUsernameWithExistingRoleRules(t *testing.T) {
	hash := userHash(t)
	databasetest.Each(t, userModels(), func(t *databasetest.Sub) {
		c, store := userAdmin(t,
			server.RoleRule{Roles: []server.Role{RoleAdmin}, Provider: "password", User: "root"},
			server.RoleRule{Roles: []server.Role{RoleAdmin}, Provider: "oidc", User: "elsewhere"})
		if _, err := c.store.Create(bg, Binding{Provider: "password", Kind: KindUser, Selector: "carol", Role: "admin"}, "x"); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"root", "ROOT", "carol", "Carol"} {
			if _, err := redeem(store, hash, "", name); !errors.Is(err, users.ErrUsernameTaken) {
				t.Errorf("an invitee choosing %q = %v, want ErrUsernameTaken", name, err)
			}
		}
		// Rule 10: a name no password rule holds is free, so the refusals are the rules'.
		for _, name := range []string{"dave", "elsewhere"} {
			if _, err := redeem(store, hash, "", name); err != nil {
				t.Errorf("an invitee choosing %q = %v, want an account", name, err)
			}
		}
		for _, name := range []string{"root", "carol"} {
			if u, err := redeem(store, hash, name, ""); err != nil || u.Username != name {
				t.Errorf("an invite locked to %q = %+v, %v, want an account", name, u, err)
			}
		}
	})
}

func TestAUsernameThatCannotBeCheckedAgainstTheRulesIsRefused(t *testing.T) {
	hash := userHash(t)
	databasetest.Each(t, users.Models(), func(t *databasetest.Sub) {
		boom := errors.New("boom")
		store := users.NewStore(t.DB).WithReservedUsernames(func(context.Context, *gorm.DB, string) (bool, error) { return false, boom })
		if _, err := redeem(store, hash, "", "dave"); !errors.Is(err, boom) {
			t.Errorf("redeeming with a check that fails = %v, want its error", err)
		}
	})
}

// ownedTokens makes two tokens of owner's, one of another person's and one by hand, and
// returns a function that says which still work.
func ownedTokens(t *databasetest.Sub, s *Store, owner string) func() string {
	t.Helper()
	secrets := map[string]string{}
	order := []string{"laptop", "desktop", "other", "ci"}
	for name, who := range map[string]string{"laptop": owner, "desktop": owner, "other": "password:erin", "ci": ""} {
		_, secret, err := s.CreateToken(bg, NewTokenRequest{Component: "insights", Name: name, Role: "write", Owner: who}, owner)
		if err != nil {
			t.Fatal(err)
		}
		secrets[name] = secret
	}
	return func() string {
		t.Helper()
		var live []string
		for _, name := range order {
			_, ok, err := s.LookupToken(bg, "insights", sumOf(secrets[name]))
			if err != nil {
				t.Fatal(err)
			}
			if ok {
				live = append(live, name)
			}
		}
		return strings.Join(live, " ")
	}
}

var staticRoot = server.RoleRule{Roles: []server.Role{RoleAdmin}, Provider: "oidc", User: "root"}

func TestDisablingAUserRevokesTheirDeviceTokensAndPendingInvites(t *testing.T) {
	hash := userHash(t)
	databasetest.Each(t, userModels(), func(t *databasetest.Sub) {
		c, store := userAdmin(t, staticRoot)
		u, err := redeem(store, hash, "Dave", "")
		if err != nil {
			t.Fatal(err)
		}
		live := ownedTokens(t, c.store, "password:Dave")
		_, invite, err := store.CreateInvite(bg, users.NewInviteRequest{Roles: []string{"admin"}}, "password:Dave")
		if err != nil {
			t.Fatal(err)
		}
		if got := live(); got != "laptop desktop other ci" {
			t.Fatalf("setup: working tokens = %q", got)
		}
		root := server.Identity{Provider: "oidc", Subject: "root"}
		if _, err := c.setActive(bg, root, u.ID, false); err != nil {
			t.Fatal(err)
		}
		if got := live(); got != "other ci" {
			t.Errorf("after disabling Dave the working tokens are %q, want only the other person's and the hand-made one", got)
		}
		if _, err := store.LookupInvite(bg, invite); !errors.Is(err, users.ErrInviteUnavailable) {
			t.Errorf("an invite Dave had made = %v, want it gone", err)
		}
	})
}

func TestDisablingAUserRevokesMixedCasePasswordTokens(t *testing.T) {
	hash := userHash(t)
	databasetest.Each(t, userModels(), func(t *databasetest.Sub) {
		c, store := userAdmin(t, staticRoot)
		u, err := redeem(store, hash, "ana", "")
		if err != nil {
			t.Fatal(err)
		}
		live := ownedTokens(t, c.store, "password:Ana")
		if got := live(); got != "laptop desktop other ci" {
			t.Fatalf("before disabling ana: working tokens = %q, want all", got)
		}
		if _, err := c.setActive(bg, server.Identity{Provider: "oidc", Subject: "root"}, u.ID, false); err != nil {
			t.Fatal(err)
		}
		if got := live(); got != "other ci" {
			t.Errorf("after disabling ana: working tokens = %q, want other ci", got)
		}
	})
}

func TestDeletingAUserRevokesTheirDeviceTokens(t *testing.T) {
	hash := userHash(t)
	databasetest.Each(t, userModels(), func(t *databasetest.Sub) {
		c, store := userAdmin(t, staticRoot)
		u, err := redeem(store, hash, "Dave", "")
		if err != nil {
			t.Fatal(err)
		}
		live := ownedTokens(t, c.store, "password:Dave")
		if _, err := c.deleteUser(bg, server.Identity{Provider: "oidc", Subject: "root"}, u.ID); err != nil {
			t.Fatal(err)
		}
		if got := live(); got != "other ci" {
			t.Errorf("after deleting Dave the working tokens are %q, want only the other person's and the hand-made one", got)
		}
	})
}

func TestRevokingByAnEmptyOwnerIsRefusedAndKeepsHandMadeTokens(t *testing.T) {
	databasetest.Each(t, models(), func(t *databasetest.Sub) {
		s := tokenStore(t)
		live := ownedTokens(t, s, "password:dave")
		if err := s.RevokeByOwner(bg, "  "); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("revoking for no owner = %v, want ErrInvalidToken", err)
		}
		if got := live(); got != "laptop desktop other ci" {
			t.Errorf("working tokens = %q, want all", got)
		}
	})
}

func TestLegacyAdminTokenWithFreeFormOwnerStillWorks(t *testing.T) {
	databasetest.Each(t, models(), func(t *databasetest.Sub) {
		s := tokenStore(t)
		const owner = "release operator"
		_, secret, err := s.CreateToken(bg, NewTokenRequest{Component: "insights", Name: "release", Role: "write", Owner: owner}, "admin")
		if err != nil {
			t.Fatal(err)
		}
		s.WithOwnerCheck(func(_ context.Context, provider, subject, _ string) (bool, error) {
			t.Errorf("directory checked for a free-form owner: %q:%q", provider, subject)
			return false, nil
		})
		token, ok, err := s.LookupToken(bg, "insights", sumOf(secret))
		if err != nil || !ok || token.Owner != owner {
			t.Fatalf("lookup = %+v, %v, %v; want a working token owned by %q", token, ok, err, owner)
		}
	})
}

func TestLookupTokenFailsClosedWhenOwnerIsInactiveOrErrored(t *testing.T) {
	databasetest.Each(t, models(), func(t *databasetest.Sub) {
		s := tokenStore(t)
		find := func(secret string) (bool, error) {
			_, ok, err := s.LookupToken(bg, "insights", sumOf(secret))
			return ok, err
		}
		_, person, err := s.CreateToken(bg, NewTokenRequest{Component: "insights", Name: "new", Role: "write", OwnerProvider: "oidc", OwnerSubject: "https://idp#a:b", OwnerDirectoryKey: "ana"}, "x")
		if err != nil {
			t.Fatal(err)
		}
		_, legacy, err := s.CreateToken(bg, NewTokenRequest{Component: "insights", Name: "old", Role: "write", Owner: "oidc:https://idp#a:b"}, "x")
		if err != nil {
			t.Fatal(err)
		}
		_, hand, err := s.CreateToken(bg, NewTokenRequest{Component: "insights", Name: "ci", Role: "write"}, "x")
		if err != nil {
			t.Fatal(err)
		}
		var asked []string
		answer, failure := true, error(nil)
		s.WithOwnerCheck(func(_ context.Context, provider, subject, key string) (bool, error) {
			asked = append(asked, fmt.Sprintf("%s|%s|%s", provider, subject, key))
			return answer, failure
		})
		for _, secret := range []string{person, legacy, hand} {
			if ok, err := find(secret); !ok || err != nil {
				t.Errorf("an active owner's token = %v, %v, want found", ok, err)
			}
		}
		if got := strings.Join(asked, " "); got != "oidc|https://idp#a:b|ana oidc|https://idp#a:b|" {
			t.Errorf("the check was asked about %q", got)
		}
		answer = false
		for _, secret := range []string{person, legacy} {
			if ok, err := find(secret); ok || err != nil {
				t.Errorf("an inactive owner's token = %v, %v, want not found", ok, err)
			}
		}
		// An error wins over whatever answer came with it.
		answer, failure = true, errors.New("the directory is down")
		if ok, err := find(person); ok || !errors.Is(err, failure) {
			t.Errorf("an owner who could not be checked = %v, %v, want the error", ok, err)
		}
		if ok, err := find(hand); !ok || err != nil {
			t.Errorf("a hand-made token = %v, %v, want found: it has no owner to check", ok, err)
		}
	})
}

type fixedDirectory map[string]server.DirectoryEntry

func (d fixedDirectory) Lookup(_ context.Context, provider, subject string) (server.DirectoryEntry, error) {
	if provider == "down" {
		return server.DirectoryEntry{}, errors.New("down")
	}
	if provider != "oidc" {
		return server.DirectoryEntry{}, nil
	}
	e := d[subject]
	e.Governed = true
	return e, nil
}

func TestADirectoryOwnerCheckAgreesWithWhoMaySignIn(t *testing.T) {
	check := DirectoryOwnerCheck(fixedDirectory{
		"ana": {Known: true, Active: true}, "off": {Known: true}, "guest": {Provisional: true, Active: true},
	})
	for _, tc := range []struct {
		provider, subject, key string
		want                   bool
	}{
		{"oidc", "opaque", "ana", true},
		{"oidc", "ana", "", true},
		{"oidc", "ana", "off", false},
		{"oidc", "guest", "", true},
		{"oidc", "unknown", "", false},
		{"github", "anyone", "", true},
	} {
		if got, err := check(bg, tc.provider, tc.subject, tc.key); err != nil || got != tc.want {
			t.Errorf("%+v = %v, %v", tc, got, err)
		}
	}
	if ok, err := check(bg, "down", "x", ""); ok || err == nil {
		t.Errorf("a directory that fails = %v, %v, want an error", ok, err)
	}
}

func TestExpiredTokensDoNotCountTowardTheLimit(t *testing.T) {
	databasetest.Each(t, models(), func(t *databasetest.Sub) {
		s := tokenStore(t)
		past := time.Now().UTC().Add(-time.Minute)
		rows := make([]tokenRow, 0, MaxTokens)
		for i := range MaxTokens {
			n := fmt.Sprintf("old-%d", i)
			rows = append(rows, tokenRow{Component: "insights", Name: n, Role: "read", Hash: hashOf(n), Hint: "abcd", Owner: "oidc:ana", CreatedAt: past, ExpiresAt: &past})
		}
		if err := t.DB.WithContext(bg).CreateInBatches(rows, 50).Error; err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.CreateToken(bg, NewTokenRequest{Component: "insights", Name: "old-1", Role: "read", Owner: "oidc:ana"}, "x"); err != nil {
			t.Fatalf("a token where every other has expired = %v, want it made", err)
		}
		if ts, err := s.Tokens(bg); err != nil || len(ts) != 1 {
			t.Errorf("%d tokens are kept, %v, want only the new one", len(ts), err)
		}
	})
}

func TestOneOwnerCannotExhaustTheTokenLimit(t *testing.T) {
	databasetest.Each(t, models(), func(t *databasetest.Sub) {
		s := tokenStore(t)
		add := func(name, owner string) error {
			_, _, err := s.CreateToken(bg, NewTokenRequest{Component: "insights", Name: name, Role: "read", Owner: owner}, "oidc:root")
			return err
		}
		for i := range MaxTokensPerOwner {
			if err := add(fmt.Sprintf("ana-%d", i), "oidc:ana"); err != nil {
				t.Fatal(err)
			}
		}
		if err := add("ana-more", "oidc:ana"); !errors.Is(err, ErrTooManyOwnerTokens) || !errors.Is(err, ErrInvalidToken) {
			t.Errorf("one more for the same person = %v, want ErrTooManyOwnerTokens", err)
		}
		if err := add("bob", "oidc:bob"); err != nil {
			t.Errorf("another person's = %v, want it made", err)
		}
		for i := range MaxTokensPerOwner + 1 {
			if err := add(fmt.Sprintf("ci-%d", i), ""); err != nil {
				t.Fatalf("hand-made token %d = %v, want no cap per owner on these", i, err)
			}
		}
	})
}

func TestTwoAdminsCannotDisableEachOtherConcurrently(t *testing.T) {
	hash := userHash(t)
	remove := func(del bool) func(c *Component, caller server.Identity, id uint) error {
		return func(c *Component, caller server.Identity, id uint) error {
			var err error
			if del {
				_, err = c.deleteUser(bg, caller, id)
			} else {
				_, err = c.setActive(bg, caller, id, false)
			}
			return err
		}
	}
	for name, by := range map[string][2]func(*Component, server.Identity, uint) error{
		"both disable":            {remove(false), remove(false)},
		"both delete":             {remove(true), remove(true)},
		"one of each":             {remove(false), remove(true)},
		"disable against binding": {remove(false), nil},
	} {
		t.Run(name, func(t *testing.T) {
			databasetest.Each(t, userModels(), func(t *databasetest.Sub) {
				c, store := userAdmin(t)
				for round := range 5 {
					var who [2]server.Identity
					var ids, bindings [2]uint
					for i := range who {
						user := fmt.Sprintf("admin%d-%d", round, i)
						u, err := redeem(store, hash, user, "")
						if err != nil {
							t.Fatal(err)
						}
						b, err := c.store.Create(bg, Binding{Provider: "password", Kind: KindUser, Selector: user, Role: string(RoleAdmin)}, "x")
						if err != nil {
							t.Fatal(err)
						}
						ids[i], bindings[i] = u.ID, b.ID
						who[i] = server.Identity{Provider: "password", Subject: user, Roles: []server.Role{RoleAdmin}}
					}
					var errs [2]error
					begin := make(chan struct{})
					var wg sync.WaitGroup
					for step := range who {
						i := step
						if round == 1 {
							i = 1 - step
						}
						wg.Add(1)
						go func() {
							defer wg.Done()
							<-begin
							if by[i] != nil {
								errs[i] = by[i](c, who[i], ids[1-i])
								return
							}
							_, errs[i] = c.removeBinding(bg, who[i], bindings[1-i])
						}()
						// Half the rounds run one after the other, both ways round, since a race
						// that always falls one way would not show the other.
						if round > 1 {
							continue
						}
						if step == 0 {
							close(begin)
						}
						wg.Wait()
					}
					if round > 1 {
						close(begin)
					}
					wg.Wait()
					rules, err := c.store.Rules(bg)
					if err != nil {
						t.Fatal(err)
					}
					left := 0
					for i := range who {
						active, err := store.HasActiveLocalUser(bg, who[i].Subject)
						if err != nil {
							t.Fatal(err)
						}
						if active && c.roles.GrantWith(withoutRoles(who[i]), rules).Has(RoleAdmin) {
							left++
						}
					}
					if left != 1 {
						t.Fatalf("round %d: %d of 2 administrators are left (%v, %v), want 1", round, left, errs[0], errs[1])
					}
					for i, err := range errs {
						if err != nil && !errors.Is(err, users.ErrCallerInactive) && !errors.Is(err, errCallerNotAdmin) && !errors.Is(err, ErrWouldRemoveAdmin) {
							t.Errorf("round %d: caller %d was refused with %v", round, i, err)
						}
					}
				}
			})
		})
	}
}

func TestACallerWhoLostTheAdminRoleMidRequestIsAnsweredForbidden(t *testing.T) {
	s, store := newUserAdminSite(t, nil)
	hash := userHash(t)
	u, err := redeem(store, hash, "alice", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := redeem(store, hash, "bob", "")
	if err != nil {
		t.Fatal(err)
	}
	signInPassword(s, "alice") // this site has no directory, so her session outlives her account
	if _, err := store.SetActive(bg, u.ID, false); err != nil {
		t.Fatal(err)
	}
	path := "/v1/admin/users/" + itoa(bob.ID)
	if code, body := s.send("PATCH", path, map[string]any{"active": false}); code != http.StatusForbidden {
		t.Errorf("disabling = %d %s, want 403", code, body)
	}
	if code, body := s.send("DELETE", path, nil); code != http.StatusForbidden {
		t.Errorf("deleting = %d %s, want 403", code, body)
	}
	if ok, err := store.HasActiveLocalUser(bg, "bob"); err != nil || !ok {
		t.Errorf("bob is active = %v, %v, want untouched", ok, err)
	}
}
