package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nitpick-oss/nitpick/internal/database"
	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
	"github.com/nitpick-oss/nitpick/internal/server"
	"github.com/nitpick-oss/nitpick/internal/server/access"
	"github.com/nitpick-oss/nitpick/internal/server/auth"
	"github.com/nitpick-oss/nitpick/internal/server/device"
	"github.com/nitpick-oss/nitpick/internal/server/gateway/seal"
	"github.com/nitpick-oss/nitpick/internal/server/notify"
)

func TestUsageOutputNeverContainsTheDatabasePassword(t *testing.T) {
	const password = "hunter2-database-password"
	t.Setenv("NITPICK_DATABASE_URL", "postgres://nitpick:"+password+"@db.example.com/nitpick")
	for _, command := range [][]string{nil, {"rotate-gateway-key"}, {"import"}, {"invite"}} {
		for _, args := range [][]string{{"-h"}, {"-no-such-flag"}, {"-database-url"}} {
			var out, errOut bytes.Buffer
			full := append(append([]string{}, command...), args...)
			run(full, strings.NewReader(""), &out, &errOut)
			if !strings.Contains(errOut.String(), "-database-url") {
				t.Fatalf("%v printed no usage: %q", full, errOut.String())
			}
			if strings.Contains(out.String()+errOut.String(), password) {
				t.Errorf("%v prints the database password", full)
			}
		}
	}
}

func TestTheDatabaseURLIsStillReadFromTheEnvironmentWhenNoFlagGivesOne(t *testing.T) {
	t.Setenv("NITPICK_DATABASE_URL", "postgres://from-env/x")
	for want, args := range map[string][]string{"postgres://from-env/x": nil, "postgres://from-flag/x": {"-database-url", "postgres://from-flag/x"}} {
		o, fs, _ := parseFlags(args, io.Discard)
		if err := fs.Parse(args); err != nil {
			t.Fatal(err)
		}
		if err := o.finish(); err != nil || o.databaseURL != want {
			t.Errorf("%v: database URL %q, %v, want %q", args, o.databaseURL, err, want)
		}
	}
	// The other commands read it too: each gets as far as refusing the scheme in the variable.
	t.Setenv("NITPICK_DATABASE_URL", "nonsense://x")
	for _, args := range [][]string{{"import", "-data-dir", t.TempDir()}, {"invite", "-role", "admin"}} {
		var out, errOut bytes.Buffer
		if code := run(args, strings.NewReader(""), &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "nonsense") {
			t.Errorf("%v = %d %q, want it to have tried the URL in the variable", args, code, errOut.String())
		}
	}
}

func TestAMalformedTokenFlagDoesNotEchoItsSecret(t *testing.T) {
	secret := "test-" + strings.Repeat("ab", 16)
	for flagName, values := range map[string][]string{
		"-token":          {secret, "ci:" + secret, "ci:" + secret + ":read", "ci:read:sha256:" + secret},
		"-insights-token": {secret, "ci:" + secret, "ci:" + secret + ":read", "ci:read:sha256:" + secret},
		"-scim-token":     {secret, "okta:sha256:" + secret, ":" + secret, "okta:" + secret[:12]},
	} {
		env := map[string]string{"-token": "NITPICK_NOTARY_TOKENS", "-insights-token": "NITPICK_INSIGHTS_TOKENS", "-scim-token": "NITPICK_SCIM_TOKENS"}[flagName]
		for _, v := range values {
			var out, errOut bytes.Buffer
			if code := run([]string{flagName, v}, strings.NewReader(""), &out, &errOut); code != 2 || !strings.Contains(errOut.String(), flagName+" number 1") {
				t.Errorf("%s with a malformed value = %d %q, want 2 and the flag named", flagName, code, errOut.String())
			}
			t.Setenv(env, v)
			if code := run(nil, strings.NewReader(""), &out, &errOut); code != 2 || !strings.Contains(errOut.String(), env+": entry 1") {
				t.Errorf("%s with a malformed value = %d %q", env, code, errOut.String())
			}
			t.Setenv(env, "")
			if strings.Contains(out.String()+errOut.String(), secret[:12]) {
				t.Errorf("%s repeats the secret in %q", flagName, errOut.String())
			}
		}
	}
	// A good one still arrives.
	o, fs, _ := parseFlags(nil, io.Discard)
	if err := fs.Parse([]string{"-token", "ci:read:x", "-token", "cd:read:y", "-insights-token", "ci:write:z", "-scim-token", "okta:" + scimSecret}); err != nil {
		t.Fatal(err)
	}
	if err := o.finish(); err != nil || len(o.tokens) != 2 || len(o.insightsTokens) != 1 || len(o.scimTokens) != 1 {
		t.Errorf("tokens = %d, %d, %d, %v", len(o.tokens), len(o.insightsTokens), len(o.scimTokens), err)
	}
}

func TestRotateGatewayKeyResealsWebhookSecrets(t *testing.T) {
	ctx := context.Background()
	keys := t.TempDir()
	oldPath, oldKey := newKeyFile(t, keys, "old")
	newPath, newKey := newKeyFile(t, keys, "new")
	dbURL := databasetest.URL(t)
	oldSealer, _ := seal.New(oldKey)
	seedProvider(t, dbURL, oldSealer, "p1")
	db, err := database.Open(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.Migrate(ctx, notify.Models()...); err != nil {
		t.Fatal(err)
	}
	if _, err := notify.NewStore(db, oldSealer).CreateTarget(ctx, notify.TargetInput{Name: "ops-hook", URL: "https://hooks.example.com/x",
		Secret: "a-signing-secret-of-some-length", Events: []string{notify.EventReviewHighRisk}}, "root"); err != nil {
		t.Fatal(err)
	}
	yaml := func(extra string) string {
		return gatewayOptions(t, "components: [notary, access, gateway]\n"+gatewayAuth+"gateway:\n  master_key_file: "+newPath+"\n"+extra).config
	}
	start := func(config string) string {
		t.Helper()
		var logs bytes.Buffer
		_, closeStore, err := build(ctx, &options{addr: "x", databaseURL: dbURL, config: config}, newBufferLogger(&logs))
		if err != nil {
			t.Fatal(err)
		}
		closeStore()
		return logs.String()
	}

	var out, errOut bytes.Buffer
	code := run([]string{"rotate-gateway-key", "-config", yaml("  previous_key_files: [" + oldPath + "]\n"), "-database-url", dbURL}, strings.NewReader(""), &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), "1 provider keys are now sealed under key "+newKey.ID()) ||
		!strings.Contains(out.String(), "1 webhook signing secrets are now sealed under key "+newKey.ID()) {
		t.Fatalf("rotate = %d, out %q, err %q", code, out.String(), errOut.String())
	}
	newSealer, _ := seal.New(newKey)
	if lost, err := notify.NewStore(db, newSealer).Unreadable(ctx, newSealer); err != nil || len(lost) != 0 {
		t.Errorf("the new key alone cannot read %v, %v", lost, err)
	}
	if logs := start(yaml("")); strings.Contains(logs, "ops-hook") {
		t.Errorf("a server with the new key alone complains of a target: %s", logs)
	}

	// A secret no key file opens is named at start-up, and does not keep the server from starting.
	if _, err := notify.NewStore(db, oldSealer).CreateTarget(ctx, notify.TargetInput{Name: "left-behind", URL: "https://hooks.example.com/y",
		Secret: "a-signing-secret-of-some-length", Events: []string{notify.EventReviewHighRisk}}, "root"); err != nil {
		t.Fatal(err)
	}
	if logs := start(yaml("")); !strings.Contains(logs, "left-behind") || !strings.Contains(logs, oldKey.ID()) || !strings.Contains(logs, "previous_key_files") {
		t.Errorf("nothing said which target's secret cannot be opened: %s", logs)
	}
	errOut.Reset()
	if code := run([]string{"rotate-gateway-key", "-config", yaml(""), "-database-url", dbURL}, strings.NewReader(""), &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "left-behind") {
		t.Errorf("a rotation that leaves a secret behind = %d %q, want a failure that names it", code, errOut.String())
	}
}

// closing notes whether the HTTP server still answered when it was closed.
type closing struct {
	addr      string
	calls     atomic.Int32
	listening atomic.Bool
	bounded   atomic.Bool
}

func (c *closing) Close(ctx context.Context) error {
	c.calls.Add(1)
	if conn, err := net.DialTimeout("tcp", c.addr, time.Second); err == nil {
		_ = conn.Close()
		c.listening.Store(true)
	}
	_, ok := ctx.Deadline()
	c.bounded.Store(ok)
	return nil
}

func TestShutdownClosesTheServersBackgroundWorkAfterItsRequestsHaveEnded(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	app := &closing{addr: addr}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- serveUntil(ctx, newServer(addr, http.NotFoundHandler(), defaultLimits), app, quiet) }()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if resp, err := http.Get("http://" + addr); err == nil {
			_ = resp.Body.Close()
			break
		} else if time.Now().After(deadline) {
			t.Fatal(err)
		}
	}
	if app.calls.Load() != 0 {
		t.Fatal("closed while it was serving")
	}
	cancel()
	if err := <-served; err != nil {
		t.Fatalf("a shutdown that was asked for = %v", err)
	}
	if app.calls.Load() != 1 || app.listening.Load() || !app.bounded.Load() {
		t.Errorf("closed %d times, listening %v, with a deadline %v: want once, after the listener, with one", app.calls.Load(), app.listening.Load(), app.bounded.Load())
	}
	// A listener that fails is an error, and what it started is closed all the same.
	if err := serveUntil(context.Background(), newServer("256.0.0.1:1", http.NotFoundHandler(), defaultLimits), app, quiet); err == nil || app.calls.Load() != 2 {
		t.Errorf("a listener that cannot start = %v, closed %d times", err, app.calls.Load())
	}
}

func TestTheProxySettingReachesTheServersOwnLimits(t *testing.T) {
	for setting, want := range map[string]bool{"": false, "  trust_forwarded_for: true\n": true} {
		o := gatewayOptions(t, "components: [notary]\nauth:\n"+setting+"  password:\n    users_file: USERS\n")
		o.databaseURL = databasetest.URL(t)
		sc, closeStore, err := assemble(context.Background(), o, quiet)
		if err != nil {
			t.Fatal(err)
		}
		closeStore()
		if sc.TrustForwardedFor != want {
			t.Errorf("with %q TrustForwardedFor = %v, want %v", setting, sc.TrustForwardedFor, want)
		}
	}
}

// localSite is a server with local accounts, and what a test needs to act on it from outside.
type localSite struct {
	ts    *httptest.Server
	dbURL string
	acc   *access.Store
}

func newLocalSite(t *testing.T, components, extra string) *localSite {
	t.Helper()
	hash, err := auth.HashPassword("breakglass-admin-password")
	if err != nil {
		t.Fatal(err)
	}
	file := writeFile(t, t.TempDir(), "users", "breakglass:"+hash+"\n", 0o600)
	admin := ""
	if strings.Contains(components, "access") {
		admin = "  - {role: admin, provider: password, user: breakglass}\n"
	}
	config := writeFile(t, t.TempDir(), "server.yaml", "public_url: https://np.example.com\ncomponents: ["+components+"]\nauth:\n  trust_forwarded_for: true\n  password:\n    users_file: "+file+
		"\n    database: true\nroles:\n"+admin+"  - {role: insights, provider: password, user: waiting}\n"+extra, 0o600)
	s := &localSite{dbURL: databasetest.URL(t)}
	sc, closeStore, err := assemble(context.Background(), &options{databaseURL: s.dbURL, config: config}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeStore)
	sc.Assets = fstest.MapFS{
		"manifest.json":         {Data: []byte(`{"app.css":"app.0123456789ab.css","app.js":"app.0123456789ab.js","theme.js":"theme.0123456789ab.js"}`)},
		"app.0123456789ab.css":  {Data: []byte("x")},
		"app.0123456789ab.js":   {Data: []byte("x")},
		"theme.0123456789ab.js": {Data: []byte("x")},
	}
	h, err := newServerFrom(sc)
	if err != nil {
		t.Fatal(err)
	}
	s.ts = httptest.NewTLSServer(h)
	t.Cleanup(s.ts.Close)
	s.acc = sc.Rules.(*access.Store)
	return s
}

// join redeems a new invite as username and returns the browser that did, and the answer's status.
func (s *localSite) join(t *testing.T, username string, invite ...string) (*http.Client, int) {
	t.Helper()
	var out, errOut bytes.Buffer
	if code := runInvite(context.Background(), append([]string{"-database-url", s.dbURL, "-role", "insights", "-public-url", s.ts.URL}, invite...), &out, &errOut); code != 0 {
		t.Fatalf("invite = %d %s", code, errOut.String())
	}
	link := strings.TrimSpace(out.String())
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Transport: s.ts.Client().Transport, Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Get(link)
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	form := url.Values{"username": {username}, "password": {"a-long-enough-password"}, "confirm_password": {"a-long-enough-password"},
		"csrf_token": {extractFormInput(t, string(page), "csrf_token")}}
	req, _ := http.NewRequest(http.MethodPost, link, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", s.ts.URL)
	resp, err = c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return c, resp.StatusCode
}

func TestAnInviteeMayNotTakeANameARoleRuleIsWaitingFor(t *testing.T) {
	// Without the access component, which makes the same check when it is on.
	s := newLocalSite(t, "insights", "")
	if _, code := s.join(t, "Waiting"); code == http.StatusSeeOther {
		t.Error("an invitee took a name the role rules already grant a role to")
	}
	if _, code := s.join(t, "someone-else"); code != http.StatusSeeOther {
		t.Errorf("an ordinary name = %d, want it accepted", code)
	}
}

func TestATokenStopsWorkingWhenItsOwnerIsDisabled(t *testing.T) {
	ctx := context.Background()
	s := newLocalSite(t, "insights, access", "")
	if _, code := s.join(t, "ana"); code != http.StatusSeeOther {
		t.Fatalf("join = %d", code)
	}
	_, secret, err := s.acc.CreateToken(ctx, access.NewTokenRequest{Component: "insights", Name: "laptop", Role: "write", OwnerProvider: "password", OwnerSubject: "ana"}, "test")
	if err != nil {
		t.Fatal(err)
	}
	works := func() bool {
		t.Helper()
		_, ok, err := s.acc.LookupToken(ctx, "insights", sha256.Sum256([]byte(secret)))
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !works() {
		t.Fatal("the token of an active person is refused")
	}
	s.disable(t, "ana")
	if works() {
		t.Error("the token of a disabled person still works")
	}
}

func (s *localSite) disable(t *testing.T, username string) {
	t.Helper()
	db, err := database.Open(context.Background(), s.dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.Exec("UPDATE local_users SET active = ? WHERE username_key = ?", false, username).Error; err != nil {
		t.Fatal(err)
	}
}

func TestTheDeviceSignInAsksTheDirectoryAndReadsTheProxysAddress(t *testing.T) {
	s := newLocalSite(t, "insights, access, device", "")
	ana, code := s.join(t, "ana")
	if code != http.StatusSeeOther {
		t.Fatalf("join = %d", code)
	}
	send := func(c *http.Client, path, body string, header map[string]string) (int, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, s.ts.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", s.ts.URL)
		for k, v := range header {
			req.Header.Set(k, v)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	anon := &http.Client{Transport: s.ts.Client().Transport}
	var started map[string]any
	for i := range device.MaxPerAddress + 1 {
		code, out := send(anon, "/v1/device/code", "{}", map[string]string{"X-Forwarded-For": fmt.Sprintf("203.0.113.%d", i)})
		if code != http.StatusOK {
			t.Fatalf("client %d behind the proxy = %d %v: its neighbours used up its share", i, code, out)
		}
		started = out
	}

	resp, err := ana.Get(s.ts.URL + "/ui/")
	if err != nil {
		t.Fatal(err)
	}
	shell, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	const meta = `<meta name="nitpick-session" content="`
	_, after, _ := strings.Cut(string(shell), meta)
	raw, _, _ := strings.Cut(after, `"`)
	var info server.SessionInfo
	if err := json.Unmarshal([]byte(html.UnescapeString(raw)), &info); err != nil {
		t.Fatal(err)
	}
	if code, out := send(ana, "/v1/device/decision", fmt.Sprintf(`{"user_code":%q,"approve":true}`, started["user_code"]), map[string]string{server.CSRFHeader: info.CSRF}); code != http.StatusOK {
		t.Fatalf("approve = %d %v", code, out)
	}
	s.disable(t, "ana")
	if code, out := send(anon, "/v1/device/token", fmt.Sprintf(`{"device_code":%q}`, started["device_code"]), nil); code != http.StatusBadRequest || out["error"] != "access_denied" {
		t.Errorf("a grant of someone disabled since = %d %v, want access_denied", code, out)
	}
}

func TestTheIdPVouchesOnlyForAnAddressAnAdministratorGave(t *testing.T) {
	key, hash := idpFiles(t)
	s := newLocalSite(t, "insights, access, idp", idpBlock(key, hash, "  email_domain: example.com\n"))
	authorize := func(c *http.Client) url.Values {
		t.Helper()
		resp, err := c.Get(s.ts.URL + "/ui/oauth/authorize?response_type=code&client_id=investigation&redirect_uri=https%3A%2F%2Fnp.example.com%2Finvestigation%2Fcb&scope=openid+email&code_challenge=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa&code_challenge_method=S256&state=s")
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		to, err := url.Parse(resp.Header.Get("Location"))
		if err != nil || !strings.HasPrefix(to.Path, "/investigation/cb") {
			t.Fatalf("authorize = %d to %q", resp.StatusCode, resp.Header.Get("Location"))
		}
		return to.Query()
	}
	given, code := s.join(t, "ana", "-email", "ana@example.com")
	if code != http.StatusSeeOther {
		t.Fatalf("join = %d", code)
	}
	if q := authorize(given); q.Get("code") == "" {
		t.Errorf("an address the administrator put on the invite: %v, want a code", q)
	}
	typed, code := s.join(t, "ceo@example.com")
	if code != http.StatusSeeOther {
		t.Fatalf("join = %d", code)
	}
	if q := authorize(typed); q.Get("error") != "access_denied" || q.Get("code") != "" {
		t.Errorf("an address the person typed as their user name: %v, want access_denied", q)
	}
}
