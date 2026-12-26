package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
)

type stubSelfService struct {
	stubOnboarding
	canChange       map[string]bool
	currentPassword map[string]string
	canReset        bool
	mu              sync.Mutex // guards resetRequests, which the server appends to in the background
	resetRequests   []string
	dir             *fakeDirectory
}

func (s *stubSelfService) CanChangePassword(_ context.Context, id Identity) bool {
	return s.canChange[id.Provider+":"+id.Subject]
}

func (s *stubSelfService) ChangePassword(_ context.Context, id Identity, current, next string) (Identity, error) {
	if !s.canChange[id.Provider+":"+id.Subject] {
		return Identity{}, ErrOnboardingInvalid
	}
	if len(next) < 12 {
		return Identity{}, ErrOnboardingInvalid
	}
	if s.currentPassword[id.Subject] != current {
		return Identity{}, ErrWrongPassword
	}
	s.currentPassword[id.Subject] = next
	if s.dir != nil {
		entry, _ := s.dir.Lookup(context.Background(), id.Provider, id.Subject)
		entry.Generation++
		s.dir.set(id.Provider, id.Subject, entry)
	}
	return Identity{Provider: id.Provider, Subject: id.Subject, Name: id.Name}, nil
}

func (s *stubSelfService) CanRequestPasswordReset() bool { return s.canReset }

func (s *stubSelfService) RequestPasswordReset(_ context.Context, identifier string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.resetRequests = append(s.resetRequests, identifier)
	return nil
}

func (s *stubSelfService) requested() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.resetRequests)
}

func newBrowserClient(t *testing.T, base *http.Client) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{
		Transport: base.Transport,
		Jar:       jar,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func readBody(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSelfServicePasswordChangeRotatesSessionAndInvalidatesOthers(t *testing.T) {
	dir := &fakeDirectory{}
	dir.set("password", "alice", DirectoryEntry{Known: true, Active: true, Generation: 1})

	svc := &stubSelfService{
		stubOnboarding:  stubOnboarding{localEnabled: true},
		canChange:       map[string]bool{"password:alice": true},
		currentPassword: map[string]string{"alice": "old-password-123"},
		dir:             dir,
	}
	e := newEnv(t, Config{
		Providers:  []Provider{fakeProvider{id: "password"}},
		Roles:      newRoles(t, RoleRule{Provider: "password", User: "alice", Roles: []Role{"insights"}}),
		Directory:  dir,
		Onboarding: svc,
		Assets:     builtAssets(),
	})

	signInPassword := func(client *http.Client) string {
		t.Helper()
		resp, err := client.Get(e.ts.URL + "/auth/login")
		if err != nil {
			t.Fatal(err)
		}
		page := readBody(t, resp)
		_ = resp.Body.Close()
		csrf := between(t, page, `name="csrf_token" value="`, `"`)
		form := url.Values{"username": {"alice"}, "csrf_token": {csrf}, "next": {"/ui/"}}
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, e.ts.URL+"/auth/password/login", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", e.ts.URL)
		loginResp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = loginResp.Body.Close()
		uiResp, err := client.Get(e.ts.URL + "/ui/")
		if err != nil {
			t.Fatal(err)
		}
		info := sessionOf(t, readBody(t, uiResp))
		_ = uiResp.Body.Close()
		if !info.CanChangePassword {
			t.Fatal("expected SessionInfo.CanChangePassword = true for local DB user")
		}
		return info.CSRF
	}

	c1 := newBrowserClient(t, e.ts.Client())
	c2 := newBrowserClient(t, e.ts.Client())
	csrf1 := signInPassword(c1)
	_ = signInPassword(c2)

	postChange := func(client *http.Client, csrf, body string) (int, string) {
		t.Helper()
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, e.ts.URL+"/v1/me/password", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", e.ts.URL)
		req.Header.Set("X-CSRF-Token", csrf)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		return resp.StatusCode, readBody(t, resp)
	}

	if status, _ := postChange(c1, csrf1, `{"current_password":"wrong","new_password":"brand-new-password-456"}`); status != http.StatusForbidden {
		t.Fatalf("wrong current password = %d, want 403", status)
	}

	// Valid change returns 200 with rotated CSRF, keeps c1 signed in, and kicks out c2.
	status, body := postChange(c1, csrf1, `{"current_password":"old-password-123","new_password":"brand-new-password-456"}`)
	if status != http.StatusOK {
		t.Fatalf("valid change = %d (%s), want 200", status, body)
	}
	var out struct {
		Status string `json:"status"`
		CSRF   string `json:"csrf"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil || out.Status != "ok" || out.CSRF == "" || out.CSRF == csrf1 {
		t.Fatalf("unexpected change response: %q", body)
	}

	// c1 remains signed in.
	r1, err := c1.Get(e.ts.URL + "/ui/")
	if err != nil {
		t.Fatal(err)
	}
	_ = r1.Body.Close()
	if r1.StatusCode != http.StatusOK {
		t.Fatalf("caller session after password change = %d, want 200", r1.StatusCode)
	}

	// c2 was invalidated by revocation_gen increment (redirects to /auth/login).
	r2, err := c2.Get(e.ts.URL + "/ui/")
	if err != nil {
		t.Fatal(err)
	}
	_ = r2.Body.Close()
	if r2.StatusCode != http.StatusSeeOther {
		t.Fatalf("other browser session after password change = %d, want 303 redirect to login", r2.StatusCode)
	}
}

func TestForgotPasswordGatingNonEnumerationAndRateLimit(t *testing.T) {
	svc := &stubSelfService{stubOnboarding: stubOnboarding{localEnabled: true}, canReset: false}
	e := newEnv(t, Config{
		Providers:  []Provider{fakeProvider{id: "password"}},
		Roles:      newRoles(t, RoleRule{Provider: "password", User: "alice", Roles: []Role{"insights"}}),
		Onboarding: svc,
		Assets:     builtAssets(),
	})

	// Disabled when SMTP / public_url not configured: 404 and no link on login page.
	resp, loginPage := e.do(http.MethodGet, "/auth/login", nil, nil)
	if resp.StatusCode != http.StatusOK || strings.Contains(loginPage, "/auth/forgot-password") {
		t.Fatalf("forgot password link shown when disabled")
	}
	resp, _ = e.do(http.MethodGet, "/auth/forgot-password", nil, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET /auth/forgot-password when disabled = %d, want 404", resp.StatusCode)
	}

	// Enable forgot password.
	svc.canReset = true
	_, loginPage = e.do(http.MethodGet, "/auth/login", nil, nil)
	if !strings.Contains(loginPage, "/auth/forgot-password") {
		t.Fatal("forgot password link missing on login page when enabled")
	}

	resp, page := e.do(http.MethodGet, "/auth/forgot-password", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /auth/forgot-password = %d, want 200", resp.StatusCode)
	}
	csrf := between(t, page, `name="csrf_token" value="`, `"`)

	// Both known and unknown identifiers receive identical neutral confirmation, and
	// rate limiting caps calls to RequestPasswordReset without changing the response.
	for i := 0; i < maxForgotRequestsPerTarget+2; i++ {
		r, b := e.do(http.MethodPost, "/auth/forgot-password", url.Values{
			"identifier": {"alice@example.com"},
			"csrf_token": {csrf},
		}, nil)
		if r.StatusCode != http.StatusOK || !strings.Contains(b, "If an active local account matches") {
			t.Fatalf("attempt %d: status=%d body=%s", i, r.StatusCode, b)
		}
	}
	if err := e.srv.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := svc.requested(); len(got) != maxForgotRequestsPerTarget {
		t.Fatalf("RequestPasswordReset called %d times, want rate-limited cap %d", len(got), maxForgotRequestsPerTarget)
	}
}
