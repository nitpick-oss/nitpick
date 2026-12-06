package login

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeServer speaks the server's device routes. answer is called for each poll with how
// many polls have been made, and returns the status and body.
type fakeServer struct {
	*httptest.Server
	mu      sync.Mutex
	started map[string]string
	polls   atomic.Int32
	answer  func(n int) (int, any)
	start   func() (int, any)
}

func newFake(t *testing.T) *fakeServer {
	t.Helper()
	f := &fakeServer{}
	f.start = func() (int, any) {
		return 200, map[string]any{"device_code": "npd_secret", "user_code": "BCDF-GHJK", "verification_path": "/ui/device", "expires_in": 600, "interval": 5}
	}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		var status int
		var out any
		switch r.URL.Path {
		case "/v1/device/code":
			f.mu.Lock()
			f.started = body
			f.mu.Unlock()
			status, out = f.start()
		case "/v1/device/token":
			if body["device_code"] != "npd_secret" {
				status, out = 400, map[string]string{"error": "expired_token"}
				break
			}
			status, out = f.answer(int(f.polls.Add(1)))
		default:
			status, out = 404, map[string]string{"error": "not found"}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(f.Close)
	return f
}

// client waits instantly and records the waits, so a test reads the intervals.
func client(waits *[]time.Duration) *Client {
	c := NewClient()
	c.Wait = func(ctx context.Context, d time.Duration) error {
		*waits = append(*waits, d)
		return ctx.Err()
	}
	return c
}

func pending() (int, any) { return 400, map[string]string{"error": "authorization_pending"} }
func approved() (int, any) {
	exp := time.Now().Add(90 * 24 * time.Hour).UTC()
	return 200, Result{ApprovedBy: "password:ana", Tokens: []Token{
		{Component: "insights", Role: "write", Name: "n", Secret: "npt_i", ExpiresAt: &exp},
		{Component: "notary", Role: "provisional", Name: "n", Secret: "npt_n", ExpiresAt: &exp},
	}}
}

func TestStartReportsWhoIsAskingAndBuildsTheLinkFromTheAddressThePersonTyped(t *testing.T) {
	f := newFake(t)
	var waits []time.Duration
	code, err := client(&waits).Start(context.Background(), f.URL, "nitpick login", "laptop-01")
	if err != nil {
		t.Fatal(err)
	}
	if f.started["client_name"] != "nitpick login" || f.started["hostname"] != "laptop-01" {
		t.Errorf("the server was told %v", f.started)
	}
	if code.UserCode != "BCDF-GHJK" || code.VerifyURL != f.URL+"/ui/device?code=BCDF-GHJK" || code.Interval != 5*time.Second || code.ExpiresIn != 10*time.Minute {
		t.Errorf("code = %+v", code)
	}
}

func TestAServerCannotSendThePersonToAnotherHost(t *testing.T) {
	f := newFake(t)
	var waits []time.Duration
	for _, path := range []string{"https://attacker.example/ui/device", "//attacker.example/ui/device", "/elsewhere", ""} {
		f.start = func() (int, any) {
			return 200, map[string]any{"device_code": "npd_secret", "user_code": "BCDF-GHJK", "verification_path": path, "expires_in": 60, "interval": 1}
		}
		if code, err := client(&waits).Start(context.Background(), f.URL, "x", "y"); err == nil {
			t.Errorf("verification_path %q was accepted: %+v", path, code)
		}
	}
}

func TestStartSaysWhenTheServerHasNoDeviceSignIn(t *testing.T) {
	f := newFake(t)
	f.start = func() (int, any) { return 404, map[string]string{"error": "not found"} }
	var waits []time.Duration
	if _, err := client(&waits).Start(context.Background(), f.URL, "x", "y"); !errors.Is(err, ErrNotEnabled) {
		t.Fatalf("err = %v, want ErrNotEnabled", err)
	}
	f.start = func() (int, any) { return 503, map[string]string{"error": "temporarily_unavailable"} }
	if _, err := client(&waits).Start(context.Background(), f.URL, "x", "y"); err == nil || !strings.Contains(err.Error(), "too many") {
		t.Fatalf("err = %v, want it to say the server is full", err)
	}
}

func TestPollWaitsForApprovalThenReturnsTheTokens(t *testing.T) {
	f := newFake(t)
	f.answer = func(n int) (int, any) {
		if n < 3 {
			return pending()
		}
		return approved()
	}
	var waits []time.Duration
	c := client(&waits)
	code, _ := c.Start(context.Background(), f.URL, "x", "y")
	got, err := c.Poll(context.Background(), f.URL, code)
	if err != nil {
		t.Fatal(err)
	}
	if got.ApprovedBy != "password:ana" || len(got.Tokens) != 2 {
		t.Fatalf("result = %+v", got)
	}
	if tok, ok := got.Token("notary"); !ok || tok.Secret != "npt_n" {
		t.Errorf("notary token = %+v %v", tok, ok)
	}
	if f.polls.Load() != 3 || len(waits) != 3 || waits[0] != 5*time.Second {
		t.Errorf("polls=%d waits=%v, want 3 polls each after the server's interval", f.polls.Load(), waits)
	}
}

func TestPollSlowsDownWhenTheServerSaysSoAndKeepsTheNewPace(t *testing.T) {
	f := newFake(t)
	f.answer = func(n int) (int, any) {
		switch n {
		case 1:
			return 400, map[string]string{"error": "slow_down"}
		case 2:
			return pending()
		}
		return approved()
	}
	var waits []time.Duration
	c := client(&waits)
	code, _ := c.Start(context.Background(), f.URL, "x", "y")
	if _, err := c.Poll(context.Background(), f.URL, code); err != nil {
		t.Fatal(err)
	}
	if len(waits) != 3 || waits[0] != 5*time.Second || waits[1] != 10*time.Second || waits[2] != 10*time.Second {
		t.Errorf("waits = %v, want 5s then 10s, 10s", waits)
	}
}

func TestPollEndsOnDenialAndOnExpiryWithErrorsThePersonCanBeTold(t *testing.T) {
	for want, answer := range map[error]func(int) (int, any){
		ErrDenied:  func(int) (int, any) { return 400, map[string]string{"error": "access_denied"} },
		ErrExpired: func(int) (int, any) { return 400, map[string]string{"error": "expired_token"} },
	} {
		f := newFake(t)
		f.answer = answer
		var waits []time.Duration
		c := client(&waits)
		// Bounded, so a client that kept polling after an answer that ends the sign-in
		// fails in seconds and not at the test binary's timeout.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		code, _ := c.Start(ctx, f.URL, "x", "y")
		if _, err := c.Poll(ctx, f.URL, code); !errors.Is(err, want) {
			t.Errorf("err = %v, want %v", err, want)
		}
		cancel()
		if f.polls.Load() != 1 {
			t.Errorf("%v: polled %d times, want it to stop at once", want, f.polls.Load())
		}
	}
}

func TestPollGivesUpWhenTheCodeHasRunOutEvenIfTheServerStillSaysPending(t *testing.T) {
	f := newFake(t)
	f.answer = func(int) (int, any) { return pending() }
	var waits []time.Duration
	c := client(&waits)
	code, _ := c.Start(context.Background(), f.URL, "x", "y")
	code.ExpiresIn = time.Nanosecond
	time.Sleep(2 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := c.Poll(ctx, f.URL, code); !errors.Is(err, ErrExpired) {
		t.Fatalf("err = %v, want ErrExpired", err)
	}
	if f.polls.Load() != 0 {
		t.Errorf("asked the server %d times after the code had run out", f.polls.Load())
	}
}

func TestOneFailedRequestIsRetriedButAStringOfThemIsAnError(t *testing.T) {
	f := newFake(t)
	f.answer = func(n int) (int, any) {
		if n == 1 {
			return 502, map[string]string{"error": "bad gateway"}
		}
		return approved()
	}
	var waits []time.Duration
	c := client(&waits)
	code, _ := c.Start(context.Background(), f.URL, "x", "y")
	if _, err := c.Poll(context.Background(), f.URL, code); err != nil {
		t.Fatalf("one 502 ended the sign-in: %v", err)
	}

	g := newFake(t)
	g.answer = func(int) (int, any) { return 500, map[string]string{"error": "server_error"} }
	c2 := client(&waits)
	code2, _ := c2.Start(context.Background(), g.URL, "x", "y")
	if _, err := c2.Poll(context.Background(), g.URL, code2); err == nil || g.polls.Load() != failuresInARow {
		t.Fatalf("err = %v after %d polls, want an error after %d", err, g.polls.Load(), failuresInARow)
	}
}

func TestAnApprovalWithNoTokenIsAnErrorAndNotASignIn(t *testing.T) {
	f := newFake(t)
	f.answer = func(int) (int, any) { return 200, Result{ApprovedBy: "x"} }
	var waits []time.Duration
	c := client(&waits)
	code, _ := c.Start(context.Background(), f.URL, "x", "y")
	if _, err := c.Poll(context.Background(), f.URL, code); err == nil {
		t.Fatal("a 200 with no tokens was taken as a sign-in")
	}
}

func TestCancellingStopsThePollAtOnce(t *testing.T) {
	f := newFake(t)
	f.answer = func(int) (int, any) { return pending() }
	c := NewClient() // the real wait
	ctx, cancel := context.WithCancel(context.Background())
	code := Code{DeviceCode: "npd_secret", Interval: time.Hour, ExpiresIn: time.Hour}
	go func() { time.Sleep(20 * time.Millisecond); cancel() }()
	start := time.Now()
	if _, err := c.Poll(ctx, f.URL, code); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Errorf("took %v to stop", time.Since(start))
	}
}

func TestADeviceCodeIsNeverFollowedToAnotherHostByARedirect(t *testing.T) {
	var hit atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit.Store(true) }))
	defer other.Close()
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer redirector.Close()
	var waits []time.Duration
	c := client(&waits)
	_, _ = c.Start(context.Background(), redirector.URL, "x", "y")
	_, _ = c.Poll(context.Background(), redirector.URL, Code{DeviceCode: "npd_secret", Interval: time.Second, ExpiresIn: time.Minute})
	if hit.Load() {
		t.Fatal("a redirect carried the request, and the device code, to another host")
	}
}

func TestAServerThatStopsAnsweringEndsTheSignInAfterAFewTriesAndNotNever(t *testing.T) {
	f := newFake(t)
	f.answer = func(int) (int, any) { return pending() }
	var waits []time.Duration
	c := client(&waits)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	code, err := c.Start(ctx, f.URL, "x", "y")
	if err != nil {
		t.Fatal(err)
	}
	f.Close() // the server goes away after the code was made
	_, err = c.Poll(ctx, f.URL, code)
	if err == nil || ctx.Err() != nil {
		t.Fatalf("err = %v, ctx = %v: the client kept polling a server that is gone", err, ctx.Err())
	}
	if len(waits) != failuresInARow {
		t.Errorf("waited %d times, want %d tries before giving up", len(waits), failuresInARow)
	}
}
