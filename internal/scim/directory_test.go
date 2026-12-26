package scim

import (
	"context"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"gorm.io/gorm"

	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
	"github.com/nitpick-oss/nitpick/internal/server"
)

func lookup(t *testing.T, a *api, provider, subject string) server.DirectoryEntry {
	t.Helper()
	e, err := NewDirectory(a.store).Lookup(bg, provider, subject)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestADirectoryAnswersOnlyForTheProviderItGoverns(t *testing.T) {
	a := newAPI(t, Config{Provider: "oidc", RequireProvisioned: true})
	a.mustUser("ana", nil)
	if e := lookup(t, a, "saml", "ana"); e.Governed || e.Known {
		t.Errorf("another provider = %+v, want ungoverned", e)
	}
	if e := lookup(t, a, "oidc", "ana"); !e.Governed || !e.Known || !e.Active {
		t.Errorf("the governed provider = %+v", e)
	}
}

func TestAPersonSCIMNeverListedIsRefusedOnlyWhenProvisioningIsRequired(t *testing.T) {
	strict := newAPI(t, Config{RequireProvisioned: true})
	if e := lookup(t, strict, "fake", "stranger"); !e.Governed || e.Known {
		t.Errorf("required: %+v, want governed and unknown", e)
	}
	loose := newAPI(t, Config{RequireProvisioned: false})
	if e := lookup(t, loose, "fake", "stranger"); !e.Governed || !e.Provisional || e.Known || !e.Active || !e.ReplaceGroups {
		t.Errorf("not required: %+v, want a provisional entry that lets them in and ignores the provider's groups", e)
	}
	both := newAPI(t, Config{RequireProvisioned: false, Groups: "both"})
	if e := lookup(t, both, "fake", "stranger"); !e.Provisional || e.ReplaceGroups {
		t.Errorf("groups both: %+v, want the provider's groups kept", e)
	}
	loose.mustUser("ana", nil)
	if e := lookup(t, loose, "fake", "ana"); !e.Governed || !e.Known {
		t.Errorf("not required, but listed: %+v, want governed", e)
	}
}

func TestADirectoryMatchesUserNameWithoutRegardToCaseAndExternalIDExactly(t *testing.T) {
	byName := newAPI(t, Config{})
	byName.mustUser("Ana.Lopez@Example.com", nil)
	if e := lookup(t, byName, "fake", "ana.lopez@EXAMPLE.com"); !e.Known {
		t.Error("a userName was not matched ignoring case")
	}
	byExt := newAPI(t, Config{Match: "externalId"})
	byExt.mustUser("ana", map[string]any{"externalId": "00uABC"})
	if e := lookup(t, byExt, "fake", "00uABC"); !e.Known {
		t.Error("an externalId was not matched")
	}
	if e := lookup(t, byExt, "fake", "00uabc"); e.Known {
		t.Error("an externalId was matched ignoring case")
	}
	if e := lookup(t, byExt, "fake", "ana"); e.Known {
		t.Error("the userName matched when externalId is the match")
	}
	legacy := NewStore(byExt.db, Config{})
	if _, _, err := legacy.CreateUser(bg, userInput{UserName: "bob"}); err != nil {
		t.Fatal(err)
	}
	if e := lookup(t, byExt, "fake", ""); e.Known {
		t.Error("an empty subject matched a user with no externalId")
	}
}

func TestADirectoryReportsAPersonsGroupsAndNotAnInactiveOnes(t *testing.T) {
	a := newAPI(t, Config{})
	id := a.mustUser("ana", nil)
	a.mustGroup("eng", id)
	a.mustGroup("ops", id)
	a.mustGroup("other")
	if e := lookup(t, a, "fake", "ana"); strings.Join(e.Groups, ",") != "eng,ops" {
		t.Errorf("groups = %v", e.Groups)
	}
	a.do("PATCH", "/Users/"+id, patch(map[string]any{"op": "replace", "path": "active", "value": false}))
	if e := lookup(t, a, "fake", "ana"); e.Active || len(e.Groups) != 0 {
		t.Errorf("inactive = %+v, want no groups", e)
	}
}

func TestSwitchingAPersonOffOrRemovingThemRaisesTheirRevocationCountEachTime(t *testing.T) {
	a := newAPI(t, Config{})
	id := a.mustUser("ana", nil)
	if e := lookup(t, a, "fake", "ana"); e.Generation != 0 {
		t.Fatalf("a new user has revoked %d times", e.Generation)
	}
	a.do("PATCH", "/Users/"+id, patch(map[string]any{"op": "replace", "path": "active", "value": false}))
	if e := lookup(t, a, "fake", "ana"); e.Generation != 1 {
		t.Errorf("after one switch off: generation %d, want 1", e.Generation)
	}
	a.do("PATCH", "/Users/"+id, patch(map[string]any{"op": "replace", "path": "active", "value": true}))
	a.do("PATCH", "/Users/"+id, patch(map[string]any{"op": "replace", "path": "active", "value": false}))
	if e := lookup(t, a, "fake", "ana"); e.Generation != 2 {
		t.Errorf("after a second: generation %d, want 2", e.Generation)
	}
	// Removing a person who was never switched off revokes too.
	id2 := a.mustUser("bob", nil)
	a.do("DELETE", "/Users/"+id2, nil)
	e := lookup(t, a, "fake", "bob")
	if !e.Governed || e.Known || e.Generation != 1 {
		t.Errorf("a removed person = %+v, want governed, unknown and revoked once", e)
	}
}

func TestRevocationsThatHappenAtTheSameTimeAreEachCounted(t *testing.T) {
	a := newAPI(t, Config{})
	const n = 12
	ids := make([]string, n)
	for i := range ids {
		ids[i] = a.mustUser(fmt.Sprintf("u%d", i), nil)
	}
	// Twelve people sharing one subject key cannot exist, so revoke one key twelve times
	// at once through the store's own transaction.
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := a.db.Transact(bg, func(tx *gorm.DB) error { return a.store.revoke(tx, "shared") }); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	var row revocationRow
	if err := a.db.Where("subject_key = ?", "shared").First(&row).Error; err != nil || row.Generation != n {
		t.Fatalf("%d revocations counted as %d (%v)", n, row.Generation, err)
	}
}

func TestARemovedPersonStaysRefusedEvenWhenNewPeopleMayJoinByTheProvidersSayAlone(t *testing.T) {
	a := newAPI(t, Config{RequireProvisioned: false})
	id := a.mustUser("ana", nil)
	a.do("DELETE", "/Users/"+id, nil)
	if e := lookup(t, a, "fake", "ana"); !e.Governed || e.Known {
		t.Errorf("a removed person = %+v, want refused", e)
	}
	if e := lookup(t, a, "fake", "never-listed"); !e.Provisional || e.Known {
		t.Errorf("a never-listed person = %+v, want let in provisionally", e)
	}
}

func TestRenamingAPersonRevokesTheSessionsOfTheNameTheyLeft(t *testing.T) {
	a := newAPI(t, Config{})
	id := a.mustUser("ana", nil)
	code, _, _ := a.do("PATCH", "/Users/"+id, patch(map[string]any{"op": "replace", "path": "userName", "value": "ana.new"}))
	if code != 200 {
		t.Fatal(code)
	}
	if e := lookup(t, a, "fake", "ana"); e.Known || e.Generation == 0 {
		t.Errorf("the old name = %+v, want revoked and unknown", e)
	}
	if e := lookup(t, a, "fake", "ana.new"); !e.Known || !e.Active {
		t.Errorf("the new name = %+v", e)
	}
}

// ---- with a real server

type provider struct{}

func (provider) ID() string               { return "fake" }
func (provider) Label() string            { return "Fake" }
func (provider) Form() server.LoginForm   { return server.FormCredentials }
func (provider) CrossSitePosts() []string { return nil }
func (provider) Mount(mux *http.ServeMux, host server.Host) {
	mux.HandleFunc("POST /auth/fake/login", func(w http.ResponseWriter, r *http.Request) {
		secret, ok := host.CSRF().PreSessionSecret(r)
		if !ok || host.CSRF().Token(secret) != r.PostFormValue(server.CSRFFormField) {
			http.Error(w, "csrf", http.StatusForbidden)
			return
		}
		host.SignIn(w, r, server.Identity{Provider: "fake", Subject: r.PostFormValue("username")}, "/ui/")
	})
}

type guarded struct{}

func (guarded) Name() string                 { return "guarded" }
func (guarded) Prefixes() []string           { return []string{"/v1/guarded/"} }
func (guarded) Health(context.Context) error { return nil }
func (guarded) Roles() []server.Role         { return []server.Role{"admin"} }
func (guarded) Routes() []server.Route {
	return []server.Route{{Pattern: "GET /v1/guarded/secret", Need: "admin", Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })}}
}

type site struct {
	t   *testing.T
	api *api
	ts  *httptest.Server
}

func newSite(t *testing.T, cfg Config) *site {
	t.Helper()
	cfg.Provider = "fake"
	db := databasetest.One(t, models())
	store := NewStore(db, cfg)
	tok, err := NewToken("okta", secret)
	if err != nil {
		t.Fatal(err)
	}
	roles, err := server.NewRoleMap([]server.RoleRule{{Roles: []server.Role{"admin"}, Provider: "fake", Group: "ops"}})
	if err != nil {
		t.Fatal(err)
	}
	au := &audit{}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv, err := server.New(server.Config{
		DB: db, Logger: log, Roles: roles, Directory: NewDirectory(store), Audit: au,
		Components: []server.Component{NewComponent(store, []Token{tok}, au, log), guarded{}},
		Providers:  []server.Provider{provider{}},
		Assets:     fstest.MapFS{"manifest.json": {Data: []byte(`{"app.css":"app.0123456789ab.css","app.js":"app.0123456789ab.js","theme.js":"theme.0123456789ab.js"}`)}, "app.0123456789ab.css": {Data: []byte("x")}, "app.0123456789ab.js": {Data: []byte("x")}, "theme.0123456789ab.js": {Data: []byte("x")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewTLSServer(srv)
	t.Cleanup(ts.Close)
	return &site{t: t, ts: ts, api: &api{t: t, ts: ts, store: store, audit: au, db: db, client: ts.Client()}}
}

// person is a browser: its own cookie jar.
type person struct {
	s *site
	c *http.Client
}

func (s *site) browser() *person {
	jar, _ := cookiejar.New(nil)
	return &person{s: s, c: &http.Client{Transport: s.ts.Client().Transport, Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func (p *person) get(path string) int {
	p.s.t.Helper()
	resp, err := p.c.Get(p.s.ts.URL + path)
	if err != nil {
		p.s.t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func (p *person) signIn(user string) int {
	p.s.t.Helper()
	resp, err := p.c.Get(p.s.ts.URL + "/auth/login")
	if err != nil {
		p.s.t.Fatal(err)
	}
	page, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	i := strings.Index(string(page), `name="csrf_token" value="`) + len(`name="csrf_token" value="`)
	token := html.UnescapeString(string(page)[i : i+strings.Index(string(page)[i:], `"`)])
	resp, err = p.c.PostForm(p.s.ts.URL+"/auth/fake/login", url.Values{"username": {user}, "csrf_token": {token}})
	if err != nil {
		p.s.t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func TestAPersonSCIMNeverListedCannotSignInAndAProvisionedOneCan(t *testing.T) {
	s := newSite(t, Config{RequireProvisioned: true})
	if code := s.browser().signIn("stranger"); code != http.StatusForbidden {
		t.Fatalf("an unprovisioned sign-in = %d, want 403", code)
	}
	s.api.mustUser("ana", nil)
	if code := s.browser().signIn("ana"); code != http.StatusSeeOther {
		t.Fatalf("a provisioned sign-in = %d, want 303", code)
	}
}

func TestASCIMGroupGrantsTheRoleItsNameSelectsAndLosingTheGroupTakesItAwayAtOnce(t *testing.T) {
	s := newSite(t, Config{RequireProvisioned: true})
	ana := s.api.mustUser("ana", nil)
	ops := s.api.mustGroup("ops", ana)
	p := s.browser()
	if p.signIn("ana") != http.StatusSeeOther {
		t.Fatal("sign-in failed")
	}
	if code := p.get("/v1/guarded/secret"); code != http.StatusOK {
		t.Fatalf("a member of ops = %d, want 200", code)
	}
	s.api.do("PATCH", "/Groups/"+ops, patch(map[string]any{"op": "remove", "path": `members[value eq "` + ana + `"]`}))
	if code := p.get("/v1/guarded/secret"); code != http.StatusForbidden {
		t.Fatalf("after leaving ops = %d, want 403 on the very next request", code)
	}
	s.api.do("PATCH", "/Groups/"+ops, patch(map[string]any{"op": "add", "path": "members", "value": []map[string]string{{"value": ana}}}))
	if code := p.get("/v1/guarded/secret"); code != http.StatusOK {
		t.Fatalf("after rejoining ops = %d, want 200", code)
	}
}

func TestSwitchingAPersonOffEndsTheirOpenSessionAndSwitchingThemOnDoesNotReviveIt(t *testing.T) {
	s := newSite(t, Config{RequireProvisioned: true})
	ana := s.api.mustUser("ana", nil)
	s.api.mustGroup("ops", ana)
	p := s.browser()
	p.signIn("ana")
	if p.get("/v1/guarded/secret") != http.StatusOK {
		t.Fatal("not signed in")
	}
	s.api.do("PATCH", "/Users/"+ana, patch(map[string]any{"op": "replace", "path": "active", "value": false}))
	if code := p.get("/v1/guarded/secret"); code != http.StatusUnauthorized {
		t.Fatalf("a deactivated person's open session = %d, want 401", code)
	}
	if code := p.signIn("ana"); code != http.StatusForbidden {
		t.Fatalf("a deactivated person signing in = %d, want 403", code)
	}
	time.Sleep(20 * time.Millisecond)
	s.api.do("PATCH", "/Users/"+ana, patch(map[string]any{"op": "replace", "path": "active", "value": true}))
	if code := p.get("/v1/guarded/secret"); code != http.StatusUnauthorized {
		t.Fatalf("the old session after reactivation = %d, want 401", code)
	}
	if p.signIn("ana") != http.StatusSeeOther || p.get("/v1/guarded/secret") != http.StatusOK {
		t.Fatal("a fresh sign-in after reactivation did not work")
	}
}

func TestRemovingAPersonAndAddingThemAgainDoesNotBringBackAnOldSession(t *testing.T) {
	s := newSite(t, Config{RequireProvisioned: true})
	ana := s.api.mustUser("ana", nil)
	g := s.api.mustGroup("ops", ana)
	p := s.browser()
	p.signIn("ana")
	if p.get("/v1/guarded/secret") != http.StatusOK {
		t.Fatal("not signed in")
	}
	if code, _, _ := s.api.do("DELETE", "/Users/"+ana, nil); code != http.StatusNoContent {
		t.Fatal(code)
	}
	if code := p.get("/v1/guarded/secret"); code != http.StatusUnauthorized {
		t.Fatalf("after removal = %d, want 401", code)
	}
	time.Sleep(20 * time.Millisecond)
	again := s.api.mustUser("ana", nil)
	s.api.do("PATCH", "/Groups/"+g, patch(map[string]any{"op": "add", "path": "members", "value": []map[string]string{{"value": again}}}))
	if code := p.get("/v1/guarded/secret"); code != http.StatusUnauthorized {
		t.Fatalf("the session from before removal, after the person was added again = %d, want 401", code)
	}
	if p.signIn("ana") != http.StatusSeeOther || p.get("/v1/guarded/secret") != http.StatusOK {
		t.Fatal("a fresh sign-in after the person was added again did not work")
	}
}

func TestEveryWriteToTheDirectoryIsInTheAuditTrailNamingTheToken(t *testing.T) {
	s := newSite(t, Config{})
	ana := s.api.mustUser("ana", nil)
	s.api.do("PATCH", "/Users/"+ana, patch(map[string]any{"op": "replace", "path": "active", "value": false}))
	s.api.mustGroup("ops", ana)
	s.api.do("DELETE", "/Users/"+ana, nil)
	for _, action := range []string{"scim.user.create", "scim.user.patch", "scim.group.create", "scim.user.delete"} {
		if !s.api.audit.has(action, "ok", "token:okta") {
			t.Errorf("no %s event naming token:okta", action)
		}
	}
	s.api.audit.mu.Lock()
	defer s.api.audit.mu.Unlock()
	for _, e := range s.api.audit.events {
		if e.Action == "scim.user.patch" && !strings.Contains(e.Detail, "deactivate") {
			t.Errorf("the patch that switched a person off does not say so: %+v", e)
		}
	}
}

func TestWhoseGroupsAGovernedPersonHasFollowsTheGroupsSetting(t *testing.T) {
	for mode, tc := range map[string]struct {
		groups  []string
		replace bool
	}{
		"":          {[]string{"ops"}, true},
		"directory": {[]string{"ops"}, true},
		"both":      {[]string{"ops"}, false},
		"provider":  {nil, false},
	} {
		a := newAPI(t, Config{Groups: mode})
		id := a.mustUser("ana", nil)
		a.mustGroup("ops", id)
		e := lookup(t, a, "fake", "ana")
		if strings.Join(e.Groups, ",") != strings.Join(tc.groups, ",") || e.ReplaceGroups != tc.replace {
			t.Errorf("groups %q: %v replace=%v, want %v replace=%v", mode, e.Groups, e.ReplaceGroups, tc.groups, tc.replace)
		}
	}
}

// One change that both switches a person off and renames them ends the sessions of the
// name they leave once. The count says how many times sessions were ended, so a second
// bump for the same change would misreport it.
func TestSwitchingAPersonOffAndRenamingThemInOneChangeRevokesTheOldNameOnce(t *testing.T) {
	a := newAPI(t, Config{})
	id := a.mustUser("ana", nil)
	code, _, _ := a.do("PATCH", "/Users/"+id, patch(
		map[string]any{"op": "replace", "path": "active", "value": false},
		map[string]any{"op": "replace", "path": "userName", "value": "ana.new"},
	))
	if code != 200 {
		t.Fatalf("patch = %d", code)
	}
	if e := lookup(t, a, "fake", "ana"); e.Generation != 1 {
		t.Errorf("the old name was revoked %d times by one change, want once", e.Generation)
	}
	// Rule 10: each half alone still revokes, so the count of one is not "nothing
	// happened".
	b := newAPI(t, Config{})
	id = b.mustUser("bob", nil)
	b.do("PATCH", "/Users/"+id, patch(map[string]any{"op": "replace", "path": "userName", "value": "bob.new"}))
	if e := lookup(t, b, "fake", "bob"); e.Generation != 1 {
		t.Errorf("a rename alone revoked the old name %d times, want once", e.Generation)
	}
	c := newAPI(t, Config{})
	id = c.mustUser("cy", nil)
	c.do("PATCH", "/Users/"+id, patch(map[string]any{"op": "replace", "path": "active", "value": false}))
	if e := lookup(t, c, "fake", "cy"); e.Generation != 1 {
		t.Errorf("a switch off alone revoked %d times, want once", e.Generation)
	}
}
