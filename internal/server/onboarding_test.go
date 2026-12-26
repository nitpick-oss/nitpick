package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

type stubOnboarding struct {
	localEnabled bool
	invites      map[string]InviteInfo
	resets       map[string]ResetInfo
	taken        map[string]bool
	redeemedSSO  map[string]Identity
}

func (o *stubOnboarding) LocalAccountsEnabled() bool { return o.localEnabled }

func (o *stubOnboarding) LookupInvite(_ context.Context, token string) (InviteInfo, error) {
	info, ok := o.invites[token]
	if !ok {
		return InviteInfo{}, ErrOnboardingUnavailable
	}
	return info, nil
}

func (o *stubOnboarding) RedeemInviteLocal(_ context.Context, token, username, password string) (Identity, error) {
	info, ok := o.invites[token]
	if !ok {
		return Identity{}, ErrOnboardingUnavailable
	}
	if info.Username != "" {
		username = info.Username
	}
	if len(password) < 12 {
		return Identity{}, ErrOnboardingInvalid
	}
	if o.taken[strings.ToLower(username)] {
		return Identity{}, ErrOnboardingUsernameTaken
	}
	delete(o.invites, token)
	return Identity{Provider: "password", Subject: username, Name: username}, nil
}

func (o *stubOnboarding) RedeemInviteSSO(_ context.Context, token string, id Identity) error {
	info, ok := o.invites[token]
	if !ok {
		return ErrOnboardingUnavailable
	}
	if info.Username != "" {
		return ErrOnboardingInvalid
	}
	delete(o.invites, token)
	o.redeemedSSO[token] = id
	return nil
}

func (o *stubOnboarding) LookupReset(_ context.Context, token string) (ResetInfo, error) {
	info, ok := o.resets[token]
	if !ok {
		return ResetInfo{}, ErrOnboardingUnavailable
	}
	return info, nil
}

func (o *stubOnboarding) RedeemReset(_ context.Context, token, password string) (Identity, error) {
	info, ok := o.resets[token]
	if !ok {
		return Identity{}, ErrOnboardingUnavailable
	}
	if len(password) < 12 {
		return Identity{}, ErrOnboardingInvalid
	}
	delete(o.resets, token)
	return Identity{Provider: "password", Subject: info.Username, Name: info.Username}, nil
}

type fakeRedirectProvider struct {
	id, label string
	identity  Identity
}

func (p *fakeRedirectProvider) ID() string               { return p.id }
func (p *fakeRedirectProvider) Label() string            { return p.label }
func (p *fakeRedirectProvider) Form() LoginForm          { return FormRedirect }
func (p *fakeRedirectProvider) CrossSitePosts() []string { return nil }
func (p *fakeRedirectProvider) Mount(mux *http.ServeMux, host Host) {
	mux.HandleFunc("GET /auth/"+p.id+"/login", func(w http.ResponseWriter, r *http.Request) {
		host.SignIn(w, r, p.identity, r.URL.Query().Get("next"))
	})
}

func extractInputValue(t *testing.T, body, name string) string {
	t.Helper()
	needle := `name="` + name + `" value="`
	idx := strings.Index(body, needle)
	if idx < 0 {
		t.Fatalf("input %q not found in body", name)
	}
	rest := body[idx+len(needle):]
	end := strings.Index(rest, `"`)
	if end < 0 {
		t.Fatalf("unterminated value for input %q", name)
	}
	return rest[:end]
}

func TestInviteLocalRedemptionRequiresCSRFAndSignsUserIn(t *testing.T) {
	ob := &stubOnboarding{
		localEnabled: true,
		invites: map[string]InviteInfo{
			"npi_valid": {Email: "alice@example.com", Roles: []string{"insights"}, ExpiresAt: time.Now().Add(time.Hour)},
		},
		taken: map[string]bool{"taken": true},
	}
	srv, err := New(Config{
		DB:         testDB(t),
		Providers:  []Provider{fakeProvider{id: "password"}},
		Onboarding: ob,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Unknown token renders 404.
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://np.example.com/auth/invite/npi_missing", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown invite status = %d, want 404", w.Code)
	}

	// GET valid invite returns form with CSRF token and pre-session cookie.
	w = httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://np.example.com/auth/invite/npi_valid", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET invite status = %d, want 200", w.Code)
	}
	csrfTok := extractInputValue(t, w.Body.String(), "csrf_token")
	cookies := w.Result().Cookies()

	// POST without CSRF is forbidden.
	form := url.Values{"username": {"alice"}, "password": {"correct-horse-123"}, "confirm_password": {"correct-horse-123"}}
	req := httptest.NewRequest(http.MethodPost, "https://np.example.com/auth/invite/npi_valid", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://np.example.com")
	w = httptest.NewRecorder()
	srv.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("POST without CSRF status = %d, want 403", w.Code)
	}

	// POST with taken username returns 409 and preserves invite.
	form.Set("username", "taken")
	form.Set("csrf_token", csrfTok)
	req = httptest.NewRequest(http.MethodPost, "https://np.example.com/auth/invite/npi_valid", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://np.example.com")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	w = httptest.NewRecorder()
	srv.ServeHTTP(w, req)
	if w.Code != http.StatusConflict {
		t.Fatalf("taken username status = %d, want 409", w.Code)
	}

	// POST with valid username and matching password signs user in and redirects to /ui/.
	form.Set("username", "alice")
	req = httptest.NewRequest(http.MethodPost, "https://np.example.com/auth/invite/npi_valid", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://np.example.com")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	w = httptest.NewRecorder()
	srv.ServeHTTP(w, req)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/ui/" {
		t.Fatalf("redeem status = %d location = %q, want 303 /ui/", w.Code, w.Header().Get("Location"))
	}
	var sessionCookie *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == SessionCookie {
			sessionCookie = c
		}
	}
	if sessionCookie == nil {
		t.Fatal("expected session cookie after invite redemption")
	}
}

func TestInviteSSOFlowRedirectsThroughProviderAndAcceptsInvite(t *testing.T) {
	ob := &stubOnboarding{
		localEnabled: true,
		invites: map[string]InviteInfo{
			"npi_sso": {Roles: []string{"insights"}, ExpiresAt: time.Now().Add(time.Hour)},
		},
		redeemedSSO: map[string]Identity{},
	}
	sso := &fakeRedirectProvider{
		id:       "oauth2",
		label:    "GitHub",
		identity: Identity{Provider: "oauth2", Subject: "github#42", Name: "Octocat"},
	}
	srv, err := New(Config{
		DB:         testDB(t),
		Providers:  []Provider{fakeProvider{id: "password"}, sso},
		Onboarding: ob,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Load invite page and confirm GitHub button appears.
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://np.example.com/auth/invite/npi_sso", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Accept with GitHub") {
		t.Fatalf("GET invite status=%d missing GitHub SSO option", w.Code)
	}
	csrfTok := extractInputValue(t, w.Body.String(), "csrf_token")
	preCookies := w.Result().Cookies()

	// 2. Start SSO flow via POST /auth/invite/{token}/start-sso.
	form := url.Values{"provider": {"oauth2"}, "csrf_token": {csrfTok}}
	req := httptest.NewRequest(http.MethodPost, "https://np.example.com/auth/invite/npi_sso/start-sso", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://np.example.com")
	for _, c := range preCookies {
		req.AddCookie(c)
	}
	w = httptest.NewRecorder()
	srv.ServeHTTP(w, req)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/auth/invite/sso/oauth2" {
		t.Fatalf("start-sso status=%d location=%q", w.Code, w.Header().Get("Location"))
	}
	continueLoc := w.Header().Get("Location")
	flowCookies := w.Result().Cookies()

	// 3. Same-origin interstitial finishes the form submission on 'self' and
	// hands off to the provider login via meta refresh and fallback link.
	req = httptest.NewRequest(http.MethodGet, "https://np.example.com"+continueLoc, nil)
	for _, c := range flowCookies {
		req.AddCookie(c)
	}
	w = httptest.NewRecorder()
	srv.ServeHTTP(w, req)
	wantLogin := "/auth/oauth2/login?next=%2Fui%2Finvite"
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `content="0;url=`+wantLogin+`"`) || !strings.Contains(w.Body.String(), `href="`+wantLogin+`"`) {
		t.Fatalf("GET %s status=%d body=%s", continueLoc, w.Code, w.Body.String())
	}

	// 4. Follow handoff to fake GitHub login which signs user in and redirects to /ui/invite.
	w = httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://np.example.com"+wantLogin, nil))
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/ui/invite" {
		t.Fatalf("oauth login status=%d location=%q", w.Code, w.Header().Get("Location"))
	}
	sessCookies := w.Result().Cookies()

	// 5. Load /ui/invite with both session and invite flow cookies.
	req = httptest.NewRequest(http.MethodGet, "https://np.example.com/ui/invite", nil)
	for _, c := range append(flowCookies, sessCookies...) {
		req.AddCookie(c)
	}
	w = httptest.NewRecorder()
	srv.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Octocat") {
		t.Fatalf("GET /ui/invite status=%d body=%s", w.Code, w.Body.String())
	}
	sessCSRF := extractInputValue(t, w.Body.String(), "csrf_token")

	// 6. POST /ui/invite accepts the invite for github#42.
	acceptForm := url.Values{"csrf_token": {sessCSRF}}
	req = httptest.NewRequest(http.MethodPost, "https://np.example.com/ui/invite", strings.NewReader(acceptForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://np.example.com")
	for _, c := range append(flowCookies, sessCookies...) {
		req.AddCookie(c)
	}
	w = httptest.NewRecorder()
	srv.ServeHTTP(w, req)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/ui/" {
		t.Fatalf("POST /ui/invite status=%d location=%q", w.Code, w.Header().Get("Location"))
	}
	got, ok := ob.redeemedSSO["npi_sso"]
	if !ok || got.Provider != "oauth2" || got.Subject != "github#42" {
		t.Fatalf("redeemedSSO = %+v, want oauth2:github#42", got)
	}
}

func TestPasswordResetPageValidatesAndSignsUserIn(t *testing.T) {
	ob := &stubOnboarding{
		localEnabled: true,
		resets: map[string]ResetInfo{
			"npr_valid": {Username: "alice", ExpiresAt: time.Now().Add(time.Hour)},
		},
	}
	srv, err := New(Config{
		DB:         testDB(t),
		Providers:  []Provider{fakeProvider{id: "password"}},
		Onboarding: ob,
	})
	if err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://np.example.com/auth/reset/npr_valid", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "alice") {
		t.Fatalf("GET reset status=%d", w.Code)
	}
	csrfTok := extractInputValue(t, w.Body.String(), "csrf_token")
	cookies := w.Result().Cookies()

	// Mismatched confirmation returns 400 and does not consume token.
	form := url.Values{"password": {"new-password-12345"}, "confirm_password": {"different-password"}, "csrf_token": {csrfTok}}
	req := httptest.NewRequest(http.MethodPost, "https://np.example.com/auth/reset/npr_valid", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://np.example.com")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	w = httptest.NewRecorder()
	srv.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("mismatch status = %d, want 400", w.Code)
	}

	// Matching passwords succeed and sign user in.
	form.Set("confirm_password", "new-password-12345")
	req = httptest.NewRequest(http.MethodPost, "https://np.example.com/auth/reset/npr_valid", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://np.example.com")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	w = httptest.NewRecorder()
	srv.ServeHTTP(w, req)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/ui/" {
		t.Fatalf("reset status = %d location = %q, want 303 /ui/", w.Code, w.Header().Get("Location"))
	}
}

func TestCombineDirectoriesDelegatesToFirstGovernedDirectory(t *testing.T) {
	dirA := stubDirectory{provider: "password", entry: DirectoryEntry{Governed: true, Known: true, Active: false, Generation: 2}}
	dirB := stubDirectory{provider: "oidc", entry: DirectoryEntry{Governed: true, Known: true, Active: true, Generation: 5}}
	combined := CombineDirectories(nil, dirA, dirB)

	gotA, err := combined.Lookup(context.Background(), "password", "alice")
	if err != nil || !gotA.Governed || gotA.Active || gotA.Generation != 2 {
		t.Fatalf("password lookup = %+v, %v", gotA, err)
	}
	gotB, err := combined.Lookup(context.Background(), "oidc", "sub1")
	if err != nil || !gotB.Governed || !gotB.Active || gotB.Generation != 5 {
		t.Fatalf("oidc lookup = %+v, %v", gotB, err)
	}
	gotC, err := combined.Lookup(context.Background(), "saml", "other")
	if err != nil || gotC.Governed {
		t.Fatalf("ungoverned lookup = %+v, %v", gotC, err)
	}
}

type stubDirectory struct {
	provider string
	entry    DirectoryEntry
}

func (d stubDirectory) Lookup(_ context.Context, provider, _ string) (DirectoryEntry, error) {
	if provider == d.provider {
		return d.entry, nil
	}
	return DirectoryEntry{}, nil
}

func TestInvitePagePreservesSameOriginAndRefreshesPreSessionCookie(t *testing.T) {
	ob := &stubOnboarding{
		localEnabled: true,
		invites: map[string]InviteInfo{
			"npi_valid": {Email: "alice@example.com", Roles: []string{"insights"}, ExpiresAt: time.Now().Add(time.Hour)},
		},
	}
	srv, err := New(Config{
		DB:         testDB(t),
		Providers:  []Provider{fakeProvider{id: "password"}},
		Onboarding: ob,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Browser form POSTs from a Referrer-Policy: no-referrer page send Origin: null,
	// which sameOrigin refuses; invite pages must send Referrer-Policy: same-origin.
	req := httptest.NewRequest(http.MethodGet, "https://np.example.com/auth/invite/npi_valid", nil)
	req.AddCookie(&http.Cookie{Name: PreSessionCookie, Value: "existing-pre-session-secret"})
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET invite status = %d, want 200", w.Code)
	}
	if got := w.Header().Get("Referrer-Policy"); got != "same-origin" {
		t.Fatalf("Referrer-Policy = %q, want same-origin", got)
	}
	var refreshed *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == PreSessionCookie {
			refreshed = c
		}
	}
	if refreshed == nil || refreshed.Value != "existing-pre-session-secret" || refreshed.MaxAge != 3600 {
		t.Fatalf("pre-session cookie = %+v, want refreshed MaxAge=3600 keeping existing value", refreshed)
	}
}

func TestInviteFormFallsBackToPreSessionWhenAccessResolutionFails(t *testing.T) {
	ob := &stubOnboarding{
		localEnabled: true,
		invites: map[string]InviteInfo{
			"npi_valid": {Email: "alice@example.com", Roles: []string{"insights"}, ExpiresAt: time.Now().Add(time.Hour)},
		},
	}
	dirErr := context.DeadlineExceeded
	srv, err := New(Config{
		DB:         testDB(t),
		Providers:  []Provider{fakeProvider{id: "password"}},
		Onboarding: ob,
		Directory:  failingDirectory{err: &dirErr},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Seed a session cookie whose access check fails on GET, leaving IdentityFrom empty.
	seedW := httptest.NewRecorder()
	if err := srv.Sessions().Start(context.Background(), seedW, Identity{Provider: "password", Subject: "admin"}); err != nil {
		t.Fatal(err)
	}
	var sessCookie *http.Cookie
	for _, c := range seedW.Result().Cookies() {
		if c.Name == SessionCookie {
			sessCookie = c
		}
	}
	if sessCookie == nil {
		t.Fatal("missing session cookie")
	}

	getReq := httptest.NewRequest(http.MethodGet, "https://np.example.com/auth/invite/npi_valid", nil)
	getReq.AddCookie(sessCookie)
	getW := httptest.NewRecorder()
	srv.ServeHTTP(getW, getReq)
	if getW.Code != http.StatusOK {
		t.Fatalf("GET invite status = %d, want 200", getW.Code)
	}
	csrfTok := extractInputValue(t, getW.Body.String(), "csrf_token")
	preCookies := getW.Result().Cookies()

	// POST with the emitted pre-session cookie and token must pass CSRF validation
	// instead of returning 403 (SignIn hits the failing directory and returns 503).
	form := url.Values{
		"username":         {"alice"},
		"password":         {"correct-horse-123"},
		"confirm_password": {"correct-horse-123"},
		"csrf_token":       {csrfTok},
	}
	postReq := httptest.NewRequest(http.MethodPost, "https://np.example.com/auth/invite/npi_valid", strings.NewReader(form.Encode()))
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postReq.Header.Set("Origin", "https://np.example.com")
	postReq.AddCookie(sessCookie)
	for _, c := range preCookies {
		postReq.AddCookie(c)
	}
	postW := httptest.NewRecorder()
	srv.ServeHTTP(postW, postReq)
	if postW.Code != http.StatusServiceUnavailable {
		t.Fatalf("POST invite status = %d body=%q, want 503 (CSRF accepted, SignIn hit failing directory)", postW.Code, postW.Body.String())
	}
}

func TestInviteSSORedirectRejectsMissingFlowAndUnknownProvider(t *testing.T) {
	ob := &stubOnboarding{
		localEnabled: true,
		invites:      map[string]InviteInfo{},
	}
	sso := &fakeRedirectProvider{id: "oauth2", label: "GitHub"}
	srv, err := New(Config{
		DB:         testDB(t),
		Providers:  []Provider{fakeProvider{id: "password"}, sso},
		Onboarding: ob,
	})
	if err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://np.example.com/auth/invite/sso/unknown", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown provider status = %d, want 404", w.Code)
	}

	w = httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://np.example.com/auth/invite/sso/oauth2", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("missing invite flow cookie status = %d, want 404", w.Code)
	}
}

type failingDirectory struct {
	err *error
}

func (d failingDirectory) Lookup(context.Context, string, string) (DirectoryEntry, error) {
	if d.err != nil && *d.err != nil {
		return DirectoryEntry{}, *d.err
	}
	return DirectoryEntry{}, nil
}
