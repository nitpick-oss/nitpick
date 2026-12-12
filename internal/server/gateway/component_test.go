package gateway

import (
	"bytes"
	"encoding/json"
	"fmt"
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
	"github.com/nitpick-oss/nitpick/internal/server/access"
)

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
	t    *testing.T
	ts   *httptest.Server
	rig  *rig
	anon *http.Client
}

type person struct {
	s    *site
	c    *http.Client
	csrf string
}

func newSite(t *testing.T, r *rig) *site {
	t.Helper()
	roles, err := server.NewRoleMap([]server.RoleRule{{Roles: []server.Role{access.RoleAdmin}, Provider: "fake", Group: "root"}})
	if err != nil {
		t.Fatal(err)
	}
	srv, err := server.New(server.Config{
		DB: r.db, Components: []server.Component{NewComponent(r.store, r.acc)}, Providers: []server.Provider{fakeProvider{}}, Roles: roles,
		Rules: r.acc, Audit: r.acc,
		Assets: fstest.MapFS{"manifest.json": {Data: []byte(`{"app.css":"app.0123456789ab.css","app.js":"app.0123456789ab.js","theme.js":"theme.0123456789ab.js"}`)}, "app.0123456789ab.css": {Data: []byte("x")}, "app.0123456789ab.js": {Data: []byte("x")}, "theme.0123456789ab.js": {Data: []byte("x")}},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewTLSServer(srv)
	t.Cleanup(ts.Close)
	return &site{t: t, ts: ts, rig: r, anon: &http.Client{Transport: ts.Client().Transport}}
}

func (s *site) browser() *person {
	jar, _ := cookiejar.New(nil)
	return &person{s: s, c: &http.Client{Transport: s.ts.Client().Transport, Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func between(tb testing.TB, s, a, b string) string {
	tb.Helper()
	i := strings.Index(s, a)
	if i < 0 {
		tb.Fatalf("%q not found", a)
	}
	i += len(a)
	j := strings.Index(s[i:], b)
	if j < 0 {
		tb.Fatalf("%q not found after %q", b, a)
	}
	return s[i : i+j]
}

func (p *person) signIn(user string, groups ...string) *person {
	p.s.t.Helper()
	resp, err := p.c.Get(p.s.ts.URL + "/auth/login")
	if err != nil {
		p.s.t.Fatal(err)
	}
	page, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	token := between(p.s.t, string(page), `name="csrf_token" value="`, `"`)
	resp, err = p.c.PostForm(p.s.ts.URL+"/auth/fake/login", url.Values{"username": {user}, "groups": {strings.Join(groups, " ")}, "csrf_token": {token}})
	if err != nil {
		p.s.t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		p.s.t.Fatalf("sign-in answered %d", resp.StatusCode)
	}
	resp, err = p.c.Get(p.s.ts.URL + "/ui/")
	if err != nil {
		p.s.t.Fatal(err)
	}
	shell, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	raw := between(p.s.t, string(shell), `<meta name="nitpick-session" content="`, `">`)
	var info server.SessionInfo
	if err := json.Unmarshal([]byte(html.UnescapeString(raw)), &info); err != nil {
		p.s.t.Fatal(err)
	}
	p.csrf = info.CSRF
	return p
}

// do sends a request as this person, with the CSRF token unless withCSRF is false.
func (p *person) do(method, path string, body any, withCSRF bool) (int, string, http.Header) {
	p.s.t.Helper()
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		rd = strings.NewReader(b)
	default:
		raw, _ := json.Marshal(b)
		rd = bytes.NewReader(raw)
	}
	req, _ := http.NewRequest(method, p.s.ts.URL+path, rd)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", p.s.ts.URL)
	if withCSRF {
		req.Header.Set(server.CSRFHeader, p.csrf)
	}
	resp, err := p.c.Do(req)
	if err != nil {
		p.s.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(out), resp.Header
}

func (p *person) send(method, path string, body any) (int, string) {
	p.s.t.Helper()
	code, out, _ := p.do(method, path, body, true)
	return code, out
}

func eachSite(t *testing.T, fn func(t *databasetest.Sub, s *site)) {
	t.Helper()
	databasetest.Each(t, models(), func(t *databasetest.Sub) { fn(t, newSite(t.T, newRig(t.T, t.DB))) })
}

func (s *site) admin() *person { return s.browser().signIn("root", "root") }

const base = "/v1/gateway/admin"

func newProviderBody(name string) map[string]any {
	return map[string]any{"name": name, "kind": "openai", "base_url": "https://api.openai.com/v1", "api_key": liveKey}
}

func TestEveryAdminRouteRefusesAnonymousAndNonAdminCallersAndChangesNothing(t *testing.T) {
	eachSite(t, func(t *databasetest.Sub, s *site) {
		seed := mustProvider(t, s.rig, "seeded", KindOpenAI)
		m, _ := s.rig.store.CreateModel(bg, NewModel{ProviderID: seed.ID, UpstreamModel: "gpt-4o", Enabled: true}, "x")
		routes := []struct{ method, path string }{
			{"GET", base + "/options"}, {"GET", base + "/providers"}, {"POST", base + "/providers"},
			{"PUT", fmt.Sprintf("%s/providers/%d", base, seed.ID)}, {"DELETE", fmt.Sprintf("%s/providers/%d", base, seed.ID)},
			{"GET", fmt.Sprintf("%s/providers/%d/models", base, seed.ID)},
			{"GET", base + "/models"}, {"POST", base + "/models"},
			{"PUT", fmt.Sprintf("%s/models/%d", base, m.ID)}, {"DELETE", fmt.Sprintf("%s/models/%d", base, m.ID)},
		}
		staff := s.browser().signIn("ana", "staff") // signed in, but not an administrator
		for _, rt := range routes {
			req, _ := http.NewRequest(rt.method, s.ts.URL+rt.path, strings.NewReader(`{}`))
			resp, err := s.anon.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized {
				t.Errorf("anonymous %s %s = %d, want 401", rt.method, rt.path, resp.StatusCode)
			}
			if code, _, _ := staff.do(rt.method, rt.path, `{}`, true); code != http.StatusForbidden {
				t.Errorf("a non-admin %s %s = %d, want 403", rt.method, rt.path, code)
			}
		}
		ps, _ := s.rig.store.Providers(bg)
		ms, _ := s.rig.store.Models(bg)
		if len(ps) != 1 || ps[0].Name != "seeded" || len(ms) != 1 {
			t.Errorf("a refused call changed something: %+v %+v", ps, ms)
		}
	})
}

func TestAChangeWithoutTheCSRFTokenIsRefusedBeforeItRuns(t *testing.T) {
	eachSite(t, func(t *databasetest.Sub, s *site) {
		root := s.admin()
		code, _, _ := root.do("POST", base+"/providers", newProviderBody("no-csrf"), false)
		if code != http.StatusForbidden {
			t.Errorf("a POST with no CSRF token = %d, want 403", code)
		}
		if ps, _ := s.rig.store.Providers(bg); len(ps) != 0 {
			t.Errorf("a request with no CSRF token created a provider: %+v", ps)
		}
	})
}

func TestAnAdministratorManagesAProviderAndItsModelsAndNoAnswerCarriesTheKey(t *testing.T) {
	eachSite(t, func(t *databasetest.Sub, s *site) {
		root := s.admin()
		var seen strings.Builder
		keep := func(body string) { seen.WriteString(body) }

		code, body := root.send("GET", base+"/options", nil)
		keep(body)
		var opts struct {
			Kinds []struct {
				Kind             string `json:"kind"`
				SuggestedBaseURL string `json:"suggested_base_url"`
				Catalog          bool   `json:"catalog"`
			} `json:"kinds"`
			CatalogVersion string `json:"catalog_version"`
			CurrentKey     string `json:"current_key"`
		}
		if code != 200 || json.Unmarshal([]byte(body), &opts) != nil || len(opts.Kinds) != len(Kinds()) || opts.CurrentKey != s.rig.key.ID() || !strings.HasPrefix(opts.CatalogVersion, "v") {
			t.Fatalf("options = %d %s", code, body)
		}
		for _, k := range opts.Kinds {
			if k.Kind == "openai" && (!k.Catalog || k.SuggestedBaseURL == "") || k.Kind == "openrouter" && k.Catalog {
				t.Errorf("kind %s: %+v", k.Kind, k)
			}
		}

		code, body = root.send("POST", base+"/providers", newProviderBody("openai-main"))
		keep(body)
		var prov Provider
		if code != http.StatusCreated || json.Unmarshal([]byte(body), &prov) != nil || prov.Name != "openai-main" || !prov.KeySet || prov.CreatedBy != "fake:root" {
			t.Fatalf("create provider = %d %s", code, body)
		}
		if strings.Contains(body, "api_key") {
			t.Errorf("the create answer has an api_key field: %s", body)
		}

		code, body = root.send("POST", base+"/models", map[string]any{"provider_id": prov.ID, "upstream_model": "gpt-4o"})
		keep(body)
		var m ModelInfo
		if code != http.StatusCreated || json.Unmarshal([]byte(body), &m) != nil || m.Alias != "openai:gpt-4o" || !m.Enabled || !m.Callable || m.Effective.Source != SourceCatalog {
			t.Fatalf("create model = %d %s (enabled defaults to true)", code, body)
		}

		code, body = root.send("PUT", fmt.Sprintf("%s/models/%d", base, m.ID), map[string]any{"price": map[string]any{"input": 1.5, "output": 6.0}})
		keep(body)
		if code != 200 || json.Unmarshal([]byte(body), &m) != nil || m.Effective.Source != SourceAdmin || m.Effective.Card.Output != 6.0 || m.Catalog.Output != 10.0 {
			t.Fatalf("price a model = %d %s", code, body)
		}
		code, body = root.send("PUT", fmt.Sprintf("%s/models/%d", base, m.ID), map[string]any{"clear_price": true})
		keep(body)
		if code != 200 || json.Unmarshal([]byte(body), &m) != nil || m.Effective.Source != SourceCatalog {
			t.Fatalf("clear a price = %d %s", code, body)
		}

		code, body = root.send("PUT", fmt.Sprintf("%s/providers/%d", base, prov.ID), map[string]any{"enabled": false, "api_key": "sk-live-REPLACEMENT-0000000000000000-wxyz"})
		keep(body)
		if code != 200 || json.Unmarshal([]byte(body), &prov) != nil || prov.Enabled || prov.KeyHint != "wxyz" {
			t.Fatalf("update provider = %d %s", code, body)
		}

		for _, path := range []string{"/providers", "/models"} {
			code, body = root.send("GET", base+path, nil)
			keep(body)
			if code != 200 {
				t.Fatalf("GET %s = %d %s", path, code, body)
			}
		}
		_, body = root.send("GET", base+"/models", nil)
		if !strings.Contains(body, `"provider_enabled":false`) || !strings.Contains(body, `"callable":false`) {
			t.Errorf("a model of a disabled provider is shown callable: %s", body)
		}

		if code, _ = root.send("DELETE", fmt.Sprintf("%s/models/%d", base, m.ID), nil); code != http.StatusNoContent {
			t.Errorf("delete model = %d", code)
		}
		if code, _ = root.send("DELETE", fmt.Sprintf("%s/providers/%d", base, prov.ID), nil); code != http.StatusNoContent {
			t.Errorf("delete provider = %d", code)
		}

		// Across every answer above, in the database, and in the audit trail: neither key, whole or in part.
		everything := seen.String() + dump(t, s.rig)
		for _, leak := range []string{liveKey, liveKey[:20], "REPLACEMENT-0000", "sk-live-REPLACEMENT"} {
			if strings.Contains(everything, leak) {
				t.Errorf("%q appears in an answer, the database or the audit trail", leak)
			}
		}
	})
}

func TestEveryAdminAnswerIsMarkedNotToBeCached(t *testing.T) {
	eachSite(t, func(t *databasetest.Sub, s *site) {
		root := s.admin()
		for _, path := range []string{"/options", "/providers", "/models"} {
			if _, _, h := root.do("GET", base+path, nil, true); h.Get("Cache-Control") != "no-store" {
				t.Errorf("GET %s Cache-Control = %q, want no-store", path, h.Get("Cache-Control"))
			}
		}
		if _, _, h := root.do("POST", base+"/providers", newProviderBody("cc"), true); h.Get("Cache-Control") != "no-store" {
			t.Errorf("POST providers Cache-Control = %q", h.Get("Cache-Control"))
		}
	})
}

func TestBadInputIsRefusedWithAReasonAndTheReasonNeverRepeatsTheKey(t *testing.T) {
	eachSite(t, func(t *databasetest.Sub, s *site) {
		root := s.admin()
		for name, body := range map[string]map[string]any{
			"plain http":       {"name": "a", "kind": "openai", "base_url": "http://api.openai.com/v1", "api_key": liveKey},
			"a private host":   {"name": "b", "kind": "openai", "base_url": "https://10.0.0.5/v1", "api_key": liveKey},
			"an unknown kind":  {"name": "c", "kind": "anthropic", "base_url": "https://api.openai.com/v1", "api_key": liveKey},
			"a bad name":       {"name": "Bad Name", "kind": "openai", "base_url": "https://api.openai.com/v1", "api_key": liveKey},
			"a Bearer key":     {"name": "d", "kind": "openai", "base_url": "https://api.openai.com/v1", "api_key": "Bearer " + liveKey},
			"a key with space": {"name": "e", "kind": "openai", "base_url": "https://api.openai.com/v1", "api_key": liveKey + " extra"},
		} {
			code, out := root.send("POST", base+"/providers", body)
			if code != http.StatusBadRequest {
				t.Errorf("%s: %d %s, want 400", name, code, out)
			}
			if strings.Contains(out, liveKey) || strings.Contains(out, liveKey[:20]) {
				t.Errorf("%s: the answer repeats the key: %s", name, out)
			}
			var e struct {
				Error string `json:"error"`
			}
			if json.Unmarshal([]byte(out), &e) != nil || e.Error == "" {
				t.Errorf("%s: the answer has no reason: %s", name, out)
			}
		}
		denied := 0
		for _, e := range events(t, s.rig) {
			if e.Outcome == "denied" && e.Action == "gateway.provider.create" {
				denied++
			}
			if strings.Contains(e.Detail, liveKey[:20]) {
				t.Errorf("an audit event repeats the key: %+v", e)
			}
		}
		if denied != 6 {
			t.Errorf("%d refusals were recorded, want 6", denied)
		}
	})
}

func TestABodyThatIsNotWhatARouteTakesIsRefusedWithoutEchoingIt(t *testing.T) {
	eachSite(t, func(t *databasetest.Sub, s *site) {
		root := s.admin()
		withKey := fmt.Sprintf(`{"name":"x","kind":"openai","base_url":"https://api.openai.com/v1","api_key":%q,"admin":true}`, liveKey)
		for name, body := range map[string]string{
			"an unknown field": withKey,
			"not JSON":         "api_key=" + liveKey,
			"a list":           `["` + liveKey + `"]`,
			"too large":        `{"name":"` + strings.Repeat("a", maxBody+10) + `"}`,
			// Valid, and refused only for its size: without a limit this would create a provider.
			"padded past the limit": strings.Repeat(" ", maxBody+10) + `{"name":"padded","kind":"openai","base_url":"https://api.openai.com/v1","api_key":"` + liveKey + `"}`,
		} {
			code, out := root.send("POST", base+"/providers", body)
			if code != http.StatusBadRequest || strings.Contains(out, liveKey) || strings.Contains(out, "admin") {
				t.Errorf("%s: %d %s, want a 400 that repeats nothing", name, code, out)
			}
		}
		if ps, _ := s.rig.store.Providers(bg); len(ps) != 0 {
			t.Errorf("a malformed body created a provider: %+v", ps)
		}
	})
}

func TestADuplicateIsAConflictAndAnUnknownIdIsNotFound(t *testing.T) {
	eachSite(t, func(t *databasetest.Sub, s *site) {
		root := s.admin()
		if code, _ := root.send("POST", base+"/providers", newProviderBody("dup")); code != http.StatusCreated {
			t.Fatalf("first create = %d", code)
		}
		if code, out := root.send("POST", base+"/providers", newProviderBody("dup")); code != http.StatusConflict || !strings.Contains(out, "dup") {
			t.Errorf("a duplicate = %d %s, want 409", code, out)
		}
		for _, rt := range []struct{ method, path string }{
			{"PUT", base + "/providers/999"}, {"DELETE", base + "/providers/999"}, {"PUT", base + "/models/999"}, {"DELETE", base + "/models/999"},
			{"PUT", base + "/providers/abc"}, {"DELETE", base + "/providers/0"}, {"PUT", base + "/models/-1"},
		} {
			if code, _ := root.send(rt.method, rt.path, `{"enabled":true}`); code != http.StatusNotFound {
				t.Errorf("%s %s = %d, want 404", rt.method, rt.path, code)
			}
		}
	})
}

func TestAModelCannotBeCreatedForAProviderThatIsNotThere(t *testing.T) {
	eachSite(t, func(t *databasetest.Sub, s *site) {
		root := s.admin()
		if code, out := root.send("POST", base+"/models", map[string]any{"provider_id": 999, "upstream_model": "gpt-4o"}); code != http.StatusBadRequest || !strings.Contains(out, "no provider") {
			t.Errorf("a model for no provider = %d %s", code, out)
		}
		p := mustProvider(t, s.rig, "p", KindOpenAI)
		for name, price := range map[string]map[string]any{"an input alone": {"input": 1.0}, "a negative rate": {"input": -1.0, "output": 1.0}, "empty": {}} {
			if code, out := root.send("POST", base+"/models", map[string]any{"provider_id": p.ID, "upstream_model": "gpt-4o", "price": price}); code != http.StatusBadRequest {
				t.Errorf("%s: %d %s, want 400", name, code, out)
			}
		}
		if code, out := root.send("POST", base+"/models", map[string]any{"provider_id": p.ID, "alias": "free", "upstream_model": "x", "price": map[string]any{"input": 0, "output": 0}}); code != http.StatusCreated || !strings.Contains(out, `"source":"admin"`) {
			t.Errorf("an explicit zero price = %d %s, want it accepted", code, out)
		}
	})
}

func TestAStoreFaultIsAGenericAnswerAnErrorEventAndNeverTheDriversText(t *testing.T) {
	eachSite(t, func(t *databasetest.Sub, s *site) {
		var reported []string
		s.rig.store.OnError = func(op string, err error) { reported = append(reported, op+": "+err.Error()) }
		root := s.admin()

		if err := s.rig.db.WithContext(bg).Exec("DROP TABLE gateway_models").Error; err != nil {
			t.Fatal(err)
		}
		code, body := root.send("GET", base+"/models", nil)
		if code != http.StatusInternalServerError || strings.TrimSpace(body) != `{"error":"the gateway could not do that"}` {
			t.Fatalf("a store fault = %d %s, want a 500 that says nothing about the cause", code, body)
		}
		for _, leak := range []string{"gateway_models", "relation", "Table", "SQLSTATE", "pq:", "mysql", "gorm"} {
			if strings.Contains(body, leak) {
				t.Errorf("the answer shows the driver's text (%q): %s", leak, body)
			}
		}
		// The operator, who can act on it, is told the real cause.
		if len(reported) != 1 || !strings.Contains(reported[0], "gateway.model.list") || !strings.Contains(reported[0], "gateway_models") {
			t.Errorf("the operator log = %v, want one line with the real cause", reported)
		}
		var found bool
		for _, e := range events(t, s.rig) {
			found = found || e.Action == "gateway.model.list" && e.Outcome == "error" && e.Actor == "fake:root"
			if strings.Contains(e.Detail, "gateway_models") {
				t.Errorf("an audit event carries the driver's text: %+v", e)
			}
		}
		if !found {
			t.Error("no error event in the audit trail")
		}

		// Health is where a database fault shows, so the server's /healthz can say so.
		if err := s.rig.store.Health(bg); err != nil {
			t.Fatalf("Health failed over a table it does not read: %v", err)
		}
		if err := s.rig.db.WithContext(bg).Exec("DROP TABLE gateway_providers").Error; err != nil {
			t.Fatal(err)
		}
		if err := s.rig.store.Health(bg); err == nil {
			t.Error("Health said the gateway was well with its providers table gone")
		}
		if code, _ := root.send("GET", base+"/providers", nil); code != http.StatusInternalServerError {
			t.Errorf("GET providers over a missing table = %d, want 500", code)
		}
	})
}

func TestAnUpdateTheServerRefusesChangesNothing(t *testing.T) {
	eachSite(t, func(t *databasetest.Sub, s *site) {
		root := s.admin()
		p := mustProvider(t, s.rig, "p", KindOpenAI)
		m, err := s.rig.store.CreateModel(bg, NewModel{ProviderID: p.ID, UpstreamModel: "gpt-4o", Enabled: true}, "x")
		if err != nil {
			t.Fatal(err)
		}
		// Both are read back from the database before and after, so the same precision is compared with itself.
		providerBefore, _ := s.rig.store.Providers(bg)
		modelBefore, _ := s.rig.store.Models(bg)
		// Each update changes something that is allowed and asks for something that is not.
		if code, _ := root.send("PUT", fmt.Sprintf("%s/providers/%d", base, p.ID), map[string]any{"enabled": false, "api_key": "abc"}); code != http.StatusBadRequest {
			t.Fatalf("a provider update with a short key = %d, want 400", code)
		}
		bad := map[string]any{"enabled": false, "upstream_model": "changed", "price": map[string]any{"input": -1, "output": 1}}
		if code, _ := root.send("PUT", fmt.Sprintf("%s/models/%d", base, m.ID), bad); code != http.StatusBadRequest {
			t.Fatalf("a model update with a bad price = %d, want 400", code)
		}
		providerAfter, _ := s.rig.store.Providers(bg)
		modelAfter, _ := s.rig.store.Models(bg)
		b, a := providerBefore[0], providerAfter[0]
		if !a.Enabled || a.KeyHint != b.KeyHint || a.SealedUnder != b.SealedUnder || !a.UpdatedAt.Equal(b.UpdatedAt) {
			t.Errorf("a refused update changed the provider: before %+v, after %+v", b, a)
		}
		mb, ma := modelBefore[0], modelAfter[0]
		if !ma.Enabled || ma.UpstreamModel != mb.UpstreamModel || ma.Price != nil || !ma.UpdatedAt.Equal(mb.UpdatedAt) {
			t.Errorf("a refused update changed the model: before %+v, after %+v", mb, ma)
		}
	})
}
