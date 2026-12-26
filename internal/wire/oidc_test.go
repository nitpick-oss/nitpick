package wire

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func fakeJWTWithExp(t *testing.T, exp time.Time) string {
	t.Helper()
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256"}`))
	body, err := json.Marshal(map[string]int64{"exp": exp.Unix()})
	if err != nil {
		t.Fatal(err)
	}
	return hdr + "." + base64.RawURLEncoding.EncodeToString(body) + ".sig"
}

func TestGitHubOIDCTokenRefusesMissingActionsEnvironment(t *testing.T) {
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_URL", "")
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN", "")
	_, err := GitHubOIDCToken("np.example.com")(context.Background())
	if err == nil || !strings.Contains(err.Error(), "id-token: write") {
		t.Fatalf("err = %v, want id-token: write hint", err)
	}
}

func TestGitHubOIDCTokenMintsForRequestedAudience(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer req-secret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if got := r.URL.Query().Get("audience"); got != "np.example.com" {
			http.Error(w, "bad audience: "+got, http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"value": "minted.jwt.value"})
	}))
	t.Cleanup(srv.Close)

	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_URL", srv.URL+"?api-version=2")
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN", "req-secret")

	tok, err := GitHubOIDCToken("np.example.com")(context.Background())
	if err != nil {
		t.Fatalf("GitHubOIDCToken: %v", err)
	}
	if tok != "minted.jwt.value" {
		t.Fatalf("tok = %q, want minted.jwt.value", tok)
	}
}

func TestTheTokenRequestRefusesPlainHTTPAndRedirects(t *testing.T) {
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN", "fixture")
	for _, endpoint := range []string{"http://issuer.invalid/token", "https://:443/token"} {
		t.Run(endpoint, func(t *testing.T) {
			t.Setenv("ACTIONS_ID_TOKEN_REQUEST_URL", endpoint)
			ctx, cancel := context.WithCancel(t.Context())
			cancel() // A validation failure must occur before any network request.
			if token, err := GitHubOIDCToken("audience")(ctx); token != "" || err == nil || !strings.Contains(err.Error(), "HTTPS URL with a host") {
				t.Errorf("token = %q, err = %v; want an HTTPS URL validation error", token, err)
			}
		})
	}

	var initial, redirected atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/next" {
			redirected.Add(1)
			w.WriteHeader(http.StatusTeapot)
			return
		}
		initial.Add(1)
		http.Redirect(w, r, "/next", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_URL", srv.URL)
	if token, err := GitHubOIDCToken("audience")(t.Context()); token != "" || err == nil || !strings.Contains(err.Error(), "307") {
		t.Errorf("token = %q, err = %v; want no token and the original 307", token, err)
	}
	if got := initial.Load(); got != 1 {
		t.Errorf("initial requests = %d, want 1", got)
	}
	if got := redirected.Load(); got != 0 {
		t.Errorf("redirected requests = %d, want 0", got)
	}
}

func TestInjectedTokenClientKeepsItsRedirectPolicy(t *testing.T) {
	var redirected atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/next" {
			redirected.Add(1)
			w.WriteHeader(http.StatusTeapot)
			return
		}
		http.Redirect(w, r, "/next", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_URL", srv.URL)
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN", "fixture")
	client := srv.Client()
	originalPolicy := errors.New("fixture redirect policy")
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return originalPolicy }
	if token, err := githubOIDCToken("audience", client)(t.Context()); token != "" || err == nil || !strings.Contains(err.Error(), "307") {
		t.Errorf("token = %q, err = %v; want no token and the original 307", token, err)
	}
	if got := redirected.Load(); got != 0 {
		t.Errorf("redirected requests = %d, want 0", got)
	}
	if client.CheckRedirect == nil || !errors.Is(client.CheckRedirect(nil, nil), originalPolicy) {
		t.Error("the supplied client lost its redirect policy")
	}
}

func TestCachedTokenSourceReusesTokenAndRefreshesBeforeExpiry(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	var calls atomic.Int32
	src := CachedTokenSource(func(context.Context) (string, error) {
		n := calls.Add(1)
		return fmt.Sprintf("%s-%d", fakeJWTWithExp(t, clock().Add(5*time.Minute)), n), nil
	}, clock)

	// Concurrent callers share one mint call while the token is fresh.
	var wg sync.WaitGroup
	results := make([]string, 8)
	for i := range results {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			tok, err := src(context.Background())
			if err != nil {
				t.Errorf("call %d: %v", idx, err)
				return
			}
			results[idx] = tok
		}(i)
	}
	wg.Wait()
	if got := calls.Load(); got != 1 {
		t.Fatalf("mint calls = %d, want 1", got)
	}
	for i := 1; i < len(results); i++ {
		if results[i] != results[0] {
			t.Fatalf("concurrent calls saw distinct tokens: %q vs %q", results[0], results[i])
		}
	}

	// Advancing past the 2-minute cache cap forces a refresh.
	advance(2*time.Minute + time.Second)
	refreshed, err := src(context.Background())
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if refreshed == results[0] || calls.Load() != 2 {
		t.Fatalf("expected refreshed token (calls=%d)", calls.Load())
	}
}

func TestCachedTokenSourceDoesNotCacheErrors(t *testing.T) {
	var calls atomic.Int32
	src := CachedTokenSource(func(context.Context) (string, error) {
		if calls.Add(1) == 1 {
			return "", errors.New("temporary mint error")
		}
		return fakeJWTWithExp(t, time.Now().Add(5*time.Minute)), nil
	}, time.Now)

	if _, err := src(context.Background()); err == nil {
		t.Fatal("first call succeeded, want error")
	}
	if tok, err := src(context.Background()); err != nil || tok == "" {
		t.Fatalf("second call after transient error = (%q, %v), want fresh token", tok, err)
	}
}

func TestCachedTokenSourceWaiterHonorsContextCancellation(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })

	src := CachedTokenSource(func(context.Context) (string, error) {
		close(started)
		<-release
		return fakeJWTWithExp(t, time.Now().Add(5*time.Minute)), nil
	}, time.Now)

	done := make(chan error, 1)
	go func() {
		_, err := src(context.Background())
		done <- err
	}()
	<-started

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := src(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cancelled waiter err = %v, want context.DeadlineExceeded", err)
	}
}
