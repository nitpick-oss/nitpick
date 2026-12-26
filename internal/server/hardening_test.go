package server

import (
	"bytes"
	"context"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nitpick-oss/nitpick/internal/server/state"
)

// guessedService refuses every password it is given and counts how many it was asked about.
type guessedService struct {
	*stubSelfService
	checked atomic.Int32
}

func (g *guessedService) ChangePassword(context.Context, Identity, string, string) (Identity, error) {
	g.checked.Add(1)
	return Identity{}, ErrWrongPassword
}

func newSelfService() *stubSelfService {
	return &stubSelfService{
		stubOnboarding:  stubOnboarding{localEnabled: true},
		canChange:       map[string]bool{"fake:alice": true},
		currentPassword: map[string]string{"alice": "old-password-123"},
		canReset:        true,
	}
}

func selfServiceEnv(t *testing.T, svc Onboarding, trust bool) *env {
	t.Helper()
	e := newEnv(t, Config{
		Components:        []Component{&stubComponent{name: "stub"}},
		Providers:         []Provider{fakeProvider{id: "fake"}},
		Roles:             newRoles(t, RoleRule{Roles: []Role{"admin"}, Provider: "fake", Group: "ops"}),
		Onboarding:        svc,
		Assets:            builtAssets(),
		TrustForwardedFor: trust,
	})
	t.Cleanup(func() { _ = e.srv.Close(context.Background()) })
	return e
}

// signedInCSRF signs alice in and returns the token her pages carry.
func (e *env) signedInCSRF(groups ...string) string {
	e.t.Helper()
	e.signIn("alice", groups...)
	_, page := e.do(http.MethodGet, "/ui/", nil, nil)
	return sessionOf(e.t, page).CSRF
}

// changeStatus posts a password change and is safe to call from any goroutine.
func (e *env) changeStatus(csrf, body string) (int, error) {
	req, err := http.NewRequest(http.MethodPost, e.ts.URL+"/v1/me/password", strings.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(CSRFHeader, csrf)
	resp, err := e.c.Do(req)
	if err != nil {
		return 0, err
	}
	return resp.StatusCode, resp.Body.Close()
}

func TestConcurrentPasswordChangesCannotExceedTheFailureLimit(t *testing.T) {
	svc := &guessedService{stubSelfService: newSelfService()}
	e := selfServiceEnv(t, svc, false)
	csrf := e.signedInCSRF()

	const tries = 24
	statuses := make(chan int, tries)
	begin := make(chan struct{})
	var wg sync.WaitGroup
	for range tries {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-begin
			status, err := e.changeStatus(csrf, `{"current_password":"guess","new_password":"brand-new-password-456"}`)
			if err != nil {
				t.Error(err)
			}
			statuses <- status
		}()
	}
	close(begin)
	wg.Wait()
	close(statuses)
	count := map[int]int{}
	for s := range statuses {
		count[s]++
	}
	if got := svc.checked.Load(); got != maxPasswordChangeFailures {
		t.Errorf("%d of %d parallel guesses reached the password check, want %d; statuses %v", got, tries, maxPasswordChangeFailures, count)
	}
	if count[http.StatusForbidden] != maxPasswordChangeFailures || count[http.StatusTooManyRequests] != tries-maxPasswordChangeFailures {
		t.Errorf("statuses = %v", count)
	}
}

func TestAPasswordChangeThatGuessedNothingIsNotCharged(t *testing.T) {
	svc := newSelfService()
	e := selfServiceEnv(t, svc, false)
	csrf := e.signedInCSRF()
	for i := range maxPasswordChangeFailures + 2 {
		if status, err := e.changeStatus(csrf, `{"current_password":"old-password-123","new_password":"short"}`); err != nil || status != http.StatusBadRequest {
			t.Fatalf("a short new password, try %d = %d %v, want 400", i, status, err)
		}
	}
	if status, err := e.changeStatus(csrf, `{"current_password":"old-password-123","new_password":"brand-new-password-456"}`); err != nil || status != http.StatusOK {
		t.Fatalf("the right password after them = %d %v, want 200", status, err)
	}
	if n, err := e.srv.state.Count(t.Context(), limitPasswordChange+":"); err != nil || n != 0 {
		t.Errorf("%d charges are left after a success, %v", n, err)
	}
}

func TestSelfServiceLimitsRefuseWhenStateIsUnavailable(t *testing.T) {
	svc := &guessedService{stubSelfService: newSelfService()}
	e := selfServiceEnv(t, svc, false)
	csrf := e.signedInCSRF()
	_, page := e.do(http.MethodGet, "/auth/forgot-password", nil, nil)
	form := between(t, page, `name="csrf_token" value="`, `"`)

	// Only the limits lose their store: the session is still read, so a refusal is theirs.
	gone := testDB(t)
	if err := gone.Close(); err != nil {
		t.Fatal(err)
	}
	e.srv.state = state.New(gone)

	if status, err := e.changeStatus(csrf, `{"current_password":"guess","new_password":"brand-new-password-456"}`); err != nil || status != http.StatusServiceUnavailable {
		t.Errorf("a password change that could not be counted = %d %v, want 503", status, err)
	}
	if svc.checked.Load() != 0 {
		t.Error("a password was checked although the attempt could not be counted")
	}
	r, _ := e.do(http.MethodPost, "/auth/forgot-password", url.Values{"identifier": {"alice"}, "csrf_token": {form}}, map[string]string{CSRFHeader: csrf})
	if r.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("a reset request that could not be counted = %d, want 503", r.StatusCode)
	}
	if err := e.srv.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := svc.requested(); len(got) != 0 {
		t.Errorf("reset mail was asked for although the request could not be counted: %v", got)
	}
}

func TestAFullSelfServiceTableRefusesNewKeysAndKeepsKnownOnes(t *testing.T) {
	old := maxSelfServiceKeys
	maxSelfServiceKeys = 2
	t.Cleanup(func() { maxSelfServiceKeys = old })
	e := selfServiceEnv(t, newSelfService(), false)
	for who, want := range map[string]bool{"a": true, "b": true} {
		if ok, err := e.srv.reserveAttempt(t.Context(), limitResetAddress, who, 5); err != nil || ok != want {
			t.Fatalf("%s = %v, %v", who, ok, err)
		}
	}
	if ok, err := e.srv.reserveAttempt(t.Context(), limitResetAddress, "c", 5); err != nil || ok {
		t.Errorf("a new key in a full table = %v, %v, want refused", ok, err)
	}
	if ok, err := e.srv.reserveAttempt(t.Context(), limitResetAddress, "a", 5); err != nil || !ok {
		t.Errorf("a key already counted = %v, %v, want allowed", ok, err)
	}
}

// forgot posts the forgot-password form from a forwarded address.
func (e *env) forgot(identifier, forwarded string) int {
	e.t.Helper()
	_, page := e.do(http.MethodGet, "/auth/forgot-password", nil, nil)
	form := url.Values{"identifier": {identifier}, "csrf_token": {between(e.t, page, `name="csrf_token" value="`, `"`)}}
	r, _ := e.do(http.MethodPost, "/auth/forgot-password", form, map[string]string{"X-Forwarded-For": forwarded})
	return r.StatusCode
}

func TestForgotPasswordLimitsUseTheTrustedClientAddress(t *testing.T) {
	svc := newSelfService()
	e := selfServiceEnv(t, svc, true)
	for i := range maxForgotRequestsPerIP + 3 {
		// One client moving about its own /64.
		if got := e.forgot("person"+string(rune('a'+i)), "2001:db8:1:2::"+string(rune('1'+i))); got != http.StatusOK {
			t.Fatalf("request %d = %d", i, got)
		}
	}
	// A request over the address limit is not charged to the account it names.
	if n, err := e.srv.state.Count(t.Context(), limitResetTarget+":"); err != nil || n != maxForgotRequestsPerIP {
		t.Errorf("%d identifiers are counted, %v, want %d", n, err, maxForgotRequestsPerIP)
	}
	e.forgot("other", "2001:db8:1:3::1")
	if err := e.srv.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := svc.requested(); len(got) != maxForgotRequestsPerIP+1 {
		t.Errorf("%d requests went through (%v), want %d from the first address and 1 from another", len(got), got, maxForgotRequestsPerIP)
	}

	untrusted := newSelfService()
	u := selfServiceEnv(t, untrusted, false)
	for i := range maxForgotRequestsPerIP + 3 {
		u.forgot("person"+string(rune('a'+i)), "203.0.113."+string(rune('1'+i)))
	}
	if err := u.srv.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := untrusted.requested(); len(got) != maxForgotRequestsPerIP {
		t.Errorf("untrusted, a client that names its own address got %d requests through, want %d", len(got), maxForgotRequestsPerIP)
	}
}

// slowMail holds every reset request until it is released, as a mail server would.
type slowMail struct {
	*stubSelfService
	entered chan struct{}
	release chan struct{}
}

func (m *slowMail) RequestPasswordReset(ctx context.Context, identifier string) error {
	m.entered <- struct{}{}
	select {
	case <-m.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	return m.stubSelfService.RequestPasswordReset(ctx, identifier)
}

func TestForgotPasswordRespondsBeforeMailDelivery(t *testing.T) {
	svc := &slowMail{stubSelfService: newSelfService(), entered: make(chan struct{}, 1), release: make(chan struct{})}
	e := selfServiceEnv(t, svc, false)
	answered := make(chan int, 1)
	go func() { answered <- e.forgot("alice", "") }()
	select {
	case got := <-answered:
		if got != http.StatusOK {
			t.Fatalf("the request = %d, want 200", got)
		}
	case <-time.After(20 * time.Second):
		close(svc.release)
		t.Fatal("the answer waited for the mail, so its time says whether the account exists")
	}
	<-svc.entered // the mail is being sent, and has not been
	if got := svc.requested(); len(got) != 0 {
		t.Fatalf("the mail was sent before it was released: %v", got)
	}
	close(svc.release)
	if err := e.srv.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := svc.requested(); len(got) != 1 || got[0] != "alice" {
		t.Errorf("after Close the reset requests are %v, want alice's: Close must wait for them", got)
	}
}

func TestBackgroundWorkIsBoundedAndEndsWithTheServer(t *testing.T) {
	b := newBackground()
	var stopped atomic.Int32
	hold := func(ctx context.Context) { <-ctx.Done(); stopped.Add(1) }
	started := 0
	for range maxBackgroundWaiting + 10 {
		if b.start(hold) {
			started++
		}
	}
	if started != maxBackgroundWaiting {
		t.Errorf("%d jobs were taken, want %d and the rest dropped", started, maxBackgroundWaiting)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if err := b.close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("close with jobs that do not finish = %v, want its deadline", err)
	}
	b.jobs.Wait() // hangs, and so fails, if close left a job running
	if stopped.Load() == 0 {
		t.Error("no job saw its context end")
	}
	if b.start(hold) {
		t.Error("a closed server took a job")
	}
}

// bigMultipart is a form with a file larger than the parser keeps in memory.
func bigMultipart(t *testing.T) (body []byte, contentType string) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	if err := w.WriteField(CSRFFormField, "forged"); err != nil {
		t.Fatal(err)
	}
	f, err := w.CreateFormFile("file", "big")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(make([]byte, 45<<20)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), w.FormDataContentType()
}

func TestOversizedMultipartIsRefusedWithoutLeavingTempFiles(t *testing.T) {
	body, contentType := bigMultipart(t)
	for name, signedIn := range map[string]bool{"signed out": false, "signed in": true} {
		t.Run(name, func(t *testing.T) {
			e := selfServiceEnv(t, newSelfService(), false)
			if signedIn {
				e.signIn("alice", "ops")
			} else {
				e.do(http.MethodGet, "/auth/login", nil, nil)
			}
			tmp := t.TempDir()
			t.Setenv("TMPDIR", tmp)
			for _, path := range []string{"/auth/fake/login", "/auth/forgot-password", "/auth/logout", "/ui/invite", "/v1/stub/change"} {
				for _, chunked := range []bool{false, true} {
					// The handler is called directly: over a connection net/http removes some
					// of the files afterwards, which would hide that they were written.
					req := httptest.NewRequest(http.MethodPost, e.ts.URL+path, bytes.NewReader(body))
					req.Header.Set("Content-Type", contentType)
					if chunked {
						req.ContentLength = -1
					}
					u, _ := url.Parse(e.ts.URL)
					for _, c := range e.c.Jar.Cookies(u) {
						req.AddCookie(c)
					}
					rec := httptest.NewRecorder()
					e.srv.ServeHTTP(rec, req)
					if rec.Code < 400 && path != "/auth/logout" {
						t.Errorf("%s (chunked %v) = %d, want a refusal", path, chunked, rec.Code)
					}
					left, err := os.ReadDir(tmp)
					if err != nil {
						t.Fatal(err)
					}
					if len(left) != 0 {
						t.Fatalf("%s (chunked %v) wrote %d temporary files", path, chunked, len(left))
					}
				}
			}
		})
	}
}

func TestACSRFTokenIsReadFromABoundedURLEncodedFormOnly(t *testing.T) {
	c := &CSRF{}
	secret := [32]byte{1}
	good := url.Values{CSRFFormField: {c.Token(secret)}}
	post := func(contentType, body string) bool {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		r.Header.Set("Content-Type", contentType)
		return c.Valid(r, secret)
	}
	const encoded = "application/x-www-form-urlencoded"
	if !post(encoded, good.Encode()) || !post(encoded+"; charset=utf-8", good.Encode()) {
		t.Error("a small form with the right token was refused")
	}
	if post(encoded, good.Encode()+"&pad="+strings.Repeat("x", maxFormBody)) {
		t.Error("a form over the limit was read")
	}
	if post(encoded+"-not", good.Encode()) {
		t.Error("a type that only begins like a form was read as one")
	}
}

func TestAnAuthorizationHeaderDoesNotBypassCSRFForACookieSession(t *testing.T) {
	e := selfServiceEnv(t, newSelfService(), false)
	csrf := e.signedInCSRF("ops")
	// Positive control: this session, with its token and no header, may make the change.
	if r, _ := e.do(http.MethodPost, "/v1/stub/change", nil, map[string]string{CSRFHeader: csrf}); r.StatusCode != http.StatusOK {
		t.Fatalf("the change with a token = %d, want 200", r.StatusCode)
	}
	for _, value := range []string{"Bearer junk", "Basic junk", "x"} {
		if r, _ := e.do(http.MethodPost, "/v1/stub/change", nil, map[string]string{"Authorization": value}); r.StatusCode != http.StatusUnauthorized {
			t.Errorf("Authorization %q with a cookie and no token = %d, want 401", value, r.StatusCode)
		}
	}
	if r, _ := e.do(http.MethodPost, "/auth/logout", nil, map[string]string{"Authorization": "x"}); r.StatusCode != http.StatusForbidden {
		t.Errorf("signing out that way = %d, want 403", r.StatusCode)
	}
	if r, _ := e.do(http.MethodGet, "/v1/stub/secret", nil, nil); r.StatusCode != http.StatusOK {
		t.Errorf("the session afterwards = %d, want it still signed in", r.StatusCode)
	}
}

func TestIPv6AddressesInOnePrefixShareALimit(t *testing.T) {
	for _, tc := range []struct {
		name, remote string
		forwarded    []string
		trust        bool
		want         string
	}{
		{"IPv6 is its /64", "[2001:db8:1:2:aaaa::1]:443", nil, false, "2001:db8:1:2::/64"},
		{"another host in it", "[2001:db8:1:2:bbbb::9]:9", nil, false, "2001:db8:1:2::/64"},
		{"the next /64", "[2001:db8:1:3::1]:443", nil, false, "2001:db8:1:3::/64"},
		{"a zone is dropped", "[fe80::1%eth0]:443", nil, false, "fe80::/64"},
		{"IPv4 is itself", "192.0.2.7:443", nil, false, "192.0.2.7"},
		{"IPv4 mapped into IPv6", "[::ffff:192.0.2.7]:443", nil, false, "192.0.2.7"},
		{"forwarded and trusted", "10.0.0.1:1", []string{"6.6.6.6, 2001:db8:1:2::5"}, true, "2001:db8:1:2::/64"},
		{"forwarded with a port", "10.0.0.1:1", []string{"192.0.2.7:5555"}, true, "192.0.2.7"},
		{"the proxy's own header line", "10.0.0.1:1", []string{"6.6.6.6", "192.0.2.7"}, true, "192.0.2.7"},
		{"forwarded and not an address", "10.0.0.1:1", []string{"unknown"}, true, "10.0.0.1"},
		{"forwarded and not trusted", "10.0.0.1:1", []string{"6.6.6.6"}, false, "10.0.0.1"},
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = tc.remote
		for _, line := range tc.forwarded {
			r.Header.Add("X-Forwarded-For", line)
		}
		if got := ClientAddress(r, tc.trust); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
