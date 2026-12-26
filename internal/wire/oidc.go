package wire

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// GitHubOIDCToken returns a source for GitHub Actions identity tokens minted
// for audience. It fails, rather than falling back to nothing, when the job
// was not granted id-token: write, because a missing token silently sent as an
// empty bearer reads as "the server refused me".
func GitHubOIDCToken(audience string) func(context.Context) (string, error) {
	return githubOIDCToken(audience, nil)
}

func githubOIDCToken(audience string, testClient *http.Client) func(context.Context) (string, error) {
	client := http.Client{Timeout: 10 * time.Second}
	if testClient != nil {
		client = *testClient
	}
	client.CheckRedirect = refuseRedirect
	return func(ctx context.Context) (string, error) {
		base, bearer := os.Getenv("ACTIONS_ID_TOKEN_REQUEST_URL"), os.Getenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN")
		if base == "" || bearer == "" {
			return "", errors.New("no GitHub OIDC token is available: the job needs permissions: id-token: write")
		}
		u, err := url.Parse(base)
		if err != nil {
			return "", fmt.Errorf("parse the token request URL: %w", err)
		}
		if !validOIDCTokenURL(u, testClient != nil) {
			return "", errors.New("the token request needs an HTTPS URL with a host")
		}
		q := u.Query()
		q.Set("audience", audience)
		u.RawQuery = q.Encode()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return "", err
		}
		req.Header.Set("Authorization", "Bearer "+bearer)
		resp, err := client.Do(req)
		if err != nil {
			return "", fmt.Errorf("request an identity token: %w", err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			return "", fmt.Errorf("request an identity token: %s", resp.Status)
		}
		var out struct {
			Value string `json:"value"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil || out.Value == "" {
			return "", errors.New("the identity token response held no token")
		}
		return out.Value, nil
	}
}

func validOIDCTokenURL(u *url.URL, testClient bool) bool {
	host := u.Hostname()
	if host == "" {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	if u.Scheme != "http" {
		return false
	}
	return testClient || strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback()
}

// CachedGitHubOIDCToken returns a GitHub Actions identity token source that
// reuses a minted JWT across concurrent requests and refreshes it ahead of
// expiry, avoiding repeated token requests during multi-call reviews.
func CachedGitHubOIDCToken(audience string) func(context.Context) (string, error) {
	return CachedTokenSource(GitHubOIDCToken(audience), time.Now)
}

const (
	oidcMaxCacheTTL     = 2 * time.Minute
	oidcRefreshLeadTime = time.Minute
)

// CachedTokenSource wraps source so concurrent callers share a short-lived JWT
// and automatically mint a fresh one before it expires. Waiters honor their own
// context cancellation while another goroutine refreshes, and errors or empty
// tokens are never cached.
func CachedTokenSource(source func(context.Context) (string, error), now func() time.Time) func(context.Context) (string, error) {
	if now == nil {
		now = time.Now
	}
	var (
		mu       sync.Mutex
		token    string
		expires  time.Time
		inflight chan struct{}
		lastErr  error
	)
	return func(ctx context.Context) (string, error) {
		for {
			mu.Lock()
			if token != "" && now().Before(expires) {
				tok := token
				mu.Unlock()
				return tok, nil
			}
			if ch := inflight; ch != nil {
				mu.Unlock()
				select {
				case <-ch:
					mu.Lock()
					tok, exp, err := token, expires, lastErr
					mu.Unlock()
					if tok != "" && now().Before(exp) {
						return tok, nil
					}
					if err != nil {
						return "", err
					}
					continue
				case <-ctx.Done():
					return "", ctx.Err()
				}
			}
			ch := make(chan struct{})
			inflight = ch
			mu.Unlock()

			fresh, err := source(ctx)
			if err == nil && fresh == "" {
				err = errors.New("the identity token source returned an empty token")
			}

			mu.Lock()
			switch {
			case err == nil:
				token = fresh
				expires = cacheUntil(fresh, now())
				lastErr = nil
			case ctx.Err() == nil:
				// Propagate server errors to waiting callers, but do not blame
				// waiters when only the leader cancelled its own context.
				lastErr = err
			default:
				lastErr = nil
			}
			inflight = nil
			close(ch)
			mu.Unlock()

			if err != nil {
				return "", err
			}
			return fresh, nil
		}
	}
}

// cacheUntil picks a conservative refresh time from a JWT's exp claim so a
// cached token is refreshed before the server can treat it as expired.
func cacheUntil(jwtToken string, now time.Time) time.Time {
	fallback := now.Add(time.Minute)
	exp, ok := parseJWTExp(jwtToken)
	if !ok {
		return fallback
	}
	remaining := exp.Sub(now)
	if remaining <= 0 {
		return now
	}
	if remaining <= oidcRefreshLeadTime {
		return now.Add(remaining / 2)
	}
	until := exp.Add(-oidcRefreshLeadTime)
	if capTime := now.Add(oidcMaxCacheTTL); until.After(capTime) {
		return capTime
	}
	return until
}

func parseJWTExp(raw string) (time.Time, bool) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return time.Time{}, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}, false
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil || claims.Exp <= 0 {
		return time.Time{}, false
	}
	return time.Unix(claims.Exp, 0), true
}
