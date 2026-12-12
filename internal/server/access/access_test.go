package access

import (
	"bytes"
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
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nitpick-oss/nitpick/internal/database"
	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
	"github.com/nitpick-oss/nitpick/internal/server"
	"github.com/nitpick-oss/nitpick/internal/server/settings"
)

var bg = context.Background()

func models() []any { return append(Models(), server.Models()...) }

func TestABindingIsKeptOnceWhoeverAsksAndRulesReadItBack(t *testing.T) {
	databasetest.Each(t, models(), func(t *databasetest.Sub) {
		s := NewStore(t.DB)
		a, err := s.Create(bg, Binding{Provider: "oidc", Kind: KindGroup, Selector: "eng-*", Role: "read"}, "oidc:root")
		if err != nil {
			t.Fatal(err)
		}
		b, err := s.Create(bg, Binding{Provider: "oidc", Kind: KindGroup, Selector: "eng-*", Role: "read"}, "oidc:other")
		if err != nil {
			t.Fatalf("the same binding twice was an error: %v", err)
		}
		if a.ID != b.ID {
			t.Errorf("the same binding got two ids, %d and %d", a.ID, b.ID)
		}
		if _, err := s.Create(bg, Binding{Provider: "oidc", Kind: KindUser, Selector: "mallory", Role: "read", Deny: true}, "oidc:root"); err != nil {
			t.Fatal(err)
		}
		rules, err := s.Rules(bg)
		if err != nil || len(rules) != 2 {
			t.Fatalf("rules = %+v, %v, want 2", rules, err)
		}
		if rules[0].Group != "eng-*" || rules[0].Deny || rules[1].User != "mallory" || !rules[1].Deny {
			t.Errorf("rules read back wrong: %+v", rules)
		}
	})
}

func TestABindingThatCouldNeverMeanWhatItSaysIsRefused(t *testing.T) {
	databasetest.Each(t, models(), func(t *databasetest.Sub) {
		s := NewStore(t.DB)
		for name, b := range map[string]Binding{
			"every group":     {Provider: "oidc", Kind: KindGroup, Selector: "*", Role: "read"},
			"no provider":     {Kind: KindGroup, Selector: "eng", Role: "read"},
			"a bad kind":      {Provider: "oidc", Kind: "team", Selector: "eng", Role: "read"},
			"no role":         {Provider: "oidc", Kind: KindGroup, Selector: "eng"},
			"a control char":  {Provider: "oidc", Kind: KindGroup, Selector: "en\ng", Role: "read"},
			"a long selector": {Provider: "oidc", Kind: KindGroup, Selector: strings.Repeat("a", 301), Role: "read"},
		} {
			if _, err := s.Create(bg, b, "x"); err == nil {
				t.Errorf("%s was accepted", name)
			}
		}
		if rules, _ := s.Rules(bg); len(rules) != 0 {
			t.Errorf("a refused binding was kept: %+v", rules)
		}
	})
}

func TestDeletingABindingRemovesItAndAMissingOneIsNotFound(t *testing.T) {
	databasetest.Each(t, models(), func(t *databasetest.Sub) {
		s := NewStore(t.DB)
		b, err := s.Create(bg, Binding{Provider: "oidc", Kind: KindUser, Selector: "ana", Role: "read"}, "x")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Delete(bg, b.ID); err != nil {
			t.Fatal(err)
		}
		if rules, _ := s.Rules(bg); len(rules) != 0 {
			t.Errorf("a deleted binding still grants: %+v", rules)
		}
		if _, err := s.Delete(bg, b.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("deleting twice = %v, want ErrNotFound", err)
		}
	})
}

func TestTheAuditTrailPagesNewestFirstAndKeepsControlCharactersOut(t *testing.T) {
	databasetest.Each(t, models(), func(t *databasetest.Sub) {
		s := NewStore(t.DB)
		for i := 0; i < 7; i++ {
			s.Record(bg, server.AuditEvent{Actor: "oidc:ana", Action: "sign_in", Outcome: "ok", Detail: "n=" + string(rune('0'+i))})
		}
		s.Record(bg, server.AuditEvent{Actor: "oidc:bob\nforged: sign_in ok", Action: "sign_out", Outcome: "ok"})
		first, next, err := s.Events(bg, EventQuery{Limit: 5})
		if err != nil || len(first) != 5 || next == 0 {
			t.Fatalf("first page = %d events, next %d, %v", len(first), next, err)
		}
		if first[0].Action != "sign_out" || strings.ContainsAny(first[0].Actor, "\n\r") {
			t.Errorf("newest event = %+v, want the sign_out with its newline replaced", first[0])
		}
		second, next2, err := s.Events(bg, EventQuery{Limit: 5, Before: next})
		if err != nil || len(second) != 3 || next2 != 0 {
			t.Fatalf("second page = %d events, next %d, %v", len(second), next2, err)
		}
		only, _, _ := s.Events(bg, EventQuery{Action: "sign_out"})
		if len(only) != 1 {
			t.Errorf("filter by action returned %d, want 1", len(only))
		}
	})
}

func TestAuditEventsPastTheRetentionAreRemovedAndNewOnesAreKept(t *testing.T) {
	databasetest.Each(t, models(), func(t *databasetest.Sub) {
		s := NewStore(t.DB)
		s.Retention = 24 * time.Hour
		s.Record(bg, server.AuditEvent{At: time.Now().Add(-72 * time.Hour), Actor: "x", Action: "old", Outcome: "ok"})
		s.mu.Lock()
		s.pruned = time.Time{}
		s.mu.Unlock()
		s.Record(bg, server.AuditEvent{Actor: "x", Action: "new", Outcome: "ok"})
		got, _, err := s.Events(bg, EventQuery{})
		if err != nil || len(got) != 1 || got[0].Action != "new" {
			t.Fatalf("events = %+v, %v, want only the new one", got, err)
		}
	})
}

// A provider that signs in whoever it is told, with the groups it is told.
type fakeProvider struct{}

func (fakeProvider) ID() string               { return "fake" }
func (fakeProvider) Label() string            { return "Fake" }
func (fakeProvider) Form() server.LoginForm   { return server.FormCredentials }
func (fakeProvider) CrossSitePosts() []string { return nil }
func (fakeProvider) Mount(mux *http.ServeMux, host server.Host) {
	mux.HandleFunc("POST /auth/fake/login", func(w http.ResponseWriter, r *http.Request) {
		secret, ok := host.CSRF().PreSessionSecret(r)
		if !ok || host.CSRF().Token(secret) != r.PostFormValue(server.CSRFFormField) {
			http.Error(w, "csrf", http.StatusForbidden)
			return
		}
		host.SignIn(w, r, server.Identity{Provider: "fake", Subject: r.PostFormValue("username"), Groups: strings.Fields(r.PostFormValue("groups"))}, "/ui/")
	})
}

type site struct {
	t     *testing.T
	ts    *httptest.Server
	c     *http.Client
	store *Store
	csrf  string
}

func newSite(t *testing.T) *site {
	t.Helper()
	return newSiteWith(t, nil)
}

// newSiteWith is newSite whose admin component lists the given settings, or none.
func newSiteWith(t *testing.T, resolved *settings.Resolved) *site {
	t.Helper()
	return newSiteFull(t, resolved, nil)
}

// newSiteFull is newSiteWith that can also give the admin component the system details.
func newSiteFull(t *testing.T, resolved *settings.Resolved, system *System) *site {
	t.Helper()
	db := databasetest.One(t, models())
	store := NewStore(db)
	roles, err := server.NewRoleMap([]server.RoleRule{{Roles: []server.Role{RoleAdmin}, Provider: "fake", Group: "root"}})
	if err != nil {
		t.Fatal(err)
	}
	store.AllowTokens(map[string][]string{"insights": {"write", "read"}})
	comp := NewComponent(store, []server.Role{RoleAdmin, "read", "write"}, []string{"fake"}, roles)
	if resolved != nil {
		comp.WithSettings(*resolved)
	}
	if system != nil {
		comp.WithSystem(*system)
	}
	srv, err := server.New(server.Config{
		DB: db, Components: []server.Component{comp}, Providers: []server.Provider{fakeProvider{}}, Roles: roles,
		Rules: store, Audit: store,
		Assets: fstest.MapFS{"manifest.json": {Data: []byte(`{"app.css":"app.0123456789ab.css","app.js":"app.0123456789ab.js","theme.js":"theme.0123456789ab.js"}`)}, "app.0123456789ab.css": {Data: []byte("x")}, "app.0123456789ab.js": {Data: []byte("x")}, "theme.0123456789ab.js": {Data: []byte("x")}},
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
	return &site{t: t, ts: ts, c: c, store: store}
}

// another is a second person at the same server, with a client of their own: the test
// server's shared one holds one session, and a second jar on it would sign the first
// person out.
func (s *site) another() *site {
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Transport: s.ts.Client().Transport, Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &site{t: s.t, ts: s.ts, store: s.store, c: c}
}

func (s *site) get(path string) (int, string) {
	s.t.Helper()
	resp, err := s.c.Get(s.ts.URL + path)
	if err != nil {
		s.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func between(t *testing.T, s, a, b string) string {
	t.Helper()
	i := strings.Index(s, a)
	if i < 0 {
		t.Fatalf("%q not found", a)
	}
	i += len(a)
	j := strings.Index(s[i:], b)
	if j < 0 {
		t.Fatalf("%q not found after %q", b, a)
	}
	return s[i : i+j]
}

func (s *site) signIn(user string, groups ...string) {
	s.t.Helper()
	_, page := s.get("/auth/login")
	token := between(s.t, page, `name="csrf_token" value="`, `"`)
	resp, err := s.c.PostForm(s.ts.URL+"/auth/fake/login", url.Values{"username": {user}, "groups": {strings.Join(groups, " ")}, "csrf_token": {token}})
	if err != nil {
		s.t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		s.t.Fatalf("sign-in answered %d", resp.StatusCode)
	}
	_, shell := s.get("/ui/")
	raw := between(s.t, shell, `<meta name="nitpick-session" content="`, `">`)
	var info server.SessionInfo
	if err := json.Unmarshal([]byte(html.UnescapeString(raw)), &info); err != nil {
		s.t.Fatal(err)
	}
	s.csrf = info.CSRF
}

func (s *site) send(method, path string, body any) (int, string) {
	s.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, s.ts.URL+path, rd)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", s.ts.URL)
	req.Header.Set(server.CSRFHeader, s.csrf)
	resp, err := s.c.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestAPersonWithoutTheAdminRoleCannotReadOrChangeBindings(t *testing.T) {
	s := newSite(t)
	s.signIn("ana", "staff")
	if code, _ := s.get("/v1/admin/bindings"); code != http.StatusForbidden {
		t.Errorf("list = %d, want 403", code)
	}
	if code, _ := s.send("POST", "/v1/admin/bindings", map[string]any{"provider": "fake", "kind": "user", "selector": "ana", "roles": []string{"admin"}}); code != http.StatusForbidden {
		t.Errorf("create = %d, want 403", code)
	}
	if code, _ := s.get("/v1/admin/audit"); code != http.StatusForbidden {
		t.Errorf("audit = %d, want 403", code)
	}
}

func TestABindingAnAdministratorMakesGrantsItsRoleOnThePersonsNextRequest(t *testing.T) {
	s := newSite(t)
	s.signIn("root", "root")
	code, body := s.send("POST", "/v1/admin/bindings", map[string]any{"provider": "fake", "kind": "user", "selector": "ana", "roles": []string{"admin"}})
	if code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, body)
	}
	// ana signs in with no group and, with the binding, is an administrator.
	other := s.another()
	other.signIn("ana")
	if code, _ := other.get("/v1/admin/bindings"); code != http.StatusOK {
		t.Fatalf("a bound administrator got %d, want 200", code)
	}
	// Removing the binding takes the role away without a new sign-in.
	var made struct {
		Bindings []Binding `json:"bindings"`
	}
	_ = json.Unmarshal([]byte(body), &made)
	if code, _ := s.send("DELETE", "/v1/admin/bindings/"+itoa(made.Bindings[0].ID), nil); code != http.StatusNoContent {
		t.Fatalf("delete = %d", code)
	}
	if code, _ := other.get("/v1/admin/bindings"); code != http.StatusForbidden {
		t.Fatalf("after the binding was removed: %d, want 403", code)
	}
}

// postDeny sends a deny binding for a role, as an administrator, straight to the
// component's handler.
func postDeny(t *testing.T, _ *database.DB, _ *Store, _ *server.RoleMap, comp *Component, role string) int {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"provider": "fake", "kind": "user", "selector": "other", "roles": []string{role}, "deny": true})
	req := httptest.NewRequest("POST", "/v1/admin/bindings", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	for _, route := range comp.Routes() {
		if route.Pattern == "POST /v1/admin/bindings" {
			route.Handler.ServeHTTP(rec, req)
		}
	}
	return rec.Code
}

func itoa(n uint) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestABindingMayNotNameAnUnknownRoleOrProvider(t *testing.T) {
	s := newSite(t)
	s.signIn("root", "root")
	for name, body := range map[string]map[string]any{
		"a typo in the role":  {"provider": "fake", "kind": "user", "selector": "ana", "roles": []string{"reed"}},
		"an unknown provider": {"provider": "ldap", "kind": "user", "selector": "ana", "roles": []string{"read"}},
		"no roles":            {"provider": "fake", "kind": "user", "selector": "ana", "roles": []string{}},
		"an unknown field":    {"provider": "fake", "kind": "user", "selector": "ana", "roles": []string{"read"}, "admin": true},
	} {
		if code, _ := s.send("POST", "/v1/admin/bindings", body); code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", name, code)
		}
	}
	if bs, _ := s.store.List(bg); len(bs) != 0 {
		t.Errorf("a refused binding was kept: %+v", bs)
	}
}

func TestNoDenyBindingMayTakeTheAdminRoleFromAnyone(t *testing.T) {
	s := newSite(t)
	s.signIn("root", "root")
	for name, body := range map[string]map[string]any{
		"from the caller":     {"provider": "fake", "kind": "group", "selector": "root", "roles": []string{"admin"}, "deny": true},
		"from another person": {"provider": "fake", "kind": "user", "selector": "mallory", "roles": []string{"admin"}, "deny": true},
		"from a group":        {"provider": "fake", "kind": "group", "selector": "ops", "roles": []string{"admin"}, "deny": true},
		"among other roles":   {"provider": "fake", "kind": "user", "selector": "mallory", "roles": []string{"read", "admin"}, "deny": true},
	} {
		if code, out := s.send("POST", "/v1/admin/bindings", body); code != http.StatusConflict {
			t.Errorf("a deny of admin %s = %d %s, want 409", name, code, out)
		}
	}
	if code, _ := s.get("/v1/admin/bindings"); code != http.StatusOK {
		t.Errorf("the administrator lost access: %d", code)
	}
	if bs, _ := s.store.List(bg); len(bs) != 0 {
		t.Errorf("a refused binding was kept: %+v", bs)
	}
	if code, out := s.send("POST", "/v1/admin/bindings", map[string]any{"provider": "fake", "kind": "user", "selector": "mallory", "roles": []string{"read"}, "deny": true}); code != http.StatusCreated {
		t.Errorf("a deny of read = %d %s, want 201", code, out)
	}
}

func TestOneAdministratorCannotLockTheOthersOutByDenyingARoleThatIncludesAdmin(t *testing.T) {
	db := databasetest.One(t, models())
	store := NewStore(db)
	roles, err := server.NewRoleMap([]server.RoleRule{{Roles: []server.Role{"owner"}, Provider: "fake", Group: "root"}})
	if err != nil {
		t.Fatal(err)
	}
	roles, err = roles.WithHierarchy(map[server.Role][]server.Role{"owner": {RoleAdmin, "read"}})
	if err != nil {
		t.Fatal(err)
	}
	comp := NewComponent(store, []server.Role{RoleAdmin, "read", "owner"}, []string{"fake"}, roles)
	for _, deny := range []string{"owner", string(RoleAdmin)} {
		if code := postDeny(t, db, store, roles, comp, deny); code != http.StatusConflict {
			t.Errorf("a deny of %s, which gives or is admin = %d, want 409", deny, code)
		}
	}
}

func TestEveryChangeAndEverySignInIsInTheAuditTrailWithWhoDidIt(t *testing.T) {
	s := newSite(t)
	s.signIn("root", "root")
	s.send("POST", "/v1/admin/bindings", map[string]any{"provider": "fake", "kind": "user", "selector": "ana", "roles": []string{"read"}})
	s.send("POST", "/v1/admin/bindings", map[string]any{"provider": "fake", "kind": "user", "selector": "ana", "roles": []string{"reed"}})
	events, _, err := s.store.Events(bg, EventQuery{})
	if err != nil {
		t.Fatal(err)
	}
	var seen []string
	for _, e := range events {
		seen = append(seen, e.Action+":"+e.Outcome+":"+e.Actor)
	}
	for _, want := range []string{"sign_in:ok:fake:root", "binding.create:ok:fake:root"} {
		found := false
		for _, got := range seen {
			if got == want {
				found = true
			}
		}
		if !found {
			t.Errorf("audit trail %v lacks %s", seen, want)
		}
	}
	for _, e := range events {
		if e.Action == "binding.create" && strings.Contains(e.Target, "reed") {
			t.Errorf("a refused binding was recorded as made: %+v", e)
		}
	}
}

func TestTheEffectiveRolesOfAnIdentityAreWhatTheServerWouldGrant(t *testing.T) {
	s := newSite(t)
	s.signIn("root", "root")
	s.send("POST", "/v1/admin/bindings", map[string]any{"provider": "fake", "kind": "group", "selector": "eng-*", "roles": []string{"read"}})
	code, body := s.get("/v1/admin/effective?provider=fake&subject=ana&group=eng-api")
	if code != http.StatusOK || !strings.Contains(body, `"read"`) || strings.Contains(body, `"admin"`) {
		t.Fatalf("effective = %d %s, want read and not admin", code, body)
	}
}

func TestASelectorWithSpacesAroundItIsKeptTrimmedAndTakesEffectForThePersonItNames(t *testing.T) {
	s := newSite(t)
	s.signIn("root", "root")
	code, body := s.send("POST", "/v1/admin/bindings", map[string]any{"provider": "fake", "kind": "user", "selector": "  ana\t", "roles": []string{"admin"}})
	if code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, body)
	}
	bs, _ := s.store.List(bg)
	if len(bs) != 1 || bs[0].Selector != "ana" {
		t.Fatalf("the binding was kept as %+v, want the selector trimmed to ana", bs)
	}
	ana := s.another()
	ana.signIn("ana")
	if code, _ := ana.get("/v1/admin/bindings"); code != http.StatusOK {
		t.Errorf("a binding for a padded name did not reach the person it names: %d", code)
	}
}

func TestAnAdministratorCannotDeleteTheBindingThatGivesThemTheAdminRole(t *testing.T) {
	s := newSite(t)
	s.signIn("root", "root") // admin by the config rule
	code, body := s.send("POST", "/v1/admin/bindings", map[string]any{"provider": "fake", "kind": "user", "selector": "ana", "roles": []string{"admin"}})
	if code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, body)
	}
	var made struct{ Bindings []Binding }
	_ = json.Unmarshal([]byte(body), &made)
	id := itoa(made.Bindings[0].ID)

	ana := s.another()
	ana.signIn("ana")
	if code, _ := ana.send("DELETE", "/v1/admin/bindings/"+id, nil); code != http.StatusConflict {
		t.Fatalf("ana deleting her own grant = %d, want 409", code)
	}
	if code, _ := ana.get("/v1/admin/bindings"); code != http.StatusOK {
		t.Fatalf("ana lost the role anyway: %d", code)
	}
	// Someone else may remove it.
	if code, _ := s.send("DELETE", "/v1/admin/bindings/"+id, nil); code != http.StatusNoContent {
		t.Fatalf("root deleting ana's grant = %d, want 204", code)
	}
}

func TestDeletingABindingThatDoesNotCostTheCallerTheirRoleIsAllowed(t *testing.T) {
	s := newSite(t)
	s.signIn("root", "root")
	_, body := s.send("POST", "/v1/admin/bindings", map[string]any{"provider": "fake", "kind": "user", "selector": "bob", "roles": []string{"read"}})
	var made struct{ Bindings []Binding }
	_ = json.Unmarshal([]byte(body), &made)
	if code, _ := s.send("DELETE", "/v1/admin/bindings/"+itoa(made.Bindings[0].ID), nil); code != http.StatusNoContent {
		t.Fatalf("an unrelated delete = %d, want 204", code)
	}
}

// The admin page offers a binding's provider and roles as choices, so a typo in a
// security rule cannot be typed. The choices are the ones the create route accepts,
// and are for administrators only.
func TestTheOptionsNameTheProvidersAndRolesABindingMayUseAndNeedTheAdminRole(t *testing.T) {
	s := newSite(t)
	staff := s.another()
	staff.signIn("ana", "staff")
	if code, _ := staff.get("/v1/admin/options"); code != http.StatusForbidden {
		t.Errorf("a person without the admin role got %d, want 403", code)
	}
	s.signIn("root", "root")
	code, body := s.get("/v1/admin/options")
	if code != http.StatusOK {
		t.Fatalf("options = %d %s", code, body)
	}
	var got struct {
		Providers []string `json:"providers"`
		Roles     []string `json:"roles"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Providers, []string{"fake"}) || !reflect.DeepEqual(got.Roles, []string{"admin", "read", "write"}) {
		t.Errorf("options = %+v, want the configured provider and the declared roles", got)
	}
	// Every choice offered is one the create route accepts, so a form built from the
	// options never offers what the server then refuses.
	for _, role := range got.Roles {
		if code, body := s.send("POST", "/v1/admin/bindings", map[string]any{"provider": got.Providers[0], "kind": "user", "selector": "u-" + role, "roles": []string{role}}); code != http.StatusCreated {
			t.Errorf("the offered role %q was refused: %d %s", role, code, body)
		}
	}
}

// With no provider configured the list is empty and says so: an empty array, not
// null, since a form maps over it.
func TestTheOptionsAreEmptyListsAndNotNullWhenNothingIsConfigured(t *testing.T) {
	c := NewComponent(nil, nil, nil, nil)
	rec := httptest.NewRecorder()
	c.options(rec, httptest.NewRequest(http.MethodGet, "/v1/admin/options", nil))
	if got := strings.TrimSpace(rec.Body.String()); got != `{"providers":[],"roles":[],"token_roles":{}}` {
		t.Errorf("options with nothing configured = %s", got)
	}
}

// The roles of one request are written one at a time. If the request fails part way, the
// ones already written stay, and asking again completes the set: a binding that exists is
// returned as it is and not refused. That is what makes a retry safe, and why the writes
// need no transaction.
func TestAskingAgainForRolesWhereSomeAlreadyExistCompletesTheSet(t *testing.T) {
	s := newSite(t)
	s.signIn("root", "root")
	one := map[string]any{"provider": "fake", "kind": "group", "selector": "eng", "roles": []string{"read"}}
	if code, body := s.send("POST", "/v1/admin/bindings", one); code != http.StatusCreated {
		t.Fatalf("first request = %d %s", code, body)
	}
	all := map[string]any{"provider": "fake", "kind": "group", "selector": "eng", "roles": []string{"read", "write"}}
	code, body := s.send("POST", "/v1/admin/bindings", all)
	if code != http.StatusCreated {
		t.Fatalf("the repeated request = %d %s, want 201", code, body)
	}
	var made struct {
		Bindings []Binding `json:"bindings"`
	}
	if err := json.Unmarshal([]byte(body), &made); err != nil || len(made.Bindings) != 2 {
		t.Fatalf("the repeated request returned %d bindings (%v), want both roles", len(made.Bindings), err)
	}
	// Rule 10: the table holds two bindings and not three, so the repeat found the first
	// and did not write it again.
	_, listed := s.get("/v1/admin/bindings")
	var all2 struct {
		Bindings []Binding `json:"bindings"`
	}
	_ = json.Unmarshal([]byte(listed), &all2)
	if len(all2.Bindings) != 2 {
		t.Errorf("after the repeat there are %d bindings, want 2", len(all2.Bindings))
	}
}

// Two administrators who hold the role only through bindings can each delete the other's.
// Each deletion leaves its caller an administrator, but both landing leaves none, and
// recovering takes the configuration file or the database. The check and the delete are
// one step under a lock, so the second sees the first's result and is refused.
func TestTwoAdministratorsDeletingEachOthersBindingAtOnceDoNotLeaveNoAdministrator(t *testing.T) {
	databasetest.Each(t, models(), func(t *databasetest.Sub) {
		ctx := context.Background()
		store := NewStore(t.DB)
		roles, err := server.NewRoleMap(nil)
		if err != nil {
			t.Fatal(err)
		}
		alice, err := store.Create(ctx, Binding{Provider: "fake", Kind: KindUser, Selector: "alice", Role: string(RoleAdmin)}, "test")
		if err != nil {
			t.Fatal(err)
		}
		bob, err := store.Create(ctx, Binding{Provider: "fake", Kind: KindUser, Selector: "bob", Role: string(RoleAdmin)}, "test")
		if err != nil {
			t.Fatal(err)
		}

		// Each guard decides, then waits for the other to have decided, or for half a second.
		// Unlocked, both decide on the rules as they are and both are let through. Locked,
		// the second cannot decide until the first has finished, so the first's wait ends
		// by timeout and the second decides on what is left.
		var mu sync.Mutex
		arrivals := 0
		both := make(chan struct{})
		guard := func(caller string) func([]server.RoleRule) bool {
			return func(rest []server.RoleRule) bool {
				removes := !roles.GrantWith(server.Identity{Provider: "fake", Subject: caller}, rest).Has(RoleAdmin)
				mu.Lock()
				arrivals++
				if arrivals == 2 {
					close(both)
				}
				mu.Unlock()
				select {
				case <-both:
				case <-time.After(500 * time.Millisecond):
				}
				return removes
			}
		}

		errs := make(chan error, 2)
		go func() { _, err := store.DeleteUnless(ctx, bob.ID, guard("alice")); errs <- err }()
		go func() { _, err := store.DeleteUnless(ctx, alice.ID, guard("bob")); errs <- err }()
		var done, refused int
		for i := 0; i < 2; i++ {
			switch err := <-errs; {
			case err == nil:
				done++
			case errors.Is(err, ErrWouldRemoveAdmin):
				refused++
			default:
				t.Fatalf("a deletion failed for another reason: %v", err)
			}
		}
		if done != 1 || refused != 1 {
			t.Errorf("%d deletions went through and %d were refused, want one each", done, refused)
		}
		if left, _ := store.List(ctx); len(left) != 1 {
			t.Errorf("%d bindings are left, want 1: no administrator is left otherwise", len(left))
		}
	})
}

// Rule 10: a deletion that does not cost the caller the role goes through, and a binding
// that is not there is not found, so the refusal above is the guard's.
func TestDeleteUnlessRemovesWhatTheGuardAllowsAndReportsWhatIsMissing(t *testing.T) {
	databasetest.Each(t, models(), func(t *databasetest.Sub) {
		ctx := context.Background()
		store := NewStore(t.DB)
		b, err := store.Create(ctx, Binding{Provider: "fake", Kind: KindGroup, Selector: "eng", Role: "read"}, "test")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.DeleteUnless(ctx, b.ID+100, nil); !errors.Is(err, ErrNotFound) {
			t.Errorf("a missing binding: %v, want ErrNotFound", err)
		}
		if _, err := store.DeleteUnless(ctx, b.ID, func([]server.RoleRule) bool { return true }); !errors.Is(err, ErrWouldRemoveAdmin) {
			t.Errorf("a guard that says it removes the role: %v, want ErrWouldRemoveAdmin", err)
		}
		if left, _ := store.List(ctx); len(left) != 1 {
			t.Fatalf("a refused deletion removed the binding: %d left", len(left))
		}
		got, err := store.DeleteUnless(ctx, b.ID, func(rest []server.RoleRule) bool { return len(rest) != 0 })
		if err != nil || got.Selector != "eng" {
			t.Errorf("an allowed deletion = %+v, %v", got, err)
		}
		if left, _ := store.List(ctx); len(left) != 0 {
			t.Errorf("%d bindings are left after the deletion", len(left))
		}
	})
}

// A failure reading the bindings for an access check is reported through the same hook as
// every other store fault, so an operator chasing intermittent failures sees this route's.
func TestAFailureReadingTheBindingsForAnAccessCheckIsReportedToTheOperator(t *testing.T) {
	databasetest.Each(t, models(), func(t *databasetest.Sub) {
		store := NewStore(t.DB)
		var reported []string
		store.OnError = func(op string, _ error) { reported = append(reported, op) }
		roles, err := server.NewRoleMap(nil)
		if err != nil {
			t.Fatal(err)
		}
		c := NewComponent(store, []server.Role{RoleAdmin}, []string{"fake"}, roles)
		check := func() int {
			rec := httptest.NewRecorder()
			c.effective(rec, httptest.NewRequest(http.MethodGet, "/v1/admin/effective?provider=fake&subject=ana", nil))
			return rec.Code
		}
		// Rule 10: while the table is there nothing is reported, so a report means a fault.
		if code := check(); code != http.StatusOK || len(reported) != 0 {
			t.Fatalf("a healthy check = %d with %v reported", code, reported)
		}
		if err := t.DB.Migrator().DropTable("access_bindings"); err != nil {
			t.Fatal(err)
		}
		if code := check(); code != http.StatusInternalServerError || len(reported) != 1 {
			t.Errorf("a failed check = %d with %d reported, want 500 and one report", code, len(reported))
		}
	})
}

// A binding the store refuses as malformed is refused with a 400, and the audit trail says
// so as it does for the other refusals. Otherwise a run of malformed requests leaves no
// trace.
func TestABindingTheStoreRefusesIsAuditedAsDenied(t *testing.T) {
	s := newSite(t)
	s.signIn("root", "root")
	code, _ := s.send("POST", "/v1/admin/bindings", map[string]any{"provider": "fake", "kind": "team", "selector": "eng", "roles": []string{"read"}})
	if code != http.StatusBadRequest {
		t.Fatalf("a binding of kind team = %d, want 400", code)
	}
	_, body := s.get("/v1/admin/audit?action=binding.create")
	var trail struct {
		Events []Event `json:"events"`
	}
	if err := json.Unmarshal([]byte(body), &trail); err != nil {
		t.Fatal(err)
	}
	if len(trail.Events) != 1 || trail.Events[0].Outcome != "denied" || trail.Events[0].Actor != "fake:root" {
		t.Fatalf("the audit trail = %+v, want one denied binding.create by fake:root", trail.Events)
	}
	// Rule 10: a binding that is accepted is audited as ok, not as denied.
	if code, _ := s.send("POST", "/v1/admin/bindings", map[string]any{"provider": "fake", "kind": "group", "selector": "eng", "roles": []string{"read"}}); code != http.StatusCreated {
		t.Fatalf("a good binding = %d", code)
	}
	_, body = s.get("/v1/admin/audit?action=binding.create")
	_ = json.Unmarshal([]byte(body), &trail)
	var ok, denied int
	for _, e := range trail.Events {
		switch e.Outcome {
		case "ok":
			ok++
		case "denied":
			denied++
		}
	}
	if ok != 1 || denied != 1 {
		t.Errorf("the trail holds %d ok and %d denied, want one of each", ok, denied)
	}
}

// A refused deletion leaves a trace, as the other refusals do: who tried, and why it was
// refused.
func TestARefusedDeletionOfTheCallersOwnAdminGrantIsAuditedAsDenied(t *testing.T) {
	s := newSite(t)
	s.signIn("root", "root")
	code, body := s.send("POST", "/v1/admin/bindings", map[string]any{"provider": "fake", "kind": "user", "selector": "ana", "roles": []string{"admin"}})
	if code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, body)
	}
	var made struct{ Bindings []Binding }
	_ = json.Unmarshal([]byte(body), &made)
	ana := s.another()
	ana.signIn("ana")
	if code, _ := ana.send("DELETE", "/v1/admin/bindings/"+itoa(made.Bindings[0].ID), nil); code != http.StatusConflict {
		t.Fatalf("ana deleting her own grant = %d, want 409", code)
	}
	_, out := s.get("/v1/admin/audit?action=binding.delete")
	var trail struct {
		Events []Event `json:"events"`
	}
	if err := json.Unmarshal([]byte(out), &trail); err != nil {
		t.Fatal(err)
	}
	if len(trail.Events) != 1 || trail.Events[0].Outcome != "denied" || trail.Events[0].Actor != "fake:ana" {
		t.Fatalf("the audit trail = %+v, want one denied binding.delete by fake:ana", trail.Events)
	}
	// Rule 10: a deletion that goes through is audited as ok, so the one above is the refusal.
	if code, _ := s.send("DELETE", "/v1/admin/bindings/"+itoa(made.Bindings[0].ID), nil); code != http.StatusNoContent {
		t.Fatalf("root deleting it = %d", code)
	}
	_, out = s.get("/v1/admin/audit?action=binding.delete")
	_ = json.Unmarshal([]byte(out), &trail)
	var ok, denied int
	for _, e := range trail.Events {
		switch e.Outcome {
		case "ok":
			ok++
		case "denied":
			denied++
		}
	}
	if ok != 1 || denied != 1 {
		t.Errorf("the trail holds %d ok and %d denied, want one of each", ok, denied)
	}
}
