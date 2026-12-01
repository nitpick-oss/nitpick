package auth

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nitpick-oss/nitpick/internal/server"
)

// fakeOAuth is an OAuth 2.0 provider with a GitHub-shaped API.
type fakeOAuth struct {
	srv *httptest.Server

	mu       sync.Mutex
	user     map[string]any
	orgs     []map[string]any
	teams    []map[string]any
	codes    map[string]string // code to its PKCE challenge
	tokens   map[string]bool
	redirect string // where the user API sends a request, when set
	teamCode int    // status the teams API answers, when set
	requests []string
	seenAuth map[string][]string // path to the Authorization headers it saw
}

func newFakeOAuth(t *testing.T) *fakeOAuth {
	t.Helper()
	f := &fakeOAuth{
		user:     map[string]any{"id": float64(4242), "login": "ana", "name": "Ana Lopez"},
		orgs:     []map[string]any{{"login": "acme"}},
		teams:    []map[string]any{{"slug": "platform", "organization": map[string]any{"login": "acme"}}},
		codes:    map[string]string{},
		tokens:   map[string]bool{},
		seenAuth: map[string][]string{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		code := "code-" + q.Get("state")[:6]
		f.mu.Lock()
		f.codes[code] = q.Get("code_challenge")
		f.requests = append(f.requests, "authorize?"+r.URL.RawQuery)
		f.mu.Unlock()
		http.Redirect(w, r, q.Get("redirect_uri")+"?code="+code+"&state="+url.QueryEscape(q.Get("state")), http.StatusFound)
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f.mu.Lock()
		defer f.mu.Unlock()
		challenge, ok := f.codes[r.PostFormValue("code")]
		delete(f.codes, r.PostFormValue("code"))
		sum := sha256.Sum256([]byte(r.PostFormValue("code_verifier")))
		if !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != challenge || r.PostFormValue("client_secret") != "secret" {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		tok := "tok-" + r.PostFormValue("code")
		f.tokens[tok] = true
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"`+tok+`","token_type":"bearer","scope":"read:user"}`)
	})
	api := func(path string, body func() any) {
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
			f.mu.Lock()
			defer f.mu.Unlock()
			auth := r.Header.Get("Authorization")
			f.seenAuth[path] = append(f.seenAuth[path], auth)
			if !f.tokens[strings.TrimPrefix(auth, "Bearer ")] {
				http.Error(w, "no", http.StatusUnauthorized)
				return
			}
			if f.redirect != "" && path == "/user" {
				http.Redirect(w, r, f.redirect, http.StatusFound)
				return
			}
			if path == "/user/teams" && f.teamCode != 0 {
				http.Error(w, "no", f.teamCode)
				return
			}
			page := r.URL.Query().Get("page")
			w.Header().Set("Content-Type", "application/json")
			if page != "" && page != "1" {
				_, _ = io.WriteString(w, "[]")
				return
			}
			_ = json.NewEncoder(w).Encode(body())
		})
	}
	api("/user", func() any { return f.user })
	api("/user/orgs", func() any { return f.orgs })
	api("/user/teams", func() any { return f.teams })
	f.srv = httptest.NewTLSServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

type oauthSite struct {
	*site
	idp *fakeOAuth
	o   *OAuth2
}

func newOAuthSite(t *testing.T, idp *fakeOAuth, mod func(*OAuth2Config), rules ...server.RoleRule) *oauthSite {
	t.Helper()
	var handler http.Handler
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler.ServeHTTP(w, r) }))
	t.Cleanup(ts.Close)
	cfg := OAuth2Config{
		Preset: "github", BaseURL: "", ClientID: "client-1", ClientSecret: "secret", RedirectURL: ts.URL + "/auth/oauth2/callback",
		AuthURL: idp.srv.URL + "/authorize", TokenURL: idp.srv.URL + "/token", UserURL: idp.srv.URL + "/user", HTTPClient: idp.srv.Client(),
	}
	if mod != nil {
		mod(&cfg)
	}
	o, err := NewOAuth2(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	roles, err := server.NewRoleMap(rules)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := server.New(server.Config{DB: testDB(t), Components: []server.Component{echo{}}, Providers: []server.Provider{o}, Roles: roles, Assets: builtUI(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	handler = srv
	jar, _ := cookiejar.New(nil)
	c := ts.Client()
	c.Jar = jar
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &oauthSite{site: &site{t: t, ts: ts, c: c, srv: srv}, idp: idp, o: o}
}

func (s *oauthSite) begin() string {
	s.t.Helper()
	resp, err := s.c.Get(s.ts.URL + "/auth/oauth2/login?next=/ui/x")
	if err != nil {
		s.t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		s.t.Fatalf("login = %d", resp.StatusCode)
	}
	pc := s.idp.srv.Client()
	pc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	r2, err := pc.Get(resp.Header.Get("Location"))
	if err != nil {
		s.t.Fatal(err)
	}
	_ = r2.Body.Close()
	return r2.Header.Get("Location")
}

func (s *oauthSite) finish(callback string) int {
	s.t.Helper()
	resp, err := s.c.Get(callback)
	if err != nil {
		s.t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func TestAnOAuth2SignInUsesTheStableIDAsTheSubjectAndMapsOrganisationsAndTeamsToRoles(t *testing.T) {
	idp := newFakeOAuth(t)
	s := newOAuthSite(t, idp, func(c *OAuth2Config) { c.DirectoryField = "login" },
		server.RoleRule{Roles: []server.Role{"admin"}, Provider: "oauth2", Group: "acme/platform"},
		server.RoleRule{Roles: []server.Role{"read"}, Provider: "oauth2", Group: "acme"},
	)
	if code := s.finish(s.begin()); code != http.StatusSeeOther {
		t.Fatalf("callback = %d, want 303", code)
	}
	id := lastIdentity(t, s.site)
	if id.Subject != "github#4242" || id.Name != "Ana Lopez" || id.DirectoryKey != "ana" || id.Provider != "oauth2" {
		t.Errorf("identity = %+v", id)
	}
	if !id.Has("admin") || !id.Has("read") {
		t.Errorf("roles = %v, want admin (team) and read (organisation)", id.Roles)
	}
}

func TestRenamingAGitHubAccountDoesNotChangeWhoItIs(t *testing.T) {
	idp := newFakeOAuth(t)
	s := newOAuthSite(t, idp, nil)
	s.finish(s.begin())
	first := lastIdentity(t, s.site)
	idp.mu.Lock()
	idp.user["login"] = "someone-else-now"
	idp.mu.Unlock()
	s2 := newOAuthSite(t, idp, nil)
	s2.finish(s2.begin())
	second := lastIdentity(t, s2.site)
	if first.Subject != second.Subject {
		t.Errorf("a rename changed the subject from %q to %q", first.Subject, second.Subject)
	}
}

func TestAnOAuth2AuthorizationRequestCarriesPKCEAndState(t *testing.T) {
	idp := newFakeOAuth(t)
	s := newOAuthSite(t, idp, nil)
	s.begin()
	idp.mu.Lock()
	defer idp.mu.Unlock()
	if len(idp.requests) != 1 {
		t.Fatalf("%d authorize requests", len(idp.requests))
	}
	q, _ := url.ParseQuery(strings.TrimPrefix(idp.requests[0], "authorize?"))
	if q.Get("code_challenge_method") != "S256" || len(q.Get("code_challenge")) < 40 || len(q.Get("state")) < 20 || q.Get("response_type") != "code" {
		t.Errorf("authorization request = %v", q)
	}
	if !strings.Contains(q.Get("scope"), "read:org") {
		t.Errorf("the github preset did not ask for read:org: %q", q.Get("scope"))
	}
}

func TestAnOAuth2CallbackThatIsWrongInAnyWayDoesNotSignIn(t *testing.T) {
	for name, mutate := range map[string]func(cb *url.URL){
		"a state that was never issued": func(cb *url.URL) { q := cb.Query(); q.Set("state", "forged"); cb.RawQuery = q.Encode() },
		"no state":                      func(cb *url.URL) { q := cb.Query(); q.Del("state"); cb.RawQuery = q.Encode() },
		"no code":                       func(cb *url.URL) { q := cb.Query(); q.Del("code"); cb.RawQuery = q.Encode() },
		"a code that was never issued":  func(cb *url.URL) { q := cb.Query(); q.Set("code", "guess"); cb.RawQuery = q.Encode() },
		"an error from the provider":    func(cb *url.URL) { q := cb.Query(); q.Set("error", "access_denied"); cb.RawQuery = q.Encode() },
	} {
		idp := newFakeOAuth(t)
		s := newOAuthSite(t, idp, nil)
		cb, _ := url.Parse(s.begin())
		mutate(cb)
		if code := s.finish(cb.String()); code == http.StatusSeeOther {
			t.Errorf("%s signed someone in", name)
		}
		if resp, _ := s.c.Get(s.ts.URL + "/v1/echo/who"); resp != nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				t.Errorf("%s left a session", name)
			}
		}
	}
}

func TestAnOAuth2StateCanBeUsedOnceAndOnlyInTheBrowserThatStartedIt(t *testing.T) {
	idp := newFakeOAuth(t)
	s := newOAuthSite(t, idp, nil)
	cb := s.begin()
	if code := s.finish(cb); code != http.StatusSeeOther {
		t.Fatalf("first use = %d", code)
	}
	if code := s.finish(cb); code == http.StatusSeeOther {
		t.Error("a state was accepted twice")
	}
	// Another browser, with no binding cookie.
	s2 := newOAuthSite(t, idp, nil)
	cb2 := s2.begin()
	other := &site{t: t, ts: s2.ts, c: s2.ts.Client(), srv: s2.srv}
	jar, _ := cookiejar.New(nil)
	other.c.Jar = jar
	other.c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := other.c.Get(cb2)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusSeeOther {
		t.Error("a flow was finished in a browser that did not start it")
	}
}

func TestAUserAPIThatRedirectsNeverReceivesTheTokenOnAnotherHost(t *testing.T) {
	idp := newFakeOAuth(t)
	var mu sync.Mutex
	var leaked []string
	evil := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		leaked = append(leaked, r.Header.Get("Authorization"))
		mu.Unlock()
		_, _ = io.WriteString(w, `{"id":1}`)
	}))
	defer evil.Close()
	idp.mu.Lock()
	idp.redirect = evil.URL + "/steal"
	idp.mu.Unlock()
	s := newOAuthSite(t, idp, nil)
	if code := s.finish(s.begin()); code == http.StatusSeeOther {
		t.Error("a sign-in succeeded through a redirecting user API")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(leaked) != 0 {
		t.Errorf("the token reached another host: %v", leaked)
	}
}

func TestAPersonWhoseGroupsCannotBeReadIsNotSignedInWithFewerOfThem(t *testing.T) {
	idp := newFakeOAuth(t)
	idp.mu.Lock()
	idp.teamCode = http.StatusForbidden
	idp.mu.Unlock()
	s := newOAuthSite(t, idp, nil, server.RoleRule{Roles: []server.Role{"read"}, Provider: "oauth2", Group: "acme"})
	if code := s.finish(s.begin()); code == http.StatusSeeOther {
		t.Fatal("a person was signed in although their teams could not be read")
	}
}

func TestAUserAPIThatGivesNoUsableIDIsRefused(t *testing.T) {
	for name, user := range map[string]map[string]any{
		"no id":           {"login": "ana"},
		"an empty id":     {"id": "", "login": "ana"},
		"a fractional id": {"id": 1.5, "login": "ana"},
		"an object id":    {"id": map[string]any{"x": 1}, "login": "ana"},
		"a too long id":   {"id": strings.Repeat("9", 300), "login": "ana"},
	} {
		idp := newFakeOAuth(t)
		idp.mu.Lock()
		idp.user = user
		idp.mu.Unlock()
		s := newOAuthSite(t, idp, nil)
		if code := s.finish(s.begin()); code == http.StatusSeeOther {
			t.Errorf("%s signed someone in", name)
		}
	}
}

func TestOAuth2EndpointsMustBeHTTPSAndRealURLs(t *testing.T) {
	base := OAuth2Config{ClientID: "c", RedirectURL: "https://nitpick.example/auth/oauth2/callback", AuthURL: "https://p/a", TokenURL: "https://p/t", UserURL: "https://p/u"}
	if _, err := NewOAuth2(base, nil); err != nil {
		t.Fatalf("a good configuration was refused: %v", err)
	}
	for name, mod := range map[string]func(*OAuth2Config){
		"an http authorize url": func(c *OAuth2Config) { c.AuthURL = "http://p/a" },
		"an http token url":     func(c *OAuth2Config) { c.TokenURL = "http://p/t" },
		"an http user url":      func(c *OAuth2Config) { c.UserURL = "http://p/u" },
		"an http groups url":    func(c *OAuth2Config) { c.GroupsURL = "http://p/g" },
		"an http redirect url":  func(c *OAuth2Config) { c.RedirectURL = "http://nitpick.example/cb" },
		"a url with a password": func(c *OAuth2Config) { c.UserURL = "https://u:p@p/u" },
		"no client id":          func(c *OAuth2Config) { c.ClientID = "" },
		"an unknown preset":     func(c *OAuth2Config) { c.Preset = "bitbucket" },
	} {
		c := base
		mod(&c)
		if _, err := NewOAuth2(c, nil); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestThePresetsFillTheirEndpointsAndKeepWhatTheOperatorSet(t *testing.T) {
	o, err := NewOAuth2(OAuth2Config{Preset: "github", ClientID: "c", RedirectURL: "https://n/cb"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if o.cfg.AuthURL != "https://github.com/login/oauth/authorize" || o.cfg.UserURL != "https://api.github.com/user" || o.namespace != "github" {
		t.Errorf("github preset = %+v", o.cfg)
	}
	ghes, _ := NewOAuth2(OAuth2Config{Preset: "github", BaseURL: "https://git.corp.example/", ClientID: "c", RedirectURL: "https://n/cb"}, nil)
	if ghes.cfg.UserURL != "https://git.corp.example/api/v3/user" || ghes.cfg.TokenURL != "https://git.corp.example/login/oauth/access_token" {
		t.Errorf("enterprise server = %+v", ghes.cfg)
	}
	gl, _ := NewOAuth2(OAuth2Config{Preset: "gitlab", ClientID: "c", RedirectURL: "https://n/cb", Scopes: []string{"read_user"}}, nil)
	if gl.cfg.GroupField != "full_path" || len(gl.cfg.Scopes) != 1 {
		t.Errorf("gitlab preset = %+v", gl.cfg)
	}
}

func TestAGenericProviderReadsGroupsFromAListOfNamesOrObjectsAcrossPages(t *testing.T) {
	var calls []string
	var mu sync.Mutex
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.URL.RawQuery)
		mu.Unlock()
		page := r.URL.Query().Get("page")
		var list []any
		switch page {
		case "1":
			for i := 0; i < 100; i++ {
				list = append(list, map[string]any{"full_path": "team/g" + strings.Repeat("x", i%3) + string(rune('a'+i%26))})
			}
		case "2":
			list = []any{map[string]any{"full_path": "team/last"}, "plain-string", map[string]any{"other": 1}}
		}
		_ = json.NewEncoder(w).Encode(list)
	}))
	defer srv.Close()
	o, err := NewOAuth2(OAuth2Config{ClientID: "c", RedirectURL: "https://n/cb", AuthURL: "https://p/a", TokenURL: "https://p/t", UserURL: "https://p/u", GroupsURL: srv.URL + "/groups", GroupField: "full_path"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := o.groups(t.Context(), srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	has := map[string]bool{}
	for _, g := range got {
		has[g] = true
	}
	if !has["team/last"] || !has["plain-string"] || len(calls) != 3 {
		t.Errorf("groups = %d, calls = %v", len(got), calls)
	}
	// Two pages of groups and then the empty one that says the list is over.
	if !strings.Contains(calls[0], "per_page=100") || !strings.Contains(calls[1], "page=2") || !strings.Contains(calls[2], "page=3") {
		t.Errorf("calls = %v", calls)
	}
}

func TestWithNoDirectoryFieldTheProviderNamesNoOneToTheDirectory(t *testing.T) {
	idp := newFakeOAuth(t)
	s := newOAuthSite(t, idp, nil)
	s.finish(s.begin())
	if id := lastIdentity(t, s.site); id.DirectoryKey != "" {
		t.Errorf("a login was offered to the directory without being asked for: %q", id.DirectoryKey)
	}
}

func TestAPersonInMoreGroupsThanTheServerReadsIsRefusedAndNotSignedInWithTheFirstOnes(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		var list []string
		for i := 0; i < 100; i++ {
			list = append(list, fmt.Sprintf("group-%d-%d", page, i))
		}
		_ = json.NewEncoder(w).Encode(list)
	}))
	defer srv.Close()
	o, err := NewOAuth2(OAuth2Config{ClientID: "c", RedirectURL: "https://n/cb", AuthURL: "https://p/a", TokenURL: "https://p/t", UserURL: "https://p/u", GroupsURL: srv.URL + "/groups"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Ten full pages is the most it reads, and the last was full: there may be more.
	if got, err := o.groups(t.Context(), srv.Client()); err == nil {
		t.Fatalf("%d groups were returned for a list that never ended", len(got))
	}
}

func TestAListOfGroupsShorterThanTheLimitIsReadWhole(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") != "1" {
			_, _ = io.WriteString(w, "[]")
			return
		}
		_, _ = io.WriteString(w, `["a","b","a"]`)
	}))
	defer srv.Close()
	o, _ := NewOAuth2(OAuth2Config{ClientID: "c", RedirectURL: "https://n/cb", AuthURL: "https://p/a", TokenURL: "https://p/t", UserURL: "https://p/u", GroupsURL: srv.URL + "/groups"}, nil)
	got, err := o.groups(t.Context(), srv.Client())
	if err != nil || len(got) != 2 {
		t.Fatalf("groups = %v, %v, want a and b once", got, err)
	}
}

func TestAGroupsListThatEndsExactlyAtThePageLimitIsNotMistakenForOneThatWasCutOff(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		var list []string
		if page <= 3 {
			for i := 0; i < 100; i++ {
				list = append(list, fmt.Sprintf("group-%d-%d", page, i))
			}
		}
		_ = json.NewEncoder(w).Encode(list)
	}))
	defer srv.Close()
	o, _ := NewOAuth2(OAuth2Config{ClientID: "c", RedirectURL: "https://n/cb", AuthURL: "https://p/a", TokenURL: "https://p/t", UserURL: "https://p/u", GroupsURL: srv.URL + "/groups"}, nil)
	got, err := o.groups(t.Context(), srv.Client())
	if err != nil || len(got) != 300 {
		t.Fatalf("a list of 300 that ended on an empty page: %d groups, %v", len(got), err)
	}
}

func TestADuplicateFilledListThatNeverEndsIsRefusedEvenThoughItHasFewDistinctNames(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		list := make([]string, 100)
		for i := range list {
			list[i] = "same"
		}
		_ = json.NewEncoder(w).Encode(list)
	}))
	defer srv.Close()
	o, _ := NewOAuth2(OAuth2Config{ClientID: "c", RedirectURL: "https://n/cb", AuthURL: "https://p/a", TokenURL: "https://p/t", UserURL: "https://p/u", GroupsURL: srv.URL + "/groups"}, nil)
	if got, err := o.groups(t.Context(), srv.Client()); err == nil {
		t.Fatalf("a list that never ended was accepted with %d groups", len(got))
	}
}

func TestAProviderThatCapsItsPagesBelowWhatWasAskedForDoesNotLoseGroups(t *testing.T) {
	for _, cap := range []int{30, 50, 99} {
		var calls int
		var mu sync.Mutex
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			calls++
			mu.Unlock()
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			var list []string
			for i := (page - 1) * cap; i < page*cap && i < 95; i++ {
				list = append(list, fmt.Sprintf("group-%03d", i))
			}
			_ = json.NewEncoder(w).Encode(list)
		}))
		o, _ := NewOAuth2(OAuth2Config{ClientID: "c", RedirectURL: "https://n/cb", AuthURL: "https://p/a", TokenURL: "https://p/t", UserURL: "https://p/u", GroupsURL: srv.URL + "/groups"}, nil)
		got, err := o.groups(t.Context(), srv.Client())
		srv.Close()
		if err != nil || len(got) != 95 {
			t.Errorf("a page cap of %d: %d of 95 groups, %v", cap, len(got), err)
		}
	}
}

func TestAProviderThatIgnoresThePageNumberIsRefusedAndNotTrustedWithTheFirstPage(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `["a","b","c"]`)
	}))
	defer srv.Close()
	o, _ := NewOAuth2(OAuth2Config{ClientID: "c", RedirectURL: "https://n/cb", AuthURL: "https://p/a", TokenURL: "https://p/t", UserURL: "https://p/u", GroupsURL: srv.URL + "/groups"}, nil)
	if got, err := o.groups(t.Context(), srv.Client()); err == nil {
		t.Fatalf("a list with no end was accepted as %v", got)
	}
}

func TestASlowProviderCannotHoldACallbackOpenPastItsDeadline(t *testing.T) {
	idp := newFakeOAuth(t)
	// reached says the slow handler ran, so the callback was held there and not refused
	// before it by a certificate or a connection error.
	var reached atomic.Bool
	slow := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Store(true)
		select {
		case <-time.After(5 * time.Second):
		case <-r.Context().Done():
		}
		_, _ = io.WriteString(w, `{"id":1}`)
	}))
	defer slow.Close()
	s := newOAuthSite(t, idp, func(c *OAuth2Config) {
		c.UserURL = slow.URL + "/user"
		c.HTTPClient = idp.srv.Client()
	})
	s.o.callbackTimeout = 300 * time.Millisecond
	cb := s.begin()
	start := time.Now()
	code := s.finish(cb)
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("the callback took %v against a provider that never answers, want it cut off near 300ms", took)
	}
	if code == http.StatusSeeOther {
		t.Error("a sign-in succeeded against a provider that did not answer in time")
	}
	if !reached.Load() {
		t.Error("the slow provider was never reached, so the callback was refused for another reason and the deadline was not tested")
	}
}

// A person whose provider does not return the field the directory knows them by is
// signed in with no key, and SCIM then cannot match them. The sign-in goes on as it
// always has, and the log says which field was missing, so an operator can see why a
// person is not matched. The log names the field and carries nothing the person sent.
func TestADirectoryFieldTheProviderDoesNotReturnIsLoggedByNameAndTheSignInGoesOn(t *testing.T) {
	signIn := func(field string) (string, server.Identity, int) {
		idp := newFakeOAuth(t)
		s := newOAuthSite(t, idp, func(c *OAuth2Config) { c.DirectoryField = field })
		var buf strings.Builder
		s.o.log = slog.New(slog.NewTextHandler(&buf, nil))
		code := s.finish(s.begin())
		return buf.String(), lastIdentity(t, s.site), code
	}

	out, id, code := signIn("employee_number") // the fake user has no such field
	if code != http.StatusSeeOther || id.DirectoryKey != "" {
		t.Fatalf("callback = %d, directory key %q; want the sign-in to go on with no key", code, id.DirectoryKey)
	}
	if !strings.Contains(out, "level=WARN") || !strings.Contains(out, "employee_number") {
		t.Errorf("the missing field was not logged by name:\n%s", out)
	}
	if strings.Contains(out, "Ana Lopez") {
		t.Errorf("the log carries what the person's profile held:\n%s", out)
	}

	// Rule 10: with the field present nothing is logged, so a quiet log means a match.
	out, id, _ = signIn("login")
	if id.DirectoryKey != "ana" || strings.Contains(out, "directory") {
		t.Errorf("a field that was returned: key %q, log:\n%s", id.DirectoryKey, out)
	}
	// With no field configured the directory is asked by the subject on purpose, so a
	// sign-in logs nothing about it.
	out, id, _ = signIn("")
	if id.DirectoryKey != "" || strings.Contains(out, "directory") {
		t.Errorf("no field configured: key %q, log:\n%s", id.DirectoryKey, out)
	}
}

// A group whose name is too long to keep is a group the person has. Reading the rest and
// leaving it out would sign them in with fewer groups than they hold, and a rule that
// denies by that group would not apply. The sign-in is refused instead, as it is when a
// list is cut off.
func TestAGroupNameTooLongToKeepRefusesTheSignInAndIsNotLeftOut(t *testing.T) {
	long := strings.Repeat("g", maxGroupLen+1)
	exact := strings.Repeat("e", maxGroupLen)

	generic := func(names ...string) ([]string, error) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("page") != "1" {
				_, _ = io.WriteString(w, "[]")
				return
			}
			_ = json.NewEncoder(w).Encode(names)
		}))
		defer srv.Close()
		o, _ := NewOAuth2(OAuth2Config{ClientID: "c", RedirectURL: "https://n/cb", AuthURL: "https://p/a", TokenURL: "https://p/t", UserURL: "https://p/u", GroupsURL: srv.URL + "/groups"}, nil)
		return o.groups(t.Context(), srv.Client())
	}
	if got, err := generic("ops", long, "eng"); err == nil {
		t.Errorf("a list with a name of %d characters was read as %v", len(long), got)
	}
	// Rule 10: a name exactly at the limit is kept, so the refusal is for the longer one.
	if got, err := generic("ops", exact); err != nil || len(got) != 2 {
		t.Errorf("a name of exactly %d characters: %d groups, %v", len(exact), len(got), err)
	}

	// org names an organisation, and slug a team in it. Either may be empty.
	github := func(org, slug string) ([]string, error) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Query().Get("page") != "1":
				_, _ = io.WriteString(w, "[]")
			case strings.HasSuffix(r.URL.Path, "/orgs") && slug == "":
				_ = json.NewEncoder(w).Encode([]map[string]string{{"login": org}})
			case strings.HasSuffix(r.URL.Path, "/teams") && slug != "":
				_ = json.NewEncoder(w).Encode([]map[string]any{{"slug": slug, "organization": map[string]string{"login": org}}})
			default:
				_, _ = io.WriteString(w, "[]")
			}
		}))
		defer srv.Close()
		o, _ := NewOAuth2(OAuth2Config{Preset: "github", ClientID: "c", RedirectURL: "https://n/cb", UserURL: srv.URL + "/user"}, nil)
		return o.groups(t.Context(), srv.Client())
	}
	if got, err := github(long, ""); err == nil {
		t.Errorf("a GitHub organisation of %d characters was read as %v", len(long), got)
	}
	// A team is named org/slug, so a short organisation and a long slug make a long name.
	if got, err := github("acme", long); err == nil {
		t.Errorf("a GitHub team whose name is %d characters was read as %v", len("acme/")+len(long), got)
	}
	if got, err := github("acme", strings.Repeat("t", maxGroupLen-len("acme/"))); err != nil || len(got) != 1 {
		t.Errorf("a team name of exactly %d characters: %d groups, %v", maxGroupLen, len(got), err)
	}
	if got, err := github(exact, ""); err != nil || len(got) != 1 {
		t.Errorf("an organisation of exactly %d characters: %d groups, %v", len(exact), len(got), err)
	}
}

// A groups list of objects needs the field that holds each name. With it unset or wrong
// no object gives a name, and reading every person as having no groups would let a rule
// that denies by group go unapplied. The sign-in is refused.
func TestAGroupsListOfObjectsWithNoNameToReadRefusesTheSignInAndIsNotReadAsEmpty(t *testing.T) {
	listed := func(field, body string) ([]string, error) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("page") != "1" {
				_, _ = io.WriteString(w, "[]")
				return
			}
			_, _ = io.WriteString(w, body)
		}))
		defer srv.Close()
		o, err := NewOAuth2(OAuth2Config{ClientID: "c", RedirectURL: "https://n/cb", AuthURL: "https://p/a", TokenURL: "https://p/t", UserURL: "https://p/u", GroupsURL: srv.URL + "/groups", GroupField: field}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return o.groups(t.Context(), srv.Client())
	}
	objects := `[{"path":"acme/platform","id":1},{"path":"acme","id":2}]`

	if got, err := listed("", objects); err == nil {
		t.Errorf("a list of objects with no group_field was read as %v", got)
	}
	if got, err := listed("name", objects); err == nil {
		t.Errorf("a list of objects that lack the field was read as %v", got)
	}
	// One element that names no group among others that do is skipped, as it always was.
	if got, err := listed("path", `[{"path":"acme/platform"},{"id":3}]`); err != nil || len(got) != 1 {
		t.Errorf("an object with no name beside one with: %v, %v; want the one group", got, err)
	}
	// Rule 10: with the field named, the same objects are read, so the refusals above are
	// for the missing name and not for objects as such.
	if got, err := listed("path", objects); err != nil || len(got) != 2 || got[0] != "acme/platform" {
		t.Errorf("objects with the field named: %v, %v; want both groups", got, err)
	}
	// Plain strings need no field.
	if got, err := listed("", `["ops","eng"]`); err != nil || len(got) != 2 {
		t.Errorf("a list of strings: %v, %v; want both groups", got, err)
	}
}
