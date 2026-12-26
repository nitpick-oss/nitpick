package users

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/nitpick-oss/nitpick/internal/database"
	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
	"github.com/nitpick-oss/nitpick/internal/server"
	"github.com/nitpick-oss/nitpick/internal/server/auth"
)

const (
	oldPassword = "first-password-12345"
	newPassword = "second-password-67890"
)

func siteModels() []any { return append(Models(), server.Models()...) }

// site is a server that signs local accounts in from a real store.
type site struct {
	t  *testing.T
	ts *httptest.Server
}

func newSite(t *testing.T, db *database.DB, store *Store, verify auth.LocalAccountStore) *site {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	pw := auth.NewPassword(nil, log)
	pw.Store = verify
	srv, err := server.New(server.Config{
		DB: db, Providers: []server.Provider{pw}, Directory: NewDirectory(store, nil), Logger: log,
		Assets: fstest.MapFS{
			"manifest.json":        {Data: []byte(`{"app.css":"app.aaaaaaaaaaaa.css","app.js":"app.aaaaaaaaaaaa.js"}`)},
			"app.aaaaaaaaaaaa.css": {Data: []byte("x")},
			"app.aaaaaaaaaaaa.js":  {Data: []byte("x")},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewTLSServer(srv)
	t.Cleanup(ts.Close)
	return &site{t: t, ts: ts}
}

var csrfField = regexp.MustCompile(`name="csrf_token" value="([^"]+)"`)

// login signs in with a new browser and returns it.
func (s *site) login(user, password string) (*http.Client, int) {
	s.t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		s.t.Fatal(err)
	}
	c := &http.Client{Transport: s.ts.Client().Transport, Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Get(s.ts.URL + "/auth/login")
	if err != nil {
		s.t.Fatal(err)
	}
	page, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	tok := csrfField.FindSubmatch(page)
	if tok == nil {
		s.t.Fatalf("the login page has no token: %s", page)
	}
	resp, err = c.PostForm(s.ts.URL+"/auth/password/login", url.Values{"username": {user}, "password": {password}, "csrf_token": {string(tok[1])}})
	if err != nil {
		s.t.Fatal(err)
	}
	_ = resp.Body.Close()
	return c, resp.StatusCode
}

func (s *site) signedIn(c *http.Client) bool {
	s.t.Helper()
	resp, err := c.Get(s.ts.URL + "/ui/")
	if err != nil {
		s.t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// addUser makes an account through an invite. locked fixes the name on the invite.
func addUser(t *testing.T, s *Store, name, email string, locked bool, hash string) User {
	t.Helper()
	req := NewInviteRequest{Email: email, Roles: []string{"insights"}}
	if locked {
		req.Username = name
	}
	_, tok, err := s.CreateInvite(context.Background(), req, "password:admin")
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.RedeemInviteLocal(context.Background(), tok, name, hash)
	if err != nil {
		t.Fatal(err)
	}
	return res.User
}

// racedStore runs between once the old password has been verified and before the sign-in
// goes on, which is where a reset lands while argon2id is running.
type racedStore struct {
	*Store
	between func()
}

func (r *racedStore) Verify(ctx context.Context, name, password string) (string, uint64, bool, error) {
	account, generation, ok, err := r.Store.Verify(ctx, name, password)
	if r.between != nil {
		r.between()
	}
	return account, generation, ok, err
}

func TestPasswordResetDuringVerificationRejectsTheOldPasswordLogin(t *testing.T) {
	oldHash, newHash := testHash(t, oldPassword), testHash(t, newPassword)
	databasetest.Each(t, siteModels(), func(t *databasetest.Sub) {
		ctx := context.Background()
		store := NewStore(t.DB)
		u := addUser(t.T, store, "dave", "", true, oldHash)
		raced := &racedStore{Store: store}
		s := newSite(t.T, t.DB, store, raced)

		if c, code := s.login("dave", oldPassword); code != http.StatusSeeOther || !s.signedIn(c) {
			t.Fatalf("control: the password with no reset under way = %d", code)
		}
		raced.between = func() {
			_, tok, err := store.CreateReset(ctx, u.ID, 1, "password:admin")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.RedeemReset(ctx, tok, newHash); err != nil {
				t.Fatal(err)
			}
		}
		c, code := s.login("dave", oldPassword)
		if code != http.StatusForbidden || s.signedIn(c) {
			t.Errorf("the old password, reset while it was checked = %d, want 403 and no session", code)
		}
		raced.between = nil
		if c, code := s.login("dave", newPassword); code != http.StatusSeeOther || !s.signedIn(c) {
			t.Errorf("the new password = %d, want a sign-in", code)
		}
	})
}

func TestAPasswordChangeCannotOverwriteAResetThatLandedDuringIt(t *testing.T) {
	oldHash, newHash := testHash(t, oldPassword), testHash(t, newPassword)
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		ctx := context.Background()
		store := NewStore(t.DB)
		u := addUser(t.T, store, "dave", "", true, oldHash)
		verified := u.RevocationGen
		if _, err := store.RevokeSessions(ctx, u.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := store.changePassword(ctx, "dave", newHash, &verified); !errors.Is(err, errSuperseded) {
			t.Errorf("a change verified before a revocation = %v, want errSuperseded", err)
		}
		if _, _, ok, err := store.Verify(ctx, "dave", newPassword); err != nil || ok {
			t.Errorf("the refused change took effect: %v, %v", ok, err)
		}
	})
}

func TestAnOldSessionIsRefusedAfterAUsernameIsRecreated(t *testing.T) {
	hash, hash2 := testHash(t, oldPassword), testHash(t, newPassword)
	databasetest.Each(t, siteModels(), func(t *databasetest.Sub) {
		store := NewStore(t.DB)
		s := newSite(t.T, t.DB, store, store)
		u := addUser(t.T, store, "dave", "", true, hash)
		first, code := s.login("dave", oldPassword)
		if code != http.StatusSeeOther {
			t.Fatalf("sign-in = %d", code)
		}
		// Twice, so the count is carried from one deletion to the next. The old session is
		// not used in between: one that was would have been dropped then.
		for range 2 {
			if _, err := store.DeleteUser(context.Background(), u.ID); err != nil {
				t.Fatal(err)
			}
			// Another case is the same account name.
			u = addUser(t.T, store, "Dave", "", true, hash2)
		}
		if u.RevocationGen != 2 {
			t.Errorf("the third account starts at %d, want 2", u.RevocationGen)
		}
		if s.signedIn(first) {
			t.Error("a deleted account's session works on the account made later under its name")
		}
		if c, code := s.login("dave", newPassword); code != http.StatusSeeOther || !s.signedIn(c) {
			t.Errorf("the new account's own sign-in = %d", code)
		}
	})
}

func TestSelfServiceResetDoesNotInvalidateAnAdminLink(t *testing.T) {
	hash, hash2 := testHash(t, oldPassword), testHash(t, newPassword)
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		ctx := context.Background()
		store := NewStore(t.DB)
		u := addUser(t.T, store, "dave", "dave@example.com", true, hash)
		_, admin, err := store.CreateReset(ctx, u.ID, 24, "password:admin")
		if err != nil {
			t.Fatal(err)
		}
		mailer := &recordingMailer{}
		svc := NewOnboardingService(store, true, nil, nil).WithPasswordResetMail(mailer, "https://hub.example.com")
		link := func() string {
			t.Helper()
			if err := svc.RequestPasswordReset(ctx, "dave"); err != nil {
				t.Fatal(err)
			}
			body := mailer.sent[len(mailer.sent)-1].Body
			_, rest, _ := strings.Cut(body, "/auth/reset/")
			return strings.Fields(rest)[0]
		}
		first, second := link(), link()
		if _, err := store.LookupReset(ctx, admin); err != nil {
			t.Errorf("the administrator's link after two forgot-password requests = %v, want it to work", err)
		}
		if _, err := store.LookupReset(ctx, first); !errors.Is(err, ErrResetUnavailable) {
			t.Errorf("the first self-service link = %v, want it replaced by the second", err)
		}
		if _, err := store.RedeemReset(ctx, second, hash2); err != nil {
			t.Fatal(err)
		}
		if _, err := store.RedeemReset(ctx, admin, hash); !errors.Is(err, ErrResetUnavailable) {
			t.Errorf("the administrator's link after the password was reset = %v, want every open link used up", err)
		}
	})
}

func TestDisablingOrDeletingAUserRemovesOnlyTheirPendingInvites(t *testing.T) {
	hash := testHash(t, oldPassword)
	for name, end := range map[string]func(s *Store, id uint) error{
		"disable": func(s *Store, id uint) error {
			_, err := s.SetActive(context.Background(), id, false)
			return err
		},
		"delete": func(s *Store, id uint) error { _, err := s.DeleteUser(context.Background(), id); return err },
	} {
		t.Run(name, func(t *testing.T) {
			databasetest.Each(t, Models(), func(t *databasetest.Sub) {
				ctx := context.Background()
				store := NewStore(t.DB)
				u := addUser(t.T, store, "dave", "", true, hash)
				invite := func(by string) string {
					t.Helper()
					_, tok, err := store.CreateInvite(ctx, NewInviteRequest{Roles: []string{"admin"}}, by)
					if err != nil {
						t.Fatal(err)
					}
					return tok
				}
				his, used, other := invite("password:dave"), invite("password:dave"), invite("password:erin")
				if _, err := store.RedeemInviteLocal(ctx, used, "friend", hash); err != nil {
					t.Fatal(err)
				}
				if err := end(store, u.ID); err != nil {
					t.Fatal(err)
				}
				if _, err := store.RedeemInviteLocal(ctx, his, "dave2", hash); !errors.Is(err, ErrInviteUnavailable) {
					t.Errorf("his pending invite = %v, want it gone", err)
				}
				if _, err := store.LookupInvite(ctx, other); err != nil {
					t.Errorf("another administrator's invite = %v, want it kept", err)
				}
				list, err := store.ListInvites(ctx)
				if err != nil {
					t.Fatal(err)
				}
				kept := 0
				for _, inv := range list {
					if inv.Status == "used" && inv.CreatedBy == "password:dave" {
						kept++
					}
				}
				if kept != 1 {
					t.Errorf("%d of his used invites are listed, want the record of 1 kept", kept)
				}
			})
		})
	}
}
