package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nitpick-oss/nitpick/internal/database"
	"github.com/nitpick-oss/nitpick/internal/server"
	"github.com/nitpick-oss/nitpick/internal/server/auth"
	"github.com/nitpick-oss/nitpick/internal/server/settings"
)

func raw(s string) json.RawMessage { return json.RawMessage(s) }

// fakeIssuer answers OpenID Connect discovery, which is all start-up needs of an
// issuer: the server builds the provider then, and never calls the issuer again
// until a person signs in.
func fakeIssuer(t *testing.T) *httptest.Server {
	t.Helper()
	var ts *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": ts.URL, "authorization_endpoint": ts.URL + "/authorize", "token_endpoint": ts.URL + "/token",
			"jwks_uri": ts.URL + "/jwks", "id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	ts = httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

// seed writes settings into the database a server will start on. The policy is the
// one the writer has, so a test can write what the server's own policy refuses and
// show that start-up refuses it.
func seed(t *testing.T, o *options, pol settings.Policy, values map[string]json.RawMessage) {
	t.Helper()
	ctx := context.Background()
	db, err := database.Open(ctx, o.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.Migrate(ctx, server.Models()...); err != nil {
		t.Fatal(err)
	}
	store := settings.New(db, settings.Specs(), pol)
	for k, v := range values {
		if err := store.Set(ctx, k, v, "test"); err != nil {
			t.Fatalf("seed %s: %v", k, err)
		}
	}
}

// withSecrets gives the options a secrets directory and returns it.
func withSecrets(t *testing.T, o *options) string {
	t.Helper()
	dir := t.TempDir()
	o.secretsDir = dir
	return dir
}

func policyFor(o *options) settings.Policy {
	p := settings.DefaultPolicy()
	p.SecretDir = o.secretsDir
	return p
}

type logged struct{ strings.Builder }

func (l *logged) logger() *slog.Logger { return slog.New(slog.NewTextHandler(&l.Builder, nil)) }

func serve(t *testing.T, o *options, log *slog.Logger) *httptest.Server {
	t.Helper()
	h, closeStore, err := build(context.Background(), o, log)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	t.Cleanup(closeStore)
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	return ts
}

// reply is a response whose body has been read and closed.
type reply struct {
	code    int
	body    string
	header  http.Header
	cookies []*http.Cookie
}

func page(t *testing.T, ts *httptest.Server, path string) reply {
	t.Helper()
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := noFollow.Get(ts.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return reply{code: resp.StatusCode, body: string(b), header: resp.Header, cookies: resp.Cookies()}
}

// signIn signs alice in by password and returns the session cookie the server set.
// The cookies are carried by hand: the jar would hold back a Secure cookie from
// a plain-HTTP test server.
func signIn(t *testing.T, ts *httptest.Server, password string) *http.Cookie {
	t.Helper()
	first := page(t, ts, "/auth/login")
	m := regexp.MustCompile(`name="csrf_token" value="([^"]+)"`).FindStringSubmatch(first.body)
	if m == nil {
		t.Fatalf("the sign-in page has no CSRF token:\n%s", first.body)
	}
	form := url.Values{"username": {"alice"}, "password": {password}, "csrf_token": {m[1]}, "next": {"/ui/"}}
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/auth/password/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range first.cookies {
		req.AddCookie(c)
	}
	post, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = post.Body.Close()
	if post.StatusCode != http.StatusSeeOther {
		t.Fatalf("sign-in = %d, want 303", post.StatusCode)
	}
	for _, c := range post.Cookies() {
		if c.Name == server.SessionCookie {
			return c
		}
	}
	t.Fatal("the sign-in set no session cookie")
	return nil
}

// passwordConfig is a file with the password provider and one user, alice, whose
// password is "pw".
func passwordConfig(t *testing.T, extra string) string {
	t.Helper()
	hash, err := auth.HashPassword("pw")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	users := writeFile(t, dir, "users", "alice:"+hash+"\n", 0o600)
	return writeFile(t, dir, "server.yaml",
		"auth:\n  password: {users_file: "+users+"}\n"+extra+"roles:\n  - {role: authoritative, provider: password, user: alice}\n", 0o600)
}

// The absolute session limit is the cookie's lifetime, so a signed-in browser shows
// which layer set it.
func TestTheSessionLimitComesFromTheFileThenTheDatabaseThenTheDefault(t *testing.T) {
	for name, tc := range map[string]struct {
		file string
		db   map[string]json.RawMessage
		want int
	}{
		"nothing sets it":           {"", nil, 12 * 3600},
		"only the database":         {"", map[string]json.RawMessage{settings.KeySessionAbsolute: raw(`"2h"`)}, 2 * 3600},
		"only the file":             {"session: {absolute: 3h}\n", nil, 3 * 3600},
		"the file and the database": {"session: {absolute: 1h}\n", map[string]json.RawMessage{settings.KeySessionAbsolute: raw(`"2h"`)}, 3600},
		"the file names the other":  {"session: {idle: 5m}\n", map[string]json.RawMessage{settings.KeySessionAbsolute: raw(`"2h"`)}, 2 * 3600},
	} {
		o := opts(t)
		o.config = passwordConfig(t, tc.file)
		seed(t, o, policyFor(o), tc.db)
		c := signIn(t, serve(t, o, quiet), "pw")
		if c.MaxAge != tc.want {
			t.Errorf("%s: the session lasts %ds, want %ds", name, c.MaxAge, tc.want)
		}
	}
}

func TestTheSessionLimitsReadFromTheSettingsAndTheDefaultsAreTheServersOwn(t *testing.T) {
	empty, err := settings.Resolve(settings.Specs(), settings.Policy{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := sessionConfig(empty); got != server.DefaultSessions {
		t.Errorf("with nothing set the limits are %+v, want the server's own %+v", got, server.DefaultSessions)
	}
	r, _ := settings.Resolve(settings.Specs(), settings.Policy{}, nil, map[string]settings.Stored{
		settings.KeySessionIdle:     {Raw: raw(`"7m"`)},
		settings.KeySessionAbsolute: {Raw: raw(`"9h"`)},
	})
	if got := sessionConfig(r); got.Idle != 7*time.Minute || got.Absolute != 9*time.Hour {
		t.Errorf("sessionConfig = %+v, want 7m and 9h", got)
	}
}

// trust_forwarded_for lets a client choose its own address for the limiter, so a
// database value must not turn it on over a file that says off. A file that says
// nothing leaves it to the database.
func TestTrustForwardedForFollowsTheFileThenTheDatabaseAndDefaultsOff(t *testing.T) {
	for name, tc := range map[string]struct {
		file string
		db   bool
		want bool
	}{
		"nothing sets it":          {"", false, false},
		"the database turns it on": {"", true, true},
		"the file turns it on":     {"  trust_forwarded_for: true\n", false, true},
		"the file keeps it off":    {"  trust_forwarded_for: false\n", true, false},
		"a file that does not say": {"", true, true},
	} {
		o := opts(t)
		withSecrets(t, o)
		cfgPath := passwordConfig(t, "")
		if tc.file != "" {
			b, _ := os.ReadFile(cfgPath)
			cfgPath = writeFile(t, t.TempDir(), "server.yaml", strings.Replace(string(b), "auth:\n", "auth:\n"+tc.file, 1), 0o600)
		}
		cfg, err := loadConfig(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		var db map[string]json.RawMessage
		if tc.db {
			db = map[string]json.RawMessage{settings.KeyTrustForwardedFor: raw(`true`)}
		}
		seed(t, o, policyFor(o), db)
		d, err := database.Open(context.Background(), o.databaseURL)
		if err != nil {
			t.Fatal(err)
		}
		r, err := resolveSettings(context.Background(), d, cfg, policyFor(o), quiet)
		_ = d.Close()
		if err != nil {
			t.Fatal(err)
		}
		providers, err := cfg.providers(context.Background(), r, quiet)
		if err != nil || len(providers) != 1 {
			t.Fatalf("%s: providers = %v, %v", name, providers, err)
		}
		if got := providers[0].(*auth.Password).TrustForwardedFor; got != tc.want {
			t.Errorf("%s: the provider trusts the header = %v, want %v", name, got, tc.want)
		}
	}
}

// OpenID Connect set up only in the database signs people in: the sign-in page
// offers it and its login redirects to the issuer.
func TestOpenIDConnectSetUpOnlyInTheDatabaseSignsPeopleIn(t *testing.T) {
	idp := fakeIssuer(t)
	o := opts(t)
	secrets := withSecrets(t, o)
	writeFile(t, secrets, "oidc", "s3cret\n", 0o600)
	seed(t, o, policyFor(o), map[string]json.RawMessage{
		settings.KeyOIDCIssuer:       raw(`"` + idp.URL + `"`),
		settings.KeyOIDCClientID:     raw(`"nitpick-client"`),
		settings.KeyOIDCRedirectURL:  raw(`"https://np.example.com/auth/oidc/callback"`),
		settings.KeyOIDCClientSecret: raw(`"file:` + filepath.Join(secrets, "oidc") + `"`),
		settings.KeyOIDCLabel:        raw(`"Acme SSO"`),
	})
	ts := serve(t, o, quiet)

	login := page(t, ts, "/auth/login").body
	if !strings.Contains(login, "/auth/oidc/login") || !strings.Contains(login, "Acme SSO") {
		t.Errorf("the sign-in page does not offer the provider the database set up:\n%s", login)
	}
	start := page(t, ts, "/auth/oidc/login")
	code, loc := start.code, start.header.Get("Location")
	if code/100 != 3 || !strings.HasPrefix(loc, idp.URL+"/authorize") || !strings.Contains(loc, "client_id=nitpick-client") {
		t.Errorf("/auth/oidc/login = %d to %q, want a redirect to the issuer for this client", code, loc)
	}
}

// What the file has always done keeps working: client_secret_file is a path of any
// kind, and nothing bounds it.
func TestAnOIDCClientSecretFileInTheConfigurationFileIsNotBoundedByThePolicy(t *testing.T) {
	idp := fakeIssuer(t)
	o := opts(t) // no secrets directory at all
	dir := t.TempDir()
	secret := writeFile(t, dir, "client-secret", "from-the-file\n", 0o600)
	o.config = writeFile(t, dir, "server.yaml", "auth:\n  oidc:\n    issuer: "+idp.URL+"\n    client_id: c\n    client_secret_file: "+secret+"\n    redirect_url: https://np.example.com/cb\n", 0o600)
	ts := serve(t, o, quiet)
	if code := page(t, ts, "/auth/oidc/login").code; code/100 != 3 {
		t.Errorf("/auth/oidc/login = %d, want a redirect: the provider was not built", code)
	}

	cfg, err := loadConfig(o.config)
	if err != nil {
		t.Fatal(err)
	}
	fs, _ := cfg.fileSettings()
	r, err := settings.Resolve(settings.Specs(), settings.Policy{}, fs, nil)
	if err != nil {
		t.Fatal(err)
	}
	oc, err := oidcConfig(r)
	if err != nil || oc.ClientSecret != "from-the-file" {
		t.Errorf("oidcConfig secret = %q, %v; want the file's content without its newline", oc.ClientSecret, err)
	}
}

// An empty secret file would reach the issuer as an empty client secret, which
// looks like one that is set. Start-up stops instead and names the file.
func TestAnEmptyClientSecretFileStopsStartUpAndNamesTheFile(t *testing.T) {
	idp := fakeIssuer(t)
	o := opts(t)
	dir := t.TempDir()
	empty := writeFile(t, dir, "empty", "\n", 0o600)
	o.config = writeFile(t, dir, "server.yaml", "auth:\n  oidc:\n    issuer: "+idp.URL+"\n    client_id: c\n    client_secret_file: "+empty+"\n    redirect_url: https://np.example.com/cb\n", 0o600)
	_, closeStore, err := build(context.Background(), o, quiet)
	if err == nil {
		closeStore()
		t.Fatal("an empty client secret was accepted")
	}
	if !strings.Contains(err.Error(), empty) || !strings.Contains(err.Error(), "empty") {
		t.Errorf("err = %v, want the empty file named", err)
	}
}

// A provider the operator wrote in the file must work or the server must not
// start, as it always has. That holds when the database sets some of its keys too.
func TestAnOIDCProviderInTheFileThatCannotBeBuiltStillStopsStartUp(t *testing.T) {
	for name, tc := range map[string]struct {
		yaml string
		db   map[string]json.RawMessage
	}{
		"unreachable":        {"auth:\n  oidc: {issuer: 'http://127.0.0.1:1', client_id: c, redirect_url: 'https://x/cb'}\n", nil},
		"an empty section":   {"auth:\n  oidc: {}\n", nil},
		"the database helps": {"auth:\n  oidc: {issuer: 'http://127.0.0.1:1'}\n", map[string]json.RawMessage{settings.KeyOIDCClientID: raw(`"c"`), settings.KeyOIDCRedirectURL: raw(`"https://x/cb"`)}},
	} {
		o := opts(t)
		o.config = writeFile(t, t.TempDir(), "server.yaml", tc.yaml, 0o600)
		seed(t, o, policyFor(o), tc.db)
		if _, closeStore, err := build(context.Background(), o, quiet); err == nil {
			closeStore()
			t.Errorf("%s: start-up succeeded", name)
		}
	}
}

// A sign-in method someone set up in the database must not take the notary down
// with it. A mistyped issuer, or an issuer that is down, is found when the server
// starts, and a server that then refused to start could not be fixed from the UI
// that would fix it. The server runs without that method and says so.
func TestAnOIDCProviderSetUpOnlyInTheDatabaseThatCannotBeBuiltIsSkippedAndSaid(t *testing.T) {
	o := opts(t)
	withSecrets(t, o)
	o.config = passwordConfig(t, "")
	seed(t, o, policyFor(o), map[string]json.RawMessage{
		settings.KeyOIDCIssuer:      raw(`"http://127.0.0.1:1"`),
		settings.KeyOIDCClientID:    raw(`"c"`),
		settings.KeyOIDCRedirectURL: raw(`"https://x/cb"`),
	})
	var l logged
	ts := serve(t, o, l.logger())

	if code := page(t, ts, "/healthz").code; code != 200 {
		t.Errorf("/healthz = %d, want the server up", code)
	}
	login := page(t, ts, "/auth/login").body
	if strings.Contains(login, "/auth/oidc/login") || !strings.Contains(login, "/auth/password/login") {
		t.Errorf("the sign-in page offers the broken provider or lost the working one:\n%s", login)
	}
	if !strings.Contains(l.String(), "level=ERROR") || !strings.Contains(l.String(), "auth.oidc") {
		t.Errorf("the skipped provider was not logged as an error naming it:\n%s", l.String())
	}
}

// A role rule for a provider only the database sets up is not "not configured".
func TestARoleRuleMayNameAProviderOnlyTheDatabaseSetsUp(t *testing.T) {
	idp := fakeIssuer(t)
	o := opts(t)
	withSecrets(t, o)
	o.config = writeFile(t, t.TempDir(), "server.yaml", "roles:\n  - {role: read, provider: oidc, group: g}\n", 0o600)

	if _, closeStore, err := build(context.Background(), o, quiet); err == nil {
		closeStore()
		t.Fatal("a rule for a provider nothing sets up was accepted")
	} else if !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("err = %v, want the rule's provider named as not configured", err)
	}

	seed(t, o, policyFor(o), map[string]json.RawMessage{
		settings.KeyOIDCIssuer: raw(`"` + idp.URL + `"`), settings.KeyOIDCClientID: raw(`"c"`), settings.KeyOIDCRedirectURL: raw(`"https://x/cb"`),
	})
	if _, closeStore, err := build(context.Background(), o, quiet); err != nil {
		t.Errorf("a rule for a provider the database sets up was refused: %v", err)
	} else {
		closeStore()
	}
}

// A row that points outside the secrets directory did not get there through the
// settings code, which refuses it. Following it would read an arbitrary file, so
// start-up stops, and the error names the setting.
func TestADatabaseSecretReferenceOutsideTheSecretsDirectoryStopsStartUp(t *testing.T) {
	idp := fakeIssuer(t)
	o := opts(t)
	withSecrets(t, o)
	users := writeFile(t, t.TempDir(), "users", quickUser, 0o600)
	loose := settings.Policy{SecretDir: "/"} // how a row could be written around the check
	seed(t, o, loose, map[string]json.RawMessage{
		settings.KeyOIDCIssuer: raw(`"` + idp.URL + `"`), settings.KeyOIDCClientID: raw(`"c"`), settings.KeyOIDCRedirectURL: raw(`"https://x/cb"`),
		settings.KeyOIDCClientSecret: raw(`"file:` + users + `"`),
	})
	_, closeStore, err := build(context.Background(), o, quiet)
	if err == nil {
		closeStore()
		t.Fatal("a database reference to a file outside the secrets directory was followed")
	}
	if !strings.Contains(err.Error(), settings.KeyOIDCClientSecret) {
		t.Errorf("err = %v, want the setting named", err)
	}
}

// What overrides what is said at start-up, by setting and never by value: a
// value may be a reference to a secret, and the log is not where it goes.
func TestAFileValueHidingADatabaseValueIsLoggedByKeyAndNeverByValue(t *testing.T) {
	o := opts(t)
	withSecrets(t, o)
	o.config = passwordConfig(t, "session: {idle: 7m13s}\n")
	seed(t, o, policyFor(o), map[string]json.RawMessage{settings.KeySessionIdle: raw(`"41m"`)})
	var l logged
	serve(t, o, l.logger())
	out := l.String()
	if !strings.Contains(out, "overrides") || !strings.Contains(out, settings.KeySessionIdle) {
		t.Errorf("the override was not logged by setting:\n%s", out)
	}
	for _, leaked := range []string{"41m", "7m13s"} {
		if strings.Contains(out, leaked) {
			t.Errorf("the log holds a setting's value %q:\n%s", leaked, out)
		}
	}
}

// A rolling update runs servers of two versions on one database. A setting the
// older one has never heard of must not stop it.
func TestASettingTheServerDoesNotKnowIsLoggedAndDoesNotStopStartUp(t *testing.T) {
	o := opts(t)
	seed(t, o, policyFor(o), nil)
	ctx := context.Background()
	db, err := database.Open(ctx, o.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO server_settings (setting_key, value, updated_at, updated_by) VALUES (?, ?, ?, ?)",
		"auth.from_the_future", []byte(`true`), time.Now().UTC(), "newer-server").Error; err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	var l logged
	serve(t, o, l.logger())
	if !strings.Contains(l.String(), "auth.from_the_future") {
		t.Errorf("the unknown setting was not logged:\n%s", l.String())
	}
}

// A value in the database that fails its spec, and so did not come through Set, is
// not guessed at. The server refuses to start and names the setting.
func TestADatabaseValueThatFailsItsSpecStopsStartUpAndNamesTheSetting(t *testing.T) {
	o := opts(t)
	seed(t, o, policyFor(o), nil)
	db, err := database.Open(context.Background(), o.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO server_settings (setting_key, value, updated_at, updated_by) VALUES (?, ?, ?, ?)",
		settings.KeySessionAbsolute, []byte(`"soon"`), time.Now().UTC(), "tamper").Error; err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	_, closeStore, err := build(context.Background(), o, quiet)
	if err == nil {
		closeStore()
		t.Fatal("a value that is not a duration was accepted")
	}
	if !strings.Contains(err.Error(), settings.KeySessionAbsolute) {
		t.Errorf("err = %v, want the setting named", err)
	}
}

// The file's keys map onto settings one for one, and a key the file leaves out is
// left out: an unset setting must not read as set to its zero.
func TestTheFileMapsOntoSettingsAndLeavesOutWhatItDoesNotSay(t *testing.T) {
	dir := t.TempDir()
	cfg, err := loadConfig(writeFile(t, dir, "server.yaml", `
session: {idle: 5m, absolute: 2h}
auth:
  trust_forwarded_for: false
  oidc:
    issuer: https://idp.example.com
    client_id: c
    client_secret_file: /run/s
    redirect_url: https://np.example.com/cb
    scopes: [openid, groups]
    groups_claim: roles
    directory_claim: oid
    label: SSO
`, 0o600))
	if err != nil {
		t.Fatal(err)
	}
	got, err := cfg.fileSettings()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		settings.KeySessionIdle: `"5m0s"`, settings.KeySessionAbsolute: `"2h0m0s"`, settings.KeyTrustForwardedFor: `false`,
		settings.KeyOIDCIssuer: `"https://idp.example.com"`, settings.KeyOIDCClientID: `"c"`, settings.KeyOIDCClientSecret: `"file:/run/s"`,
		settings.KeyOIDCRedirectURL: `"https://np.example.com/cb"`, settings.KeyOIDCScopes: `["openid","groups"]`,
		settings.KeyOIDCGroupsClaim: `"roles"`, settings.KeyOIDCDirectoryClaim: `"oid"`, settings.KeyOIDCLabel: `"SSO"`,
	}
	for k, v := range want {
		if string(got[k]) != v {
			t.Errorf("%s = %s, want %s", k, got[k], v)
		}
	}
	if len(got) != len(want) {
		t.Errorf("the file mapped %d settings, want %d", len(got), len(want))
	}

	empty, _ := loadConfig(writeFile(t, dir, "empty.yaml", "components: [notary]\n", 0o600))
	if got, _ := empty.fileSettings(); len(got) != 0 {
		t.Errorf("a file that sets none of them mapped %v", got)
	}
}

// A relative client_secret_file worked before settings, relative to where the
// server runs. It still does.
func TestARelativeClientSecretFileStillResolvesFromTheWorkingDirectory(t *testing.T) {
	cfg := &fileConfig{}
	cfg.Auth.OIDC = &fileOIDC{ClientSecretFile: "secrets/client"}
	got, err := cfg.fileSettings()
	if err != nil {
		t.Fatal(err)
	}
	abs, _ := filepath.Abs("secrets/client")
	if string(got[settings.KeyOIDCClientSecret]) != `"file:`+abs+`"` {
		t.Errorf("client secret = %s, want the absolute path %s", got[settings.KeyOIDCClientSecret], abs)
	}
}

func TestTheSecretsDirectoryIsAFlagWithTheChartsDefault(t *testing.T) {
	for args, want := range map[string]string{
		"":                     settings.DefaultPolicy().SecretDir,
		"-secrets-dir /run/np": "/run/np",
	} {
		o, fs, _ := parseFlags(nil, io.Discard)
		if err := fs.Parse(strings.Fields(args)); err != nil {
			t.Fatal(err)
		}
		if o.secretsDir != want {
			t.Errorf("with %q the secrets directory is %q, want %q", args, o.secretsDir, want)
		}
	}
}

// A feed governs a provider by a directory key that must be known to stay the same
// for a person. That is checked on the file, whose value of a key always wins, so a
// provider only the database sets up cannot be the one a feed governs.
func TestAProviderOnlyTheDatabaseSetsUpCannotBeTheOneAFeedGoverns(t *testing.T) {
	idp := fakeIssuer(t)
	o := opts(t)
	withSecrets(t, o)
	o.config = writeFile(t, t.TempDir(), "server.yaml", "components: [notary, scim]\nscim: {provider: oidc}\n", 0o600)
	o.scimTokens = scimTokens{}
	seed(t, o, policyFor(o), map[string]json.RawMessage{
		settings.KeyOIDCIssuer: raw(`"` + idp.URL + `"`), settings.KeyOIDCClientID: raw(`"c"`), settings.KeyOIDCRedirectURL: raw(`"https://x/cb"`),
		settings.KeyOIDCDirectoryClaim: raw(`"oid"`),
	})
	_, closeStore, err := build(context.Background(), o, quiet)
	if err == nil {
		closeStore()
		t.Fatal("a feed was allowed to govern a provider only the database sets up")
	}
	if !strings.Contains(err.Error(), "scim") || !strings.Contains(err.Error(), "configuration file") {
		t.Errorf("err = %v, want the refusal to say the provider must be in the configuration file", err)
	}
}

// The directory claim is how a SCIM directory finds the person a sign-in is. It
// must reach the provider from either layer, or SCIM would ask the directory by the
// issuer and subject and deny everyone.
func TestTheDirectoryClaimReachesTheOIDCProviderFromTheFileAndTheDatabase(t *testing.T) {
	file := map[string]json.RawMessage{settings.KeyOIDCDirectoryClaim: raw(`"oid"`)}
	for name, tc := range map[string]struct {
		file   map[string]json.RawMessage
		stored map[string]settings.Stored
	}{
		"the file":     {file: file},
		"the database": {stored: map[string]settings.Stored{settings.KeyOIDCDirectoryClaim: {Raw: raw(`"oid"`)}}},
	} {
		r, err := settings.Resolve(settings.Specs(), settings.Policy{}, tc.file, tc.stored)
		if err != nil {
			t.Fatal(err)
		}
		c, err := oidcConfig(r)
		if err != nil || c.DirectoryClaim != "oid" {
			t.Errorf("%s: DirectoryClaim = %q, %v; want oid", name, c.DirectoryClaim, err)
		}
	}
	empty, _ := settings.Resolve(settings.Specs(), settings.Policy{}, nil, nil)
	if c, _ := oidcConfig(empty); c.DirectoryClaim != "" {
		t.Errorf("with nothing set DirectoryClaim = %q, want none", c.DirectoryClaim)
	}
}

// A role rule may name any provider something sets up, OAuth 2.0 included.
func TestARoleRuleMayNameTheOAuth2ProviderTheFileSetsUp(t *testing.T) {
	o := opts(t)
	o.config = writeFile(t, t.TempDir(), "server.yaml",
		"auth:\n  oauth2: {preset: github, client_id: c, redirect_url: 'https://np.example.com/auth/oauth2/callback'}\nroles:\n  - {role: read, provider: oauth2, group: acme}\n", 0o600)
	_, closeStore, err := build(context.Background(), o, quiet)
	if err != nil {
		t.Fatalf("a rule for a configured OAuth 2.0 provider was refused: %v", err)
	}
	closeStore()

	// Rule 10: the same rule with no provider behind it is the refusal.
	o.config = writeFile(t, t.TempDir(), "server.yaml", "roles:\n  - {role: read, provider: oauth2, group: acme}\n", 0o600)
	if _, closeStore, err := build(context.Background(), o, quiet); err == nil {
		closeStore()
		t.Error("a rule for an OAuth 2.0 provider nothing sets up was accepted")
	} else if !strings.Contains(err.Error(), "not configured") {
		t.Errorf("err = %v, want the provider named as not configured", err)
	}
}
