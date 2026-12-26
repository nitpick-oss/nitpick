package access

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
	"github.com/nitpick-oss/nitpick/internal/server"
	"github.com/nitpick-oss/nitpick/internal/server/auth"
	"github.com/nitpick-oss/nitpick/internal/server/mail"
	"github.com/nitpick-oss/nitpick/internal/server/users"
)

type recordingMailer struct {
	sent []mail.Message
	err  error
}

func (m *recordingMailer) Send(_ context.Context, msg mail.Message) error {
	if m.err != nil {
		return m.err
	}
	m.sent = append(m.sent, msg)
	return nil
}

type passwordFakeProvider struct{}

func (passwordFakeProvider) ID() string               { return "password" }
func (passwordFakeProvider) Label() string            { return "Password" }
func (passwordFakeProvider) Form() server.LoginForm   { return server.FormCredentials }
func (passwordFakeProvider) CrossSitePosts() []string { return nil }
func (passwordFakeProvider) Mount(mux *http.ServeMux, host server.Host) {
	mux.HandleFunc("POST /auth/password/login", func(w http.ResponseWriter, r *http.Request) {
		secret, ok := host.CSRF().PreSessionSecret(r)
		if !ok || host.CSRF().Token(secret) != r.PostFormValue(server.CSRFFormField) {
			http.Error(w, "csrf", http.StatusForbidden)
			return
		}
		host.SignIn(w, r, server.Identity{Provider: "password", Subject: r.PostFormValue("username")}, "/ui/")
	})
}

func newUserAdminSite(t *testing.T, mailer mail.Sender) (*site, *users.Store) {
	t.Helper()
	allModels := append(append(server.Models(), Models()...), users.Models()...)
	db := databasetest.One(t, allModels)
	store := NewStore(db)
	userStore := users.NewStore(db).WithStaticUsers(func(name string) bool {
		return strings.EqualFold(name, "breakglass")
	})
	roles, err := server.NewRoleMap([]server.RoleRule{
		{Roles: []server.Role{RoleAdmin}, Provider: "password", User: "breakglass"},
		{Roles: []server.Role{RoleAdmin}, Provider: "password", User: "alice"},
	})
	if err != nil {
		t.Fatal(err)
	}
	comp := NewComponent(store, []server.Role{RoleAdmin, "insights"}, []string{"password", "oauth2"}, roles).
		WithUsers(UserAdminConfig{
			Store:        userStore,
			LocalEnabled: true,
			StaticUsers:  []string{"breakglass"},
			Mailer:       mailer,
			PublicURL:    "https://np.example.com",
		})
	srv, err := server.New(server.Config{
		DB:         db,
		Components: []server.Component{comp},
		Providers:  []server.Provider{passwordFakeProvider{}},
		Roles:      roles,
		Rules:      store,
		Audit:      store,
		Assets: fstest.MapFS{
			"manifest.json":         {Data: []byte(`{"app.css":"app.0123456789ab.css","app.js":"app.0123456789ab.js","theme.js":"theme.0123456789ab.js"}`)},
			"app.0123456789ab.css":  {Data: []byte("x")},
			"app.0123456789ab.js":   {Data: []byte("x")},
			"theme.0123456789ab.js": {Data: []byte("x")},
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewTLSServer(srv)
	t.Cleanup(ts.Close)
	jar, _ := cookiejar.New(nil)
	c := ts.Client()
	c.Jar = jar
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &site{t: t, ts: ts, c: c, store: store}, userStore
}

func signInPassword(s *site, username string) {
	s.t.Helper()
	_, page := s.get("/auth/login")
	tok := between(s.t, page, `name="csrf_token" value="`, `"`)
	form := url.Values{"username": {username}, "csrf_token": {tok}}
	req, err := http.NewRequest(http.MethodPost, s.ts.URL+"/auth/password/login", strings.NewReader(form.Encode()))
	if err != nil {
		s.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", s.ts.URL)
	resp, err := s.c.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		s.t.Fatalf("password signIn = %d", resp.StatusCode)
	}
	_, ui := s.get("/ui/")
	raw := between(s.t, ui, `<meta name="nitpick-session" content="`, `">`)
	var info server.SessionInfo
	if err := json.Unmarshal([]byte(html.UnescapeString(raw)), &info); err != nil {
		s.t.Fatal(err)
	}
	s.csrf = info.CSRF
}

func TestAdminCreatesInvitesDeliversMailAndManagesUsers(t *testing.T) {
	mailer := &recordingMailer{}
	s, userStore := newUserAdminSite(t, mailer)
	signInPassword(s, "breakglass")

	code, optsBody := s.get("/v1/admin/options")
	if code != http.StatusOK || !strings.Contains(optsBody, `"local_users_enabled":true`) || !strings.Contains(optsBody, `"smtp_configured":true`) {
		t.Fatalf("options = %d %s", code, optsBody)
	}

	code, body := s.send("POST", "/v1/admin/invites", map[string]any{
		"username":   "alice",
		"email":      "alice@example.com",
		"roles":      []string{"insights"},
		"note":       "new teammate",
		"send_email": true,
	})
	if code != http.StatusCreated {
		t.Fatalf("create invite = %d %s", code, body)
	}
	var made struct {
		Invite    users.Invite `json:"invite"`
		Path      string       `json:"path"`
		URL       string       `json:"url"`
		EmailSent bool         `json:"email_sent"`
	}
	if err := json.Unmarshal([]byte(body), &made); err != nil {
		t.Fatal(err)
	}
	if !made.EmailSent || !strings.HasPrefix(made.URL, "https://np.example.com/auth/invite/npi_") {
		t.Fatalf("made invite = %+v", made)
	}
	if len(mailer.sent) != 1 || mailer.sent[0].To != "alice@example.com" || !strings.Contains(mailer.sent[0].Body, made.URL) {
		t.Fatalf("mailer.sent = %+v", mailer.sent)
	}

	if code, _ := s.send("POST", "/v1/admin/invites", map[string]any{"roles": []string{"nonexistent"}}); code != http.StatusBadRequest {
		t.Fatalf("unknown role status = %d, want 400", code)
	}

	token := strings.TrimPrefix(made.Path, "/auth/invite/")
	hash, err := auth.HashPassword("correct-horse-battery-staple")
	if err != nil {
		t.Fatal(err)
	}
	redeemed, err := userStore.RedeemInviteLocal(context.Background(), token, "alice", hash)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Create(context.Background(), Binding{Provider: "password", Kind: KindUser, Selector: "alice", Role: "insights"}, "password:breakglass"); err != nil {
		t.Fatal(err)
	}

	code, usersBody := s.get("/v1/admin/users")
	if code != http.StatusOK || !strings.Contains(usersBody, `"username":"breakglass"`) || !strings.Contains(usersBody, `"username":"alice"`) {
		t.Fatalf("list users = %d %s", code, usersBody)
	}

	aliceClient := s.another()
	signInPassword(aliceClient, "alice")
	if code, _ := aliceClient.send("PATCH", "/v1/admin/users/1", map[string]any{"active": false}); code != http.StatusConflict {
		t.Fatalf("self-disable status = %d, want 409", code)
	}
	if code, _ := aliceClient.send("DELETE", "/v1/admin/users/1", nil); code != http.StatusConflict {
		t.Fatalf("self-delete status = %d, want 409", code)
	}

	code, resetBody := s.send("POST", "/v1/admin/users/1/reset", map[string]any{"send_email": true})
	if code != http.StatusCreated || !strings.Contains(resetBody, `"email_sent":true`) || !strings.Contains(resetBody, "/auth/reset/npr_") {
		t.Fatalf("reset = %d %s", code, resetBody)
	}

	if code, _ := s.send("POST", "/v1/admin/users/1/revoke-sessions", nil); code != http.StatusOK {
		t.Fatalf("revoke-sessions = %d", code)
	}
	if code, _ := s.send("PATCH", "/v1/admin/users/1", map[string]any{"active": false}); code != http.StatusOK {
		t.Fatalf("disable = %d", code)
	}
	if code, _ := s.send("DELETE", "/v1/admin/users/1", nil); code != http.StatusNoContent {
		t.Fatalf("delete = %d", code)
	}
	bs, err := s.store.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range bs {
		if b.Provider == "password" && b.Kind == KindUser && b.Selector == redeemed.User.Username {
			t.Fatalf("expected user bindings to be deleted with user, found %+v", b)
		}
	}
}

func TestInviteCreationStillReturnsCopyableLinkWhenSMTPFails(t *testing.T) {
	mailer := &recordingMailer{err: errors.New("smtp unreachable")}
	s, _ := newUserAdminSite(t, mailer)
	signInPassword(s, "breakglass")

	code, body := s.send("POST", "/v1/admin/invites", map[string]any{
		"email":      "bob@example.com",
		"roles":      []string{"insights"},
		"send_email": true,
	})
	if code != http.StatusCreated {
		t.Fatalf("status = %d %s, want 201 with copyable fallback link", code, body)
	}
	if !strings.Contains(body, `"email_sent":false`) || !strings.Contains(body, "smtp unreachable") || !strings.Contains(body, "/auth/invite/npi_") {
		t.Fatalf("body = %s", body)
	}
}
