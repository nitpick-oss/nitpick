// Package login signs a command line in to a nitpick server by the device authorization
// grant (RFC 8628) and keeps what it receives.
//
// The client never learns a password and never opens a port: it shows a code, the person
// approves it in a browser they are already signed in to, and the client polls until the
// server hands it tokens of its own. See internal/server/device for the other half.
package login

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Errors a sign-in ends in that the caller words for a person.
var (
	// ErrDenied means the approver refused the request.
	ErrDenied = errors.New("the request was denied")
	// ErrExpired means the code was not approved in time, or is no longer known.
	ErrExpired = errors.New("the code expired before it was approved")
	// ErrNotEnabled is how an older server, or one without the device component, answers:
	// the routes are not there, which is different from a refusal.
	ErrNotEnabled = errors.New("this server does not offer sign-in from the command line")
)

const (
	maxResponse    = 64 << 10
	failuresInARow = 5
	slowDownBy     = 5 * time.Second
)

// Client talks to one server's device routes.
type Client struct {
	// HTTP is the client used. It must not follow redirects: the device code would be
	// sent wherever a redirect pointed. NewClient sets that up.
	HTTP *http.Client
	// Wait sleeps between polls and returns early when ctx ends. Tests replace it.
	Wait func(ctx context.Context, d time.Duration) error
}

// NewClient returns a client with a timeout on every request and no redirects.
func NewClient() *Client {
	return &Client{
		HTTP: &http.Client{
			Timeout:       20 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		Wait: sleep,
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Code is what the server returned for a new request.
type Code struct {
	DeviceCode string
	UserCode   string
	// VerifyURL is where the person goes, with the code in it so they need not type it.
	VerifyURL string
	ExpiresIn time.Duration
	Interval  time.Duration
}

// Token is one credential a sign-in made. Secret is the only copy.
type Token struct {
	Component string     `json:"component"`
	Role      string     `json:"role"`
	Name      string     `json:"name"`
	Secret    string     `json:"secret"`
	ExpiresAt *time.Time `json:"expires_at"`
	// URL is where the token is used, when the server names one. Only the
	// investigation token carries it, because that service has its own address.
	URL string `json:"url,omitempty"`
}

// Result is a finished sign-in.
type Result struct {
	Tokens     []Token `json:"tokens"`
	ApprovedBy string  `json:"approved_by"`
}

// Token returns the token for a component, if the sign-in made one.
func (r Result) Token(component string) (Token, bool) {
	for _, t := range r.Tokens {
		if t.Component == component {
			return t, true
		}
	}
	return Token{}, false
}

type startResponse struct {
	DeviceCode string `json:"device_code"`
	UserCode   string `json:"user_code"`
	Path       string `json:"verification_path"`
	ExpiresIn  int    `json:"expires_in"`
	Interval   int    `json:"interval"`
}

type errorResponse struct {
	Error string `json:"error"`
}

func (c *Client) post(ctx context.Context, server, path string, body any, out any) (int, string, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return 0, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server+path, bytes.NewReader(raw))
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return 0, "", fmt.Errorf("reach %s: %w", server, urlError(err))
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return resp.StatusCode, "", fmt.Errorf("read the answer from %s: %w", server, err)
	}
	var e errorResponse
	_ = json.Unmarshal(data, &e)
	if resp.StatusCode == http.StatusOK && out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return resp.StatusCode, "", fmt.Errorf("%s answered with something that is not a sign-in: %w", server, err)
		}
	}
	return resp.StatusCode, e.Error, nil
}

// urlError drops the URL from a transport error: it names the server, which the caller
// already prints, and it must never carry anything else.
func urlError(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// Start asks the server for a code.
func (c *Client) Start(ctx context.Context, server, clientName, hostname string) (Code, error) {
	var out startResponse
	status, code, err := c.post(ctx, server, "/v1/device/code", map[string]string{"client_name": clientName, "hostname": hostname}, &out)
	if err != nil {
		return Code{}, err
	}
	switch {
	case status == http.StatusNotFound || status == http.StatusMethodNotAllowed:
		return Code{}, ErrNotEnabled
	case status == http.StatusServiceUnavailable:
		return Code{}, errors.New("the server has too many sign-ins waiting; try again in a few minutes")
	case status != http.StatusOK:
		return Code{}, fmt.Errorf("the server refused the request (%d %s)", status, code)
	}
	// The path is joined to the address the person typed and not taken as an address of
	// its own, so a server cannot send them to a page on another host.
	if !strings.HasPrefix(out.Path, "/ui/") || out.DeviceCode == "" || out.UserCode == "" {
		return Code{}, errors.New("the server's answer is not a device sign-in")
	}
	interval := time.Duration(out.Interval) * time.Second
	if interval <= 0 {
		interval = 5 * time.Second
	}
	return Code{
		DeviceCode: out.DeviceCode,
		UserCode:   out.UserCode,
		VerifyURL:  server + out.Path + "?code=" + url.QueryEscape(out.UserCode),
		ExpiresIn:  time.Duration(out.ExpiresIn) * time.Second,
		Interval:   interval,
	}, nil
}

// Poll waits for the approval and returns the tokens. It honours the interval the
// server set and grows it when told to slow down, and it gives up when the code has
// expired, the person denied it, or ctx ends. A run of failures to reach the server is
// an error, but one dropped request is not: the person is mid-way through a browser.
func (c *Client) Poll(ctx context.Context, server string, code Code) (Result, error) {
	interval := code.Interval
	deadline := time.Now().Add(code.ExpiresIn)
	if code.ExpiresIn <= 0 {
		deadline = time.Now().Add(15 * time.Minute)
	}
	failures := 0
	for {
		if err := c.Wait(ctx, interval); err != nil {
			return Result{}, err
		}
		if time.Now().After(deadline) {
			return Result{}, ErrExpired
		}
		var out Result
		status, errCode, err := c.post(ctx, server, "/v1/device/token", map[string]string{"device_code": code.DeviceCode}, &out)
		if err != nil {
			if ctx.Err() != nil {
				return Result{}, ctx.Err()
			}
			if failures++; failures >= failuresInARow {
				return Result{}, err
			}
			continue
		}
		switch {
		case status == http.StatusOK:
			if len(out.Tokens) == 0 {
				return Result{}, errors.New("the server approved the sign-in but sent no token")
			}
			return out, nil
		case errCode == "authorization_pending":
			failures = 0
		case errCode == "slow_down":
			failures = 0
			interval += slowDownBy
		case errCode == "access_denied":
			return Result{}, ErrDenied
		case errCode == "expired_token":
			return Result{}, ErrExpired
		case status >= 500:
			if failures++; failures >= failuresInARow {
				return Result{}, fmt.Errorf("the server could not finish the sign-in (%d)", status)
			}
		default:
			return Result{}, fmt.Errorf("the server refused the sign-in (%d %s)", status, errCode)
		}
	}
}
