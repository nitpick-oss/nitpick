package idp

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/golang-jwt/jwt/v4"

	"github.com/nitpick-oss/nitpick/internal/database"
	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
	"github.com/nitpick-oss/nitpick/internal/server"
	"github.com/nitpick-oss/nitpick/internal/server/access"
	"github.com/nitpick-oss/nitpick/internal/server/state"
	"github.com/nitpick-oss/nitpick/internal/server/users"
)

const (
	issuerURL    = "https://np.example.com"
	clientID     = "investigation"
	clientSecret = "s3cret-s3cret-s3cret-s3cret-s3cret-s3cret"
	callback     = "https://np.example.com/investigation/api/v1/auth/sso/default/callback"
	needRole     = server.Role("read")
)

func models() []any { return append(access.Models(), server.Models()...) }

// fakeProvider signs in whoever it is told, as the password provider: the component
// gives an address only to a password sign-in.
type fakeProvider struct{ id string }

func (p fakeProvider) ID() string               { return p.id }
func (p fakeProvider) Label() string            { return "Fake" }
func (p fakeProvider) Form() server.LoginForm   { return server.FormCredentials }
func (p fakeProvider) CrossSitePosts() []string { return nil }
func (p fakeProvider) Mount(mux *http.ServeMux, host server.Host) {
	mux.HandleFunc("POST /auth/"+p.id+"/login", func(w http.ResponseWriter, r *http.Request) {
		secret, ok := host.CSRF().PreSessionSecret(r)
		if !ok || host.CSRF().Token(secret) != r.PostFormValue(server.CSRFFormField) {
			http.Error(w, "csrf", http.StatusForbidden)
			return
		}
		host.SignIn(w, r, server.Identity{Provider: p.id, Subject: r.PostFormValue("username"), Groups: strings.Fields(r.PostFormValue("groups"))}, r.PostFormValue("next"))
	})
}

type site struct {
	t    *testing.T
	ts   *httptest.Server
	st   *state.Store
	key  *ecdsa.PrivateKey
	comp *Component
}

type siteOptions struct {
	clock   func() time.Time
	domain  string
	clients []Client
	keys    []*ecdsa.PrivateKey
	rules   []server.RoleRule
	audit   server.Auditor
	// accounts are local accounts, for the directory. resolve wires their addresses in.
	accounts *users.Store
	resolve  func(ctx context.Context, id server.Identity) (string, bool, error)
}

func newKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func mustSigner(t *testing.T, k *ecdsa.PrivateKey) signer {
	t.Helper()
	s, err := newSigner(k)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func hash(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

func defaultClient() Client {
	return Client{ID: clientID, SecretHash: hash(clientSecret), RedirectURIs: []string{callback}, Role: needRole}
}

func newSite(t *testing.T, db *database.DB, o siteOptions) *site {
	t.Helper()
	store := access.NewStore(db)
	st := state.New(db)
	if o.clock != nil {
		st = st.WithClock(o.clock)
	}
	if o.clients == nil {
		o.clients = []Client{defaultClient()}
	}
	if o.keys == nil {
		o.keys = []*ecdsa.PrivateKey{newKey(t)}
	}
	if o.rules == nil {
		o.rules = []server.RoleRule{{Roles: []server.Role{needRole}, Provider: "password", Group: "staff"}}
	}
	var audit server.Auditor = store
	if o.audit != nil {
		audit = o.audit
	}
	comp, err := NewComponent(st, audit, Options{Issuer: issuerURL, Keys: o.keys, Clients: o.clients, EmailDomain: o.domain, EmailResolver: o.resolve}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	roles, err := server.NewRoleMap(o.rules)
	if err != nil {
		t.Fatal(err)
	}
	var directory server.Directory
	if o.accounts != nil {
		directory = users.NewDirectory(o.accounts, isBreakglass)
	}
	srv, err := server.New(server.Config{
		Directory: directory,
		DB:        db, Components: []server.Component{comp}, Providers: []server.Provider{fakeProvider{id: "password"}}, Roles: roles,
		Rules: store, Audit: store,
		Assets: fstest.MapFS{"manifest.json": {Data: []byte(`{"app.css":"app.0123456789ab.css","app.js":"app.0123456789ab.js","theme.js":"theme.0123456789ab.js"}`)}, "app.0123456789ab.css": {Data: []byte("")}, "app.0123456789ab.js": {Data: []byte("")}, "theme.0123456789ab.js": {Data: []byte("")}},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewTLSServer(srv)
	t.Cleanup(ts.Close)
	return &site{t: t, ts: ts, st: st, key: o.keys[0], comp: comp}
}

func eachSite(t *testing.T, o siteOptions, fn func(t *databasetest.Sub, s *site)) {
	t.Helper()
	databasetest.Each(t, models(), func(t *databasetest.Sub) { fn(t, newSite(t.T, t.DB, o)) })
}

// browser is a person at a browser of their own, not yet signed in.
func (s *site) browser() *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{Transport: s.ts.Client().Transport, Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func between(t *testing.T, s, a, b string) string {
	t.Helper()
	i := strings.Index(s, a)
	if i < 0 {
		t.Fatalf("%q not found in %q", a, s)
	}
	i += len(a)
	j := strings.Index(s[i:], b)
	if j < 0 {
		t.Fatalf("%q not found after %q", b, a)
	}
	return s[i : i+j]
}

// signIn logs the browser in through the login form and returns where it was sent.
func (s *site) signIn(c *http.Client, user, next string, groups ...string) (status int, location *url.URL) {
	s.t.Helper()
	resp, err := c.Get(s.ts.URL + "/auth/login")
	if err != nil {
		s.t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	token := between(s.t, string(b), `name="csrf_token" value="`, `"`)
	resp, err = c.PostForm(s.ts.URL+"/auth/password/login", url.Values{"username": {user}, "groups": {strings.Join(groups, " ")}, "csrf_token": {token}, "next": {next}})
	if err != nil {
		s.t.Fatal(err)
	}
	_ = resp.Body.Close()
	location, _ = resp.Location()
	return resp.StatusCode, location
}

type pkce struct{ verifier, challenge string }

func newPKCE() pkce {
	var b [32]byte
	_, _ = rand.Read(b[:])
	v := base64.RawURLEncoding.EncodeToString(b[:])
	sum := sha256.Sum256([]byte(v))
	return pkce{verifier: v, challenge: base64.RawURLEncoding.EncodeToString(sum[:])}
}

func authorizeQuery(p pkce, extra url.Values) url.Values {
	q := url.Values{
		"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {callback}, "scope": {"openid email profile"},
		"state": {"st-123"}, "nonce": {"nonce-456"}, "code_challenge": {p.challenge}, "code_challenge_method": {"S256"},
	}
	for k, v := range extra {
		q[k] = v
	}
	return q
}

// authorize asks for a code as a signed-in browser and returns the redirect's query.
func (s *site) authorize(c *http.Client, q url.Values) (answer, url.Values) {
	s.t.Helper()
	resp, err := c.Get(s.ts.URL + AuthorizePath + "?" + q.Encode())
	if err != nil {
		s.t.Fatal(err)
	}
	_ = resp.Body.Close()
	a := answer{Status: resp.StatusCode}
	loc, err := resp.Location()
	if err != nil {
		return a, nil
	}
	a.Location = loc
	return a, loc.Query()
}

// answer is what the authorize route said: its status and where it sent the browser.
type answer struct {
	Status   int
	Location *url.URL
}

func (s *site) redeem(form url.Values, basic bool) (int, map[string]any) {
	s.t.Helper()
	req, _ := http.NewRequest("POST", s.ts.URL+TokenPath, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if basic {
		req.SetBasicAuth(url.QueryEscape(clientID), url.QueryEscape(clientSecret))
	} else {
		form.Set("client_id", clientID)
		form.Set("client_secret", clientSecret)
		req, _ = http.NewRequest("POST", s.ts.URL+TokenPath, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := s.ts.Client().Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func exchange(code string, p pkce) url.Values {
	return url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {callback}, "code_verifier": {p.verifier}}
}

// signedInCode runs the whole browser half and returns a code.
func (s *site) signedInCode(user string, p pkce, groups ...string) string {
	s.t.Helper()
	c := s.browser()
	if status, _ := s.signIn(c, user, "/ui/", groups...); status != http.StatusSeeOther {
		s.t.Fatalf("sign-in answered %d", status)
	}
	resp, q := s.authorize(c, authorizeQuery(p, nil))
	if resp.Status != http.StatusSeeOther || q.Get("code") == "" {
		s.t.Fatalf("authorize answered %d with %v", resp.Status, q)
	}
	return q.Get("code")
}

func (s *site) verify(idToken string) jwt.MapClaims {
	s.t.Helper()
	claims := jwt.MapClaims{}
	_, err := jwt.ParseWithClaims(idToken, claims, func(tk *jwt.Token) (any, error) {
		if tk.Method.Alg() != "ES256" {
			s.t.Fatalf("alg %s", tk.Method.Alg())
		}
		return &s.key.PublicKey, nil
	}, jwt.WithValidMethods([]string{"ES256"}))
	if err != nil {
		s.t.Fatalf("the id token does not verify against the published key: %v", err)
	}
	return claims
}

func TestAPersonSignsInToTheClientAndItsIDTokenVerifies(t *testing.T) {
	eachSite(t, siteOptions{domain: "example.com"}, func(t *databasetest.Sub, s *site) {
		p := newPKCE()
		code := s.signedInCode("alice", p, "staff")
		status, tok := s.redeem(exchange(code, p), true)
		if status != 200 {
			t.Fatalf("token answered %d: %v", status, tok)
		}
		c := s.verify(tok["id_token"].(string))
		for k, want := range map[string]any{
			"iss": issuerURL, "aud": clientID, "sub": "password:alice", "email": "alice@example.com",
			"email_verified": true, "nonce": "nonce-456",
		} {
			if c[k] != want {
				t.Errorf("claim %s = %v, want %v", k, c[k], want)
			}
		}
		if roles, _ := c["roles"].([]any); len(roles) != 1 || roles[0] != "read" {
			t.Errorf("roles = %v", c["roles"])
		}
		if exp, iat := c["exp"].(float64), c["iat"].(float64); exp-iat != TokenTTL.Seconds() {
			t.Errorf("the token lives %v seconds", exp-iat)
		}
		if tok["token_type"] != "Bearer" || tok["access_token"] == "" {
			t.Errorf("token response %v", tok)
		}
	})
}

func TestTheAccessTokenAnswersUserinfoAndNoOtherTokenDoes(t *testing.T) {
	eachSite(t, siteOptions{domain: "example.com"}, func(t *databasetest.Sub, s *site) {
		p := newPKCE()
		_, tok := s.redeem(exchange(s.signedInCode("alice", p, "staff"), p), false)
		get := func(bearer string) (int, map[string]any) {
			req, _ := http.NewRequest("GET", s.ts.URL+UserinfoPath, nil)
			if bearer != "" {
				req.Header.Set("Authorization", "Bearer "+bearer)
			}
			resp, err := s.ts.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			var out map[string]any
			_ = json.NewDecoder(resp.Body).Decode(&out)
			return resp.StatusCode, out
		}
		if code, out := get(tok["access_token"].(string)); code != 200 || out["email"] != "alice@example.com" || out["sub"] != "password:alice" {
			t.Errorf("userinfo answered %d %v", code, out)
		}
		for name, bearer := range map[string]string{"none": "", "forged": "AAAA", "the id token": tok["id_token"].(string)} {
			if code, _ := get(bearer); code != 401 {
				t.Errorf("%s: userinfo answered %d", name, code)
			}
		}
	})
}

func TestACodeIsRedeemedOnceAndASecondTryFindsNothing(t *testing.T) {
	eachSite(t, siteOptions{domain: "example.com"}, func(t *databasetest.Sub, s *site) {
		p := newPKCE()
		code := s.signedInCode("alice", p, "staff")
		if status, _ := s.redeem(exchange(code, p), true); status != 200 {
			t.Fatalf("first redeem answered %d", status)
		}
		if status, out := s.redeem(exchange(code, p), true); status != 400 || out["error"] != "invalid_grant" {
			t.Errorf("second redeem answered %d %v", status, out)
		}
	})
}

func TestConcurrentRedeemsOfOneCodeSucceedExactlyOnce(t *testing.T) {
	eachSite(t, siteOptions{domain: "example.com"}, func(t *databasetest.Sub, s *site) {
		p := newPKCE()
		code := s.signedInCode("alice", p, "staff")
		var won atomic.Int32
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if status, _ := s.redeem(exchange(code, p), true); status == 200 {
					won.Add(1)
				}
			}()
		}
		wg.Wait()
		if won.Load() != 1 {
			t.Errorf("%d redeems succeeded, want 1", won.Load())
		}
	})
}

func TestAWrongVerifierBurnsTheCode(t *testing.T) {
	eachSite(t, siteOptions{domain: "example.com"}, func(t *databasetest.Sub, s *site) {
		p := newPKCE()
		code := s.signedInCode("alice", p, "staff")
		other := newPKCE()
		if status, out := s.redeem(exchange(code, other), true); status != 400 || out["error"] != "invalid_grant" {
			t.Errorf("a wrong verifier answered %d %v", status, out)
		}
		if status, _ := s.redeem(exchange(code, p), true); status != 400 {
			t.Errorf("the right verifier worked after a wrong one: %d", status)
		}
	})
}

func TestACodeIsBoundToItsRedirectAndItsClient(t *testing.T) {
	other := Client{ID: "other", SecretHash: hash("o"), RedirectURIs: []string{"https://other.example.com/cb"}, Role: needRole}
	eachSite(t, siteOptions{domain: "example.com", clients: []Client{defaultClient(), other}}, func(t *databasetest.Sub, s *site) {
		p := newPKCE()
		f := exchange(s.signedInCode("alice", p, "staff"), p)
		f.Set("redirect_uri", "https://other.example.com/cb")
		if status, out := s.redeem(f, true); status != 400 || out["error"] != "invalid_grant" {
			t.Errorf("a different redirect answered %d %v", status, out)
		}
		// Another registered client holding its own secret must not redeem this one's code.
		p2 := newPKCE()
		code := s.signedInCode("alice", p2, "staff")
		req, _ := http.NewRequest("POST", s.ts.URL+TokenPath, strings.NewReader(exchange(code, p2).Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.SetBasicAuth("other", "o")
		resp, err := s.ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != 400 {
			t.Errorf("another client redeemed the code: %d", resp.StatusCode)
		}
	})
}

func TestTheCodeExpiresAfterAMinute(t *testing.T) {
	var mu sync.Mutex
	now := time.Now().UTC()
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	eachSite(t, siteOptions{domain: "example.com", clock: clock}, func(t *databasetest.Sub, s *site) {
		p := newPKCE()
		code := s.signedInCode("alice", p, "staff")
		mu.Lock()
		now = now.Add(CodeTTL + time.Second)
		mu.Unlock()
		if status, out := s.redeem(exchange(code, p), true); status != 400 || out["error"] != "invalid_grant" {
			t.Errorf("an expired code answered %d %v", status, out)
		}
	})
}

func TestAWrongSecretIsRefusedAndWritesNothing(t *testing.T) {
	eachSite(t, siteOptions{domain: "example.com"}, func(t *databasetest.Sub, s *site) {
		p := newPKCE()
		code := s.signedInCode("alice", p, "staff")
		before, _ := s.st.Count(context.Background(), "")
		for _, c := range []struct{ id, secret string }{{clientID, "wrong"}, {"nobody", clientSecret}, {clientID, ""}} {
			req, _ := http.NewRequest("POST", s.ts.URL+TokenPath, strings.NewReader(exchange(code, p).Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.SetBasicAuth(url.QueryEscape(c.id), url.QueryEscape(c.secret))
			resp, err := s.ts.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != 401 || resp.Header.Get("WWW-Authenticate") == "" {
				t.Errorf("%v answered %d", c, resp.StatusCode)
			}
		}
		if after, _ := s.st.Count(context.Background(), ""); after != before {
			t.Errorf("failed authentication changed the shared state: %d to %d", before, after)
		}
		// The code survives a refused client: it is the client that was wrong.
		if status, _ := s.redeem(exchange(code, p), true); status != 200 {
			t.Errorf("the right client could not redeem after the wrong ones: %d", status)
		}
	})
}

func TestAPersonWithoutTheRoleGetsAccessDeniedAndNoCode(t *testing.T) {
	eachSite(t, siteOptions{domain: "example.com"}, func(t *databasetest.Sub, s *site) {
		c := s.browser()
		s.signIn(c, "mallory", "/ui/") // signed in, but in no group that gives the role
		resp, q := s.authorize(c, authorizeQuery(newPKCE(), nil))
		if resp.Status != http.StatusSeeOther || q.Get("error") != "access_denied" || q.Get("code") != "" {
			t.Errorf("answered %d %v", resp.Status, q)
		}
		if q.Get("state") != "st-123" || q.Get("iss") != issuerURL {
			t.Errorf("the refusal lost state or issuer: %v", q)
		}
	})
}

func TestAPersonWithNoAddressIsRefused(t *testing.T) {
	// No email_domain, and a user name that is not an address.
	eachSite(t, siteOptions{}, func(t *databasetest.Sub, s *site) {
		c := s.browser()
		s.signIn(c, "alice", "/ui/", "staff")
		_, q := s.authorize(c, authorizeQuery(newPKCE(), nil))
		if q.Get("error") != "access_denied" || q.Get("code") != "" {
			t.Errorf("answered %v", q)
		}
	})
	// A user name that already is an address needs no domain.
	eachSite(t, siteOptions{}, func(t *databasetest.Sub, s *site) {
		p := newPKCE()
		_, tok := s.redeem(exchange(s.signedInCode("Bob@Example.com", p, "staff"), p), true)
		if got := s.verify(tok["id_token"].(string))["email"]; got != "bob@example.com" {
			t.Errorf("email = %v", got)
		}
	})
}

func TestOnlyAPasswordSignInGivesAnAddress(t *testing.T) {
	c := &Component{domain: "example.com"}
	for _, tc := range []struct {
		id server.Identity
		ok bool
	}{
		{server.Identity{Provider: "password", Subject: "alice"}, true},
		{server.Identity{Provider: "oidc", Subject: "alice"}, false},
		{server.Identity{Provider: "saml", Subject: "alice@example.com"}, false},
		{server.Identity{Provider: "password", Subject: "a b"}, false},
		{server.Identity{Provider: "password", Subject: "a@b@c.com"}, false},
		{server.Identity{Provider: "password", Subject: "x@localhost"}, false},
	} {
		if _, ok, err := c.email(context.Background(), tc.id); err != nil || ok != tc.ok {
			t.Errorf("%+v: ok = %v, %v, want %v", tc.id, ok, err, tc.ok)
		}
	}
}

func TestAnUnsignedRequestIsSentToSignInAndBackToTheSameRequest(t *testing.T) {
	eachSite(t, siteOptions{domain: "example.com"}, func(t *databasetest.Sub, s *site) {
		c := s.browser()
		p := newPKCE()
		q := authorizeQuery(p, nil)
		resp, _ := s.authorize(c, q)
		if resp.Status != http.StatusSeeOther || resp.Location == nil || resp.Location.Path != "/auth/login" {
			t.Fatalf("answered %d to %v", resp.Status, resp.Location)
		}
		next := resp.Location.Query().Get("next")
		// The login page accepts the return address, so the person lands back here.
		_, back := s.signIn(c, "alice", next, "staff")
		if back == nil || back.Path != AuthorizePath || back.Query().Get("code_challenge") != p.challenge {
			t.Fatalf("sign-in returned to %v, not to the same request", back)
		}
		resp, got := s.authorize(c, back.Query())
		if resp.Status != http.StatusSeeOther || got.Get("code") == "" {
			t.Errorf("the second authorize answered %d %v", resp.Status, got)
		}
	})
}

func TestPromptNoneWithoutASessionAnswersLoginRequired(t *testing.T) {
	eachSite(t, siteOptions{}, func(t *databasetest.Sub, s *site) {
		_, q := s.authorize(s.browser(), authorizeQuery(newPKCE(), url.Values{"prompt": {"none"}}))
		if q.Get("error") != "login_required" {
			t.Errorf("answered %v", q)
		}
	})
}

func TestARequestThatNamesAnUnregisteredRedirectIsNeverRedirected(t *testing.T) {
	eachSite(t, siteOptions{domain: "example.com"}, func(t *databasetest.Sub, s *site) {
		c := s.browser()
		s.signIn(c, "alice", "/ui/", "staff")
		for name, extra := range map[string]url.Values{
			"another host":     {"redirect_uri": {"https://evil.example.net/cb"}},
			"a longer path":    {"redirect_uri": {callback + "/x"}},
			"a prefix":         {"redirect_uri": {strings.TrimSuffix(callback, "/callback")}},
			"a query appended": {"redirect_uri": {callback + "?a=b"}},
			"no redirect":      {"redirect_uri": {""}},
			"unknown client":   {"client_id": {"nobody"}},
			"a repeated uri":   {"redirect_uri": {callback, "https://evil.example.net/cb"}},
		} {
			resp, _ := s.authorize(c, authorizeQuery(newPKCE(), extra))
			if resp.Status != http.StatusBadRequest || resp.Location != nil {
				t.Errorf("%s: answered %d with Location %v", name, resp.Status, resp.Location)
			}
		}
	})
}

func TestAuthorizeRefusesWhatItDoesNotImplement(t *testing.T) {
	eachSite(t, siteOptions{domain: "example.com"}, func(t *databasetest.Sub, s *site) {
		c := s.browser()
		s.signIn(c, "alice", "/ui/", "staff")
		for name, tc := range map[string]struct {
			extra url.Values
			want  string
		}{
			"implicit flow":     {url.Values{"response_type": {"id_token"}}, "unsupported_response_type"},
			"hybrid flow":       {url.Values{"response_type": {"code id_token"}}, "unsupported_response_type"},
			"no openid scope":   {url.Values{"scope": {"email"}}, "invalid_scope"},
			"no PKCE":           {url.Values{"code_challenge": {""}}, "invalid_request"},
			"plain PKCE":        {url.Values{"code_challenge_method": {"plain"}}, "invalid_request"},
			"short challenge":   {url.Values{"code_challenge": {"abc"}}, "invalid_request"},
			"request object":    {url.Values{"request": {"eyJ"}}, "request_not_supported"},
			"repeated state":    {url.Values{"state": {"a", "b"}}, "invalid_request"},
			"an enormous nonce": {url.Values{"nonce": {strings.Repeat("n", 600)}}, "invalid_request"},
		} {
			_, q := s.authorize(c, authorizeQuery(newPKCE(), tc.extra))
			if q.Get("error") != tc.want || q.Get("code") != "" {
				t.Errorf("%s: answered %v, want %s", name, q, tc.want)
			}
		}
	})
}

func TestTheTokenRouteRefusesOtherGrantsAndPublicClients(t *testing.T) {
	eachSite(t, siteOptions{}, func(t *databasetest.Sub, s *site) {
		if status, out := s.redeem(url.Values{"grant_type": {"password"}, "username": {"a"}, "password": {"b"}}, true); status != 400 || out["error"] != "unsupported_grant_type" {
			t.Errorf("password grant answered %d %v", status, out)
		}
		if status, out := s.redeem(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"x"}}, true); status != 400 || out["error"] != "unsupported_grant_type" {
			t.Errorf("refresh grant answered %d %v", status, out)
		}
		resp, err := s.ts.Client().PostForm(s.ts.URL+TokenPath, url.Values{"grant_type": {"authorization_code"}, "client_id": {clientID}, "code": {"x"}})
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != 400 {
			t.Errorf("a client with no secret answered %d", resp.StatusCode)
		}
	})
}

func TestDiscoveryAndKeysDescribeWhatTheServerDoes(t *testing.T) {
	k1, k2 := newKey(t), newKey(t)
	eachSite(t, siteOptions{domain: "example.com", keys: []*ecdsa.PrivateKey{k1, k2}}, func(t *databasetest.Sub, s *site) {
		get := func(path string) map[string]any {
			resp, err := s.ts.Client().Get(s.ts.URL + path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != 200 {
				t.Fatalf("%s answered %d", path, resp.StatusCode)
			}
			var out map[string]any
			_ = json.NewDecoder(resp.Body).Decode(&out)
			return out
		}
		d := get(DiscoveryPath)
		if d["issuer"] != issuerURL || d["authorization_endpoint"] != issuerURL+AuthorizePath || d["jwks_uri"] != issuerURL+JWKSPath {
			t.Errorf("discovery: %v", d)
		}
		if d["authorization_response_iss_parameter_supported"] != true {
			t.Error("the iss response parameter is returned and must be advertised")
		}
		if m, _ := d["code_challenge_methods_supported"].([]any); len(m) != 1 || m[0] != "S256" {
			t.Errorf("challenge methods %v", m)
		}
		keys, _ := get(JWKSPath)["keys"].([]any)
		if len(keys) != 2 {
			t.Fatalf("%d keys published, want both", len(keys))
		}
		// The token is signed by the first key and names it by the published thumbprint.
		p := newPKCE()
		_, tok := s.redeem(exchange(s.signedInCode("alice", p, "staff"), p), true)
		parsed, _, err := jwt.NewParser().ParseUnverified(tok["id_token"].(string), jwt.MapClaims{})
		if err != nil {
			t.Fatal(err)
		}
		if kid := parsed.Header["kid"]; kid != mustSigner(t.T, k1).kid || kid != keys[0].(map[string]any)["kid"] {
			t.Errorf("the token names key %v, not the first published key", kid)
		}
	})
}

func TestKeysAreNamedByThumbprintAndTheSameKeyKeepsItsName(t *testing.T) {
	k1, k2 := newKey(t), newKey(t)
	a, b := mustSigner(t, k1), mustSigner(t, k2)
	if a.kid == b.kid || a.kid == "" {
		t.Fatalf("kids %q and %q must be set and differ", a.kid, b.kid)
	}
	if again := mustSigner(t, k1); again.kid != a.kid {
		t.Error("the same key got a different name")
	}
	// A SHA-256 is 43 base64url characters.
	if len(a.kid) != 43 {
		t.Errorf("kid %q is not a base64url SHA-256", a.kid)
	}
}

func TestLoadKeysAcceptsP256AndRefusesTheRest(t *testing.T) {
	dir := t.TempDir()
	write := func(name, typ string, der []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der}), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	good := newKey(t)
	sec1, _ := x509.MarshalECPrivateKey(good)
	pkcs8, _ := x509.MarshalPKCS8PrivateKey(good)
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	der384, _ := x509.MarshalECPrivateKey(p384)

	if ks, err := LoadKeys([]string{write("a.pem", "EC PRIVATE KEY", sec1), write("b.pem", "PRIVATE KEY", pkcs8)}); err != nil || len(ks) != 2 {
		t.Fatalf("good keys: %v %v", ks, err)
	}
	for name, files := range map[string][]string{
		"none":      nil,
		"missing":   {filepath.Join(dir, "absent.pem")},
		"p384":      {write("c.pem", "EC PRIVATE KEY", der384)},
		"not a key": {write("d.pem", "CERTIFICATE", sec1)},
		"garbage":   {write("e.pem", "EC PRIVATE KEY", []byte("junk"))},
	} {
		if _, err := LoadKeys(files); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestNewComponentRefusesAClientItCannotServe(t *testing.T) {
	good := defaultClient()
	with := func(f func(*Client)) Client { c := good; f(&c); return c }
	k := []*ecdsa.PrivateKey{newKey(t)}
	for name, o := range map[string]Options{
		"http issuer":       {Issuer: "http://np.example.com", Keys: k, Clients: []Client{good}},
		"trailing slash":    {Issuer: issuerURL + "/", Keys: k, Clients: []Client{good}},
		"issuer with query": {Issuer: issuerURL + "?a=b", Keys: k, Clients: []Client{good}},
		"no key":            {Issuer: issuerURL, Clients: []Client{good}},
		"no client":         {Issuer: issuerURL, Keys: k},
		"no role":           {Issuer: issuerURL, Keys: k, Clients: []Client{with(func(c *Client) { c.Role = "" })}},
		"bad hash":          {Issuer: issuerURL, Keys: k, Clients: []Client{with(func(c *Client) { c.SecretHash = "abc" })}},
		"uppercase hash":    {Issuer: issuerURL, Keys: k, Clients: []Client{with(func(c *Client) { c.SecretHash = strings.ToUpper(hash("x")) })}},
		"no redirects":      {Issuer: issuerURL, Keys: k, Clients: []Client{with(func(c *Client) { c.RedirectURIs = nil })}},
		"http redirect":     {Issuer: issuerURL, Keys: k, Clients: []Client{with(func(c *Client) { c.RedirectURIs = []string{"http://app.example.com/cb"} })}},
		"fragment":          {Issuer: issuerURL, Keys: k, Clients: []Client{with(func(c *Client) { c.RedirectURIs = []string{"https://app.example.com/cb#x"} })}},
		"duplicate client":  {Issuer: issuerURL, Keys: k, Clients: []Client{good, good}},
		"bad email domain":  {Issuer: issuerURL, Keys: k, Clients: []Client{good}, EmailDomain: "Example"},
	} {
		if _, err := NewComponent(state.New(nil), nil, o, nil); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if _, err := NewComponent(state.New(nil), nil, Options{Issuer: issuerURL, Keys: k, Clients: []Client{with(func(c *Client) { c.RedirectURIs = []string{"http://localhost:3000/cb"} })}}, nil); err != nil {
		t.Errorf("a localhost http redirect is for development and must be accepted: %v", err)
	}
}

type recorder struct {
	mu     sync.Mutex
	events []server.AuditEvent
}

func (r *recorder) Record(_ context.Context, e server.AuditEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
}

func TestSignInsAndRefusalsAreAudited(t *testing.T) {
	rec := &recorder{}
	eachSite(t, siteOptions{domain: "example.com", audit: rec}, func(t *databasetest.Sub, s *site) {
		p := newPKCE()
		code := s.signedInCode("alice", p, "staff")
		s.redeem(exchange(code, p), true)
		c := s.browser()
		s.signIn(c, "mallory", "/ui/")
		s.authorize(c, authorizeQuery(newPKCE(), nil))

		rec.mu.Lock()
		defer rec.mu.Unlock()
		seen := map[string]bool{}
		for _, e := range rec.events {
			if !strings.HasPrefix(e.Action, "idp.") {
				continue
			}
			seen[e.Action+"/"+e.Outcome] = true
			for _, v := range []string{e.Actor, e.Target, e.Detail} {
				if strings.Contains(v, code) || strings.Contains(v, clientSecret) {
					t.Errorf("audit event %+v holds a secret", e)
				}
			}
		}
		for _, want := range []string{"idp.authorize/ok", "idp.token/ok", "idp.authorize/denied"} {
			if !seen[want] {
				t.Errorf("no %s event; saw %v", want, seen)
			}
		}
	})
}

const launch = "https://np.example.com/investigation/api/v1/auth/sso/default/start?return_to=/"

func launchClient() Client {
	c := defaultClient()
	c.Name, c.LaunchURL = "Investigation", launch
	return c
}

func TestLinksListOnlyClientsWhoseRoleThePersonHolds(t *testing.T) {
	other := launchClient()
	other.ID, other.Name, other.Role = "wiki", "", server.Role("admin")
	other.LaunchURL = "https://np.example.com/wiki/start"
	silent := defaultClient() // a client with no launch_url has no link
	silent.ID = "silent"
	c, err := NewComponent(state.New(nil), nil, Options{Issuer: issuerURL, Keys: []*ecdsa.PrivateKey{newKey(t)}, Clients: []Client{launchClient(), other, silent}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Links(server.Identity{Roles: []server.Role{"insights"}}); len(got) != 0 {
		t.Errorf("a person with no matching role was given %v", got)
	}
	want := []server.Link{{Name: "Investigation", URL: launch}}
	if got := c.Links(server.Identity{Roles: []server.Role{needRole}}); !slices.Equal(got, want) {
		t.Errorf("links = %v, want %v", got, want)
	}
	// The label falls back to the id, and the operator's order is kept.
	got := c.Links(server.Identity{Roles: []server.Role{"admin", needRole}})
	want = append(want, server.Link{Name: "wiki", URL: "https://np.example.com/wiki/start"})
	if !slices.Equal(got, want) {
		t.Errorf("links = %v, want %v", got, want)
	}
}

func TestNewComponentRefusesALaunchURLItCannotTrust(t *testing.T) {
	k := []*ecdsa.PrivateKey{newKey(t)}
	for name, u := range map[string]string{
		"another host":     "https://evil.example.net/investigation/start",
		"http":             "http://np.example.com/investigation/start",
		"fragment":         launch + "#x",
		"userinfo":         "https://a:b@np.example.com/start",
		"relative":         "/investigation/start",
		"not a url":        "https://np.example.com/%zz",
		"a port elsewhere": "https://np.example.com:8443/start",
	} {
		c := launchClient()
		c.LaunchURL = u
		if _, err := NewComponent(state.New(nil), nil, Options{Issuer: issuerURL, Keys: k, Clients: []Client{c}}, nil); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	local := launchClient()
	local.RedirectURIs, local.LaunchURL = []string{"http://localhost:3000/cb"}, "http://localhost:3000/start"
	if _, err := NewComponent(state.New(nil), nil, Options{Issuer: issuerURL, Keys: k, Clients: []Client{local}}, nil); err != nil {
		t.Errorf("a localhost http launch_url is for development and must be accepted: %v", err)
	}
}

// The page is what the person sees, so the links are checked where the server
// renders them, and a role change shows on the next load with no new sign-in.
func TestTheShellPageCarriesTheLinksTheSignedInPersonMayUse(t *testing.T) {
	eachSite(t, siteOptions{clients: []Client{launchClient()}}, func(t *databasetest.Sub, s *site) {
		page := func(user string, groups ...string) []server.Link {
			c := s.browser()
			s.signIn(c, user, "/ui/", groups...)
			resp, err := c.Get(s.ts.URL + "/ui/")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			b, _ := io.ReadAll(resp.Body)
			var info server.SessionInfo
			raw := between(t.T, string(b), `<meta name="nitpick-session" content="`, `">`)
			if err := json.Unmarshal([]byte(html.UnescapeString(raw)), &info); err != nil {
				t.Fatalf("the session is not JSON: %v\n%s", err, raw)
			}
			if info.Links == nil {
				t.Error("links must be an empty list, not null, when there are none")
			}
			return info.Links
		}
		if got := page("mallory"); len(got) != 0 {
			t.Errorf("a person without the role was given %v", got)
		}
		if got := page("alice", "staff"); !slices.Equal(got, []server.Link{{Name: "Investigation", URL: launch}}) {
			t.Errorf("a person with the role got %v", got)
		}
	})
}
