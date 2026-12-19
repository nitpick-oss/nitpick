package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/login"
	"github.com/nitpick-oss/nitpick/internal/observability"
	"github.com/nitpick-oss/nitpick/internal/review"
)

// newTestEngine builds an engine through its constructor, as production code must.
func newTestEngine() *review.Engine {
	return review.NewEngine(config.Defaults(), nil, review.NoPolicy("a login test"), nil, nil)
}

type memKeys struct{ m map[string]string }

func (k *memKeys) Get(_ context.Context, a string) (string, bool, error) {
	v, ok := k.m[a]
	return v, ok, nil
}
func (k *memKeys) Set(a, v string) error         { k.m[a] = v; return nil }
func (k *memKeys) Delete(a string) (bool, error) { _, ok := k.m[a]; delete(k.m, a); return ok, nil }

const (
	secretNotary   = "npt_NOTARY-SECRET-VALUE"
	secretInsights = "npt_INSIGHTS-SECRET-VALUE"
	secretGateway  = "npt_GATEWAY-SECRET-VALUE"
	secretInvest   = "npt_INVESTIGATION-SECRET-VALUE"
)

// deviceServer answers the protocol. outcome picks what the poll says.
type deviceServer struct {
	*httptest.Server
	started atomic.Int32
	polled  atomic.Int32
	outcome string // approved, denied, expired, none (404 on start)
	// gateway makes the approved sign-in include a gateway token, as a server with the gateway on does.
	gateway bool
	// investigation, when set, is the address the sign-in names for an Investigation key.
	investigation string
}

func newDevice(t *testing.T, outcome string) *deviceServer {
	t.Helper()
	d := &deviceServer{outcome: outcome}
	d.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/device/code":
			d.started.Add(1)
			if d.outcome == "none" {
				w.WriteHeader(404)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"device_code": "npd_x", "user_code": "BCDF-GHJK", "verification_path": "/ui/device", "expires_in": 600, "interval": 1})
		case "/v1/device/token":
			d.polled.Add(1)
			switch d.outcome {
			case "denied":
				w.WriteHeader(400)
				_, _ = w.Write([]byte(`{"error":"access_denied"}`))
			case "expired":
				w.WriteHeader(400)
				_, _ = w.Write([]byte(`{"error":"expired_token"}`))
			default:
				exp := time.Now().Add(90 * 24 * time.Hour).UTC()
				tokens := []login.Token{
					{Component: "insights", Role: "write", Secret: secretInsights, ExpiresAt: &exp},
					{Component: "notary", Role: "provisional", Secret: secretNotary, ExpiresAt: &exp},
				}
				if d.gateway {
					tokens = append(tokens, login.Token{Component: "gateway", Role: "use", Secret: secretGateway, ExpiresAt: &exp})
				}
				if d.investigation != "" {
					tokens = append(tokens, login.Token{Component: "investigation", Secret: secretInvest, ExpiresAt: &exp, URL: d.investigation})
				}
				_ = json.NewEncoder(w).Encode(login.Result{ApprovedBy: "password:ana", Tokens: tokens})
			}
		}
	}))
	t.Cleanup(d.Close)
	return d
}

type loginRig struct {
	env      *loginEnv
	out      *bytes.Buffer
	keys     *memKeys
	config   string
	opened   []string
	credsDir string
}

func newRig(t *testing.T) *loginRig {
	t.Helper()
	r := &loginRig{out: &bytes.Buffer{}, keys: &memKeys{m: map[string]string{}}}
	r.credsDir = t.TempDir()
	r.config = filepath.Join(t.TempDir(), "nitpick", "config.yaml")
	c := login.NewClient()
	c.Wait = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	r.env = &loginEnv{
		out: r.out, client: c, store: login.NewStore(r.keys, r.credsDir),
		open:       func(a string) error { r.opened = append(r.opened, a); return nil },
		configPath: func() (string, bool) { return r.config, true },
		hostname:   func() string { return "laptop-01" },
		now:        time.Now,
		obsKeys:    observability.NewKeys(nil, r.credsDir),
		getenv:     func(string) string { return "" },
	}
	return r
}

func (r *loginRig) configText(t *testing.T) string {
	t.Helper()
	b, _ := os.ReadFile(r.config)
	return string(b)
}

func TestSigningInKeepsTheTokensSetsTheServerOpensTheBrowserAndPrintsNoSecret(t *testing.T) {
	d, r := newDevice(t, "approved"), newRig(t)
	if err := r.env.signIn(context.Background(), []string{"-url", d.URL}); err != nil {
		t.Fatal(err)
	}
	out := r.out.String()
	for _, want := range []string{d.URL + "/ui/device?code=BCDF-GHJK", "code on the page is BCDF-GHJK", "Signed in to " + d.URL + " as password:ana", "server.url set in " + r.config} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, secretNotary) || strings.Contains(out, secretInsights) || strings.Contains(out, "npd_x") {
		t.Errorf("a secret reached the terminal:\n%s", out)
	}
	if len(r.opened) != 1 || r.opened[0] != d.URL+"/ui/device?code=BCDF-GHJK" {
		t.Errorf("browser opened %v", r.opened)
	}
	creds, ok, err := r.env.store.Load(context.Background(), d.URL)
	if err != nil || !ok || creds.Notary != secretNotary || creds.Insights != secretInsights || creds.ApprovedBy != "password:ana" {
		t.Fatalf("stored = %+v %v %v", creds, ok, err)
	}
	if got := config.ReadServerURL(r.config); got != d.URL {
		t.Errorf("server.url = %q, want %q", got, d.URL)
	}
	if info, _ := os.Stat(r.config); info.Mode().Perm() != 0o600 {
		t.Errorf("config mode = %v", info.Mode().Perm())
	}
}

func TestNoBrowserPrintsTheAddressAndOpensNothing(t *testing.T) {
	d, r := newDevice(t, "approved"), newRig(t)
	if err := r.env.signIn(context.Background(), []string{"-url", d.URL, "-no-browser"}); err != nil {
		t.Fatal(err)
	}
	if len(r.opened) != 0 || !strings.Contains(r.out.String(), "/ui/device?code=") {
		t.Errorf("opened=%v out=%s", r.opened, r.out.String())
	}
}

func TestNoConfigKeepsOnlyTheCredentialAndSaysHowToUseIt(t *testing.T) {
	d, r := newDevice(t, "approved"), newRig(t)
	r.env.configPath = func() (string, bool) { return "", false }
	if err := r.env.signIn(context.Background(), []string{"-url", d.URL, "-no-config"}); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := r.env.store.Load(context.Background(), d.URL); !ok {
		t.Error("the credential was not kept")
	}
	if _, err := os.Stat(r.config); !errors.Is(err, os.ErrNotExist) {
		t.Error("a config file was written despite -no-config")
	}
	if !strings.Contains(r.out.String(), "-notary "+d.URL) {
		t.Errorf("no instruction for using the server:\n%s", r.out.String())
	}
}

func TestAConfigThatIsSwitchedOffIsSaidBeforeAnythingIsAskedOfTheServer(t *testing.T) {
	d, r := newDevice(t, "approved"), newRig(t)
	r.env.configPath = func() (string, bool) { return "", false }
	err := r.env.signIn(context.Background(), []string{"-url", d.URL})
	if err == nil || !strings.Contains(err.Error(), "NITPICK_USER_CONFIG") || !strings.Contains(err.Error(), "-no-config") {
		t.Fatalf("err = %v, want it to name both ways out", err)
	}
	if d.started.Load() != 0 {
		t.Error("the server was asked for a code that nothing could then use")
	}
}

func TestAServerAddressThatIsUnsafeIsRefusedBeforeAnyRequest(t *testing.T) {
	r := newRig(t)
	for _, bad := range []string{"", "http://np.example.com", "https://user:pw@np.example.com", "np.example.com"} {
		err := r.env.signIn(context.Background(), []string{"-url", bad})
		if err == nil {
			t.Errorf("-url %q was accepted", bad)
		}
	}
	if err := r.env.signIn(context.Background(), []string{"-url", ""}); err == nil || !strings.Contains(err.Error(), "-url") {
		t.Errorf("a missing -url gave %v, want one that says how to give it", err)
	}
}

func TestADeniedOrExpiredOrUnsupportedSignInChangesNothingAndSaysWhy(t *testing.T) {
	for outcome, want := range map[string]string{"denied": "was denied", "expired": "expired before it was approved", "none": "does not offer sign-in"} {
		d, r := newDevice(t, outcome), newRig(t)
		err := r.env.signIn(context.Background(), []string{"-url", d.URL})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", outcome, err, want)
		}
		if _, ok, _ := r.env.store.Load(context.Background(), d.URL); ok {
			t.Errorf("%s: a credential was kept", outcome)
		}
		if _, statErr := os.Stat(r.config); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("%s: the configuration was written", outcome)
		}
		if len(r.keys.m) != 0 {
			t.Errorf("%s: the keystore was written", outcome)
		}
	}
}

func TestCancellingASignInLeavesNothingBehind(t *testing.T) {
	d, r := newDevice(t, "approved"), newRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	r.env.client.Wait = func(ctx context.Context, _ time.Duration) error { cancel(); return ctx.Err() }
	err := r.env.signIn(ctx, []string{"-url", d.URL})
	if err == nil || !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("err = %v, want cancelled", err)
	}
	if len(r.keys.m) != 0 {
		t.Error("a credential was kept after cancelling")
	}
}

func TestAFailedConfigWriteStillKeepsTheCredentialAndSaysWhatToDo(t *testing.T) {
	d, r := newDevice(t, "approved"), newRig(t)
	if err := os.MkdirAll(filepath.Dir(r.config), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.config, []byte("models: [unclosed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := r.env.signIn(context.Background(), []string{"-url", d.URL})
	if err == nil || !strings.Contains(err.Error(), "you are signed in") || !strings.Contains(err.Error(), "-notary") {
		t.Fatalf("err = %v", err)
	}
	if _, ok, _ := r.env.store.Load(context.Background(), d.URL); !ok {
		t.Error("the credential was lost with the configuration")
	}
	if r.configText(t) != "models: [unclosed\n" {
		t.Error("a file that is not YAML was overwritten")
	}
}

func TestStatusShowsWhoApprovedAndWhenItEndsAndNeverATokenValue(t *testing.T) {
	d, r := newDevice(t, "approved"), newRig(t)
	if err := r.env.status(nil); err != nil || !strings.Contains(r.out.String(), "Not signed in to any server") {
		t.Fatalf("with nothing configured: %v %q", err, r.out.String())
	}
	r.out.Reset()
	if err := r.env.signIn(context.Background(), []string{"-url", d.URL, "-no-browser"}); err != nil {
		t.Fatal(err)
	}
	r.out.Reset()
	if err := r.env.status(nil); err != nil { // the server comes from the configuration signIn wrote
		t.Fatal(err)
	}
	out := r.out.String()
	for _, want := range []string{d.URL, "password:ana", "Stored in:   the system keystore", "notary", "insights", "token held", "Expires:"} {
		if !strings.Contains(out, want) {
			t.Errorf("status lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, secretNotary) || strings.Contains(out, secretInsights) {
		t.Errorf("status printed a token:\n%s", out)
	}

	// An expired sign-in is said to be expired, with the fix.
	r.env.now = func() time.Time { return time.Now().Add(120 * 24 * time.Hour) }
	r.out.Reset()
	_ = r.env.status(nil)
	if !strings.Contains(r.out.String(), "Expired:") || !strings.Contains(r.out.String(), "nitpick login -url "+d.URL) {
		t.Errorf("an expired sign-in:\n%s", r.out.String())
	}
}

func TestLoggingOutForgetsTheCredentialAndTheServerAndSaysTheTokensStillWork(t *testing.T) {
	d, r := newDevice(t, "approved"), newRig(t)
	if err := r.env.signIn(context.Background(), []string{"-url", d.URL, "-no-browser"}); err != nil {
		t.Fatal(err)
	}
	r.out.Reset()
	if err := r.env.logout(nil); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := r.env.store.Load(context.Background(), d.URL); ok {
		t.Error("still signed in after logout")
	}
	if got := config.ReadServerURL(r.config); got != "" {
		t.Errorf("server.url = %q after logout", got)
	}
	if !strings.Contains(r.out.String(), "still work until someone revokes them") {
		t.Errorf("no warning that the tokens remain valid:\n%s", r.out.String())
	}
}

func TestLoggingOutOfOneServerKeepsAnotherOnesConfiguration(t *testing.T) {
	d, r := newDevice(t, "approved"), newRig(t)
	if err := r.env.signIn(context.Background(), []string{"-url", d.URL, "-no-browser"}); err != nil {
		t.Fatal(err)
	}
	if err := r.env.logout([]string{"-url", "https://other.example.com"}); err != nil {
		t.Fatal(err)
	}
	if got := config.ReadServerURL(r.config); got != d.URL {
		t.Errorf("signing out of another server changed server.url to %q", got)
	}
	if _, ok, _ := r.env.store.Load(context.Background(), d.URL); !ok {
		t.Error("signing out of another server signed this one out")
	}
	// -keep-config signs out without unconfiguring.
	if err := r.env.logout([]string{"-keep-config"}); err != nil {
		t.Fatal(err)
	}
	if got := config.ReadServerURL(r.config); got != d.URL {
		t.Errorf("-keep-config removed server.url (%q)", got)
	}
}

func TestLoggingOutWithNoServerAtAllSaysHowToNameOne(t *testing.T) {
	r := newRig(t)
	if err := r.env.logout(nil); err == nil || !strings.Contains(err.Error(), "-url") {
		t.Fatalf("err = %v", err)
	}
}

// actionInputs are the inputs action.yml declares, read from the file the repository ships.
func actionInputs(t *testing.T) map[string]bool {
	t.Helper()
	raw, err := os.ReadFile("../../action.yml")
	if err != nil {
		t.Fatal(err)
	}
	var a struct {
		Inputs map[string]any `yaml:"inputs"`
	}
	if err := yaml.Unmarshal(raw, &a); err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for k := range a.Inputs {
		out[k] = true
	}
	return out
}

func TestTheWorkflowItWritesIsValidAndUsesOnlyInputsTheActionHas(t *testing.T) {
	inputs := actionInputs(t)
	cases := map[string]struct {
		args        []string
		wantOIDC    bool
		wantGateway bool
	}{
		"token":        {args: nil},
		"oidc":         {args: []string{"-oidc-audience", "np.example.com"}, wantOIDC: true},
		"oidc-gateway": {args: []string{"-oidc-audience", "np.example.com", "-gateway"}, wantOIDC: true, wantGateway: true},
		"token-gw":     {args: []string{"-gateway"}, wantGateway: true},
	}
	for name, tc := range cases {
		r, repo := newRig(t), t.TempDir()
		if err := r.env.workflow(append([]string{"-repo", repo, "-url", "https://np.example.com"}, tc.args...)); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(filepath.Join(repo, ".github", "workflows", "nitpick.yml"))
		if err != nil {
			t.Fatal(err)
		}
		var wf struct {
			Permissions map[string]string `yaml:"permissions"`
			Jobs        map[string]struct {
				Steps []struct {
					Uses string         `yaml:"uses"`
					With map[string]any `yaml:"with"`
				} `yaml:"steps"`
			} `yaml:"jobs"`
		}
		if err := yaml.Unmarshal(raw, &wf); err != nil {
			t.Fatalf("%s: the workflow is not YAML: %v\n%s", name, err, raw)
		}
		var with map[string]any
		for _, s := range wf.Jobs["review"].Steps {
			if strings.HasPrefix(s.Uses, "nitpick-oss/nitpick@") {
				with = s.With
			}
		}
		if len(with) == 0 {
			t.Fatalf("%s: no nitpick step:\n%s", name, raw)
		}
		for key := range with {
			if !inputs[key] {
				t.Errorf("%s: the workflow passes %q, which action.yml does not declare", name, key)
			}
		}
		switch {
		case tc.wantOIDC:
			if with["server-url"] != "https://np.example.com" || with["oidc-audience"] != "np.example.com" {
				t.Errorf("%s: with = %v", name, with)
			}
			if _, hasToken := with["notary-token"]; hasToken {
				t.Errorf("%s: OIDC workflow should not include notary-token", name)
			}
			if _, hasInsightsToken := with["insights-token"]; hasInsightsToken {
				t.Errorf("%s: OIDC workflow should not include insights-token", name)
			}
		case tc.wantGateway:
			if with["server-url"] != "https://np.example.com" {
				t.Errorf("%s: with = %v, want server-url", name, with)
			}
		default:
			if with["notary-url"] != "https://np.example.com" || with["insights-url"] != "https://np.example.com" {
				t.Errorf("%s: with = %v, want notary-url and insights-url", name, with)
			}
		}
		_, hasAPIKey := with["api-key"]
		if hasAPIKey == tc.wantGateway {
			t.Errorf("%s: api-key present=%v, wantGateway=%v", name, hasAPIKey, tc.wantGateway)
		}
		if tc.wantGateway && with["gateway"] != true {
			t.Errorf("%s: gateway = %v, want true", name, with["gateway"])
		}
		if (wf.Permissions["id-token"] == "write") != tc.wantOIDC {
			t.Errorf("%s: permissions = %v", name, wf.Permissions)
		}
		if tc.wantOIDC && tc.wantGateway {
			if !strings.Contains(r.out.String(), "No repository secrets are needed") {
				t.Errorf("%s: expected zero-secrets message:\n%s", name, r.out.String())
			}
		}
		if strings.Contains(r.out.String(), "NITPICK_NOTARY_TOKEN") == tc.wantOIDC {
			t.Errorf("%s: the secrets listed are wrong:\n%s", name, r.out.String())
		}
	}
}

func TestAWorkflowThatAlreadyExistsIsNeverChangedUnlessForced(t *testing.T) {
	r, repo := newRig(t), t.TempDir()
	path := filepath.Join(repo, ".github", "workflows", "nitpick.yml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	const mine = "name: my own workflow\n"
	if err := os.WriteFile(path, []byte(mine), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := r.env.workflow([]string{"-repo", repo, "-url", "https://np.example.com"}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); string(b) != mine {
		t.Fatalf("an existing workflow was changed:\n%s", b)
	}
	if !strings.Contains(r.out.String(), "already exists") || !strings.Contains(r.out.String(), "notary-url: https://np.example.com") {
		t.Errorf("no snippet to merge:\n%s", r.out.String())
	}
	if err := r.env.workflow([]string{"-repo", repo, "-url", "https://np.example.com", "-force"}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); !strings.Contains(string(b), "nitpick-oss/nitpick@") {
		t.Errorf("-force did not replace it:\n%s", b)
	}
}

func TestLoginWorkflowDetectsGitRemoteAndMentionsIDTokenPermission(t *testing.T) {
	r, repo := newRig(t), t.TempDir()
	git(t, repo, "init", "-q")
	git(t, repo, "remote", "add", "origin", "git@github.com:acme/widget.git")
	path := filepath.Join(repo, ".github", "workflows", "nitpick.yml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("name: existing\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := r.env.workflow([]string{"-repo", repo, "-url", "https://np.example.com", "-oidc-audience", "np.example.com", "-gateway"}); err != nil {
		t.Fatal(err)
	}
	out := r.out.String()
	for _, want := range []string{
		"permissions: id-token: write",
		`"notary:provisional:repo:acme/widget:*"`,
		`"insights:write:repo:acme/widget:*"`,
		`"gateway:use:repo:acme/widget:*"`,
		"-oidc-allow='gateway:use:repo:acme/widget:*'",
		"gh api repos/acme/widget/actions/oidc/customization/sub",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("workflow output missing %q:\n%s", want, out)
		}
	}
}

func TestStdoutWritesNothingAndTheServerComesFromConfigurationWhenNotGiven(t *testing.T) {
	r, repo := newRig(t), t.TempDir()
	if err := config.SetServerURL(r.config, "https://np.example.com"); err != nil {
		t.Fatal(err)
	}
	if err := r.env.workflow([]string{"-repo", repo, "-stdout"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.out.String(), "notary-url: https://np.example.com") {
		t.Errorf("the configured server was not used:\n%s", r.out.String())
	}
	if _, err := os.Stat(filepath.Join(repo, ".github")); !errors.Is(err, os.ErrNotExist) {
		t.Error("-stdout wrote files")
	}
	r2 := newRig(t)
	if err := r2.env.workflow([]string{"-repo", repo}); err == nil || !strings.Contains(err.Error(), "-url") {
		t.Errorf("no server at all: %v, want one that says how to give it", err)
	}
}

// useServer: a stored sign-in is a default, and every explicit choice beats it.

func signedInRig(t *testing.T, server string, mutate func(*login.Credentials)) (*config.Config, *bytes.Buffer) {
	t.Helper()
	keys := &memKeys{m: map[string]string{}}
	store := login.NewStore(keys, t.TempDir())
	exp := time.Now().Add(time.Hour).UTC()
	c := login.Credentials{Server: server, ApprovedBy: "password:ana", Notary: "npt_STORED-N", Insights: "npt_STORED-I", ExpiresAt: &exp}
	if mutate != nil {
		mutate(&c)
	}
	if _, err := store.Save(c); err != nil {
		t.Fatal(err)
	}
	old := openStore
	openStore = func() *login.Store { return store }
	t.Cleanup(func() { openStore = old })
	t.Setenv(EnvNotaryToken, "")
	t.Setenv(EnvInsightsToken, "")
	cfg := config.Defaults()
	cfg.Server.URL = server
	return cfg, &bytes.Buffer{}
}

func logTo(buf *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

func TestASignedInMachineUsesTheServerForTheNotaryAndInsightsWithNoFlags(t *testing.T) {
	cfg, logs := signedInRig(t, "https://np.example.com", nil)
	var n notaryFlags
	var i insightsFlags
	n.useServer(cfg, logTo(logs))
	i.useServer(cfg, logTo(logs))
	if n.url != "https://np.example.com" || n.stored != "npt_STORED-N" {
		t.Errorf("notary = %+v", n)
	}
	if i.url != "https://np.example.com" || i.stored != "npt_STORED-I" {
		t.Errorf("insights = %+v", i)
	}
	if err := i.check(); err != nil || i.token != "npt_STORED-I" {
		t.Errorf("insights check = %v token=%q", err, i.token)
	}
	if logs.Len() != 0 {
		t.Errorf("a working sign-in logged: %s", logs)
	}
}

// Each component is configured on its own: a choice about the notary says nothing about
// insights, and the other way round.
func TestAnExplicitChoiceBeatsTheStoredSignInAndNeverLendsItsTokenToAnotherAddress(t *testing.T) {
	for name, tc := range map[string]struct {
		set                        func(*testing.T, *notaryFlags, *insightsFlags)
		notaryStays, insightsStays bool // the component the choice is about keeps the person's choice
	}{
		"-notary":          {func(_ *testing.T, n *notaryFlags, _ *insightsFlags) { n.url = "https://mine.example.com" }, true, false},
		"an OIDC audience": {func(_ *testing.T, n *notaryFlags, _ *insightsFlags) { n.oidcAudience = "np" }, true, false},
		"-insights":        {func(_ *testing.T, _ *notaryFlags, i *insightsFlags) { i.url = "https://mine.example.com" }, false, true},
		"a notary token in the environment": {func(t *testing.T, _ *notaryFlags, _ *insightsFlags) {
			t.Helper()
			t.Setenv(EnvNotaryToken, "npt_MINE")
		}, true, false},
		"an insights token in the environment": {func(t *testing.T, _ *notaryFlags, _ *insightsFlags) {
			t.Helper()
			t.Setenv(EnvInsightsToken, "npt_MINE")
		}, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, logs := signedInRig(t, "https://np.example.com", nil)
			var n notaryFlags
			var i insightsFlags
			tc.set(t, &n, &i)
			n.useServer(cfg, logTo(logs))
			i.useServer(cfg, logTo(logs))
			if tc.notaryStays && n.stored != "" {
				t.Errorf("the stored notary token was used alongside %s: %+v", name, n)
			}
			if tc.insightsStays && i.stored != "" {
				t.Errorf("the stored insights token was used alongside %s: %+v", name, i)
			}
			if name == "-notary" && n.url != "https://mine.example.com" || name == "-insights" && i.url != "https://mine.example.com" {
				t.Errorf("the explicit address was replaced: notary %q insights %q", n.url, i.url)
			}
			// The component the choice was not about still gets the default.
			if !tc.notaryStays && n.stored == "" || !tc.insightsStays && i.stored == "" {
				t.Errorf("the default was withheld from a component nobody configured: %+v %+v", n, i)
			}
		})
	}
}

func TestASignInThatCannotBeUsedIsSaidOnceWithTheFixAndIsNotUsed(t *testing.T) {
	cases := map[string]struct {
		mutate func(*login.Credentials)
		cfgURL string
		want   string
	}{
		"expired":                 {func(c *login.Credentials) { e := time.Now().Add(-time.Hour); c.ExpiresAt = &e }, "https://np.example.com", "expired"},
		"not signed in to this":   {nil, "https://other.example.com", "not signed in"},
		"no notary token present": {func(c *login.Credentials) { c.Notary = "" }, "https://np.example.com", ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			cfg, logs := signedInRig(t, "https://np.example.com", tc.mutate)
			cfg.Server.URL = tc.cfgURL
			var n notaryFlags
			var i insightsFlags
			n.useServer(cfg, logTo(logs))
			i.useServer(cfg, logTo(logs))
			if n.url != "" && n.stored != "" && tc.want != "" {
				t.Errorf("an unusable sign-in was used: %+v", n)
			}
			if tc.want != "" {
				if !strings.Contains(logs.String(), tc.want) || !strings.Contains(logs.String(), "nitpick login -url "+tc.cfgURL) {
					t.Errorf("no useful warning:\n%s", logs)
				}
				if strings.Count(logs.String(), "level=WARN") != 1 {
					t.Errorf("the warning was not given exactly once:\n%s", logs)
				}
			}
		})
	}
}

func TestNoServerConfiguredMeansNothingChangesAndNothingIsSaid(t *testing.T) {
	_, logs := signedInRig(t, "https://np.example.com", nil)
	cfg := config.Defaults() // no server.url
	var n notaryFlags
	var i insightsFlags
	n.useServer(cfg, logTo(logs))
	i.useServer(cfg, logTo(logs))
	if n.url != "" || i.url != "" || logs.Len() != 0 {
		t.Errorf("notary=%+v insights=%+v logs=%q", n, i, logs)
	}
}

// What matters is what reaches the wire: a notary that was chosen and then sent the wrong
// token, or none, would run every review as if there were no sign-in.
func TestTheNotaryItBuildsSendsTheStoredTokenToTheServerAndNothingElse(t *testing.T) {
	var got atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Store(r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	cfg, logs := signedInRig(t, srv.URL, nil) // the "server" is httptest's loopback address
	var n notaryFlags
	n.useServer(cfg, logTo(logs))
	engine := newTestEngine()
	if err := n.apply(engine); err != nil {
		t.Fatal(err)
	}
	if engine.Notary == nil {
		t.Fatal("no notary was installed for a signed-in machine")
	}
	_, _, _ = engine.Notary.Get(context.Background(), strings.Repeat("a", 64))
	if v, _ := got.Load().(string); v != "Bearer npt_STORED-N" {
		t.Fatalf("the notary was sent %q, want the stored token", v)
	}

	// A token in the environment is the person's own choice and is what is sent.
	t.Setenv(EnvNotaryToken, "npt_MINE")
	var m notaryFlags
	m.url = srv.URL
	engine2 := newTestEngine()
	if err := m.apply(engine2); err != nil {
		t.Fatal(err)
	}
	_, _, _ = engine2.Notary.Get(context.Background(), strings.Repeat("a", 64))
	if v, _ := got.Load().(string); v != "Bearer npt_MINE" {
		t.Fatalf("with a token in the environment the notary was sent %q", v)
	}
}

func TestSigningInWithAnInvestigationKeyTurnsTracingOnAndPrintsNoSecret(t *testing.T) {
	d, r := newDevice(t, "approved"), newRig(t)
	d.investigation = "https://investigation.example.com"
	if err := r.env.signIn(context.Background(), []string{"-url", d.URL}); err != nil {
		t.Fatal(err)
	}
	out := r.out.String()
	if !strings.Contains(out, "Investigation tracing on for https://investigation.example.com") {
		t.Errorf("output does not say tracing is on:\n%s", out)
	}
	if strings.Contains(out, secretInvest) {
		t.Errorf("the Investigation key reached the terminal:\n%s", out)
	}
	cfg, err := config.ReadObservability(r.config)
	if err != nil || !cfg.Enabled || cfg.Exporter != config.ExporterInvestigation || cfg.Investigation.URL != "https://investigation.example.com" {
		t.Fatalf("observability = %+v, %v", cfg, err)
	}
	key, _, found, err := r.env.obsKeys.Load(context.Background(), "https://investigation.example.com")
	if err != nil || !found || key != secretInvest {
		t.Errorf("the key was not kept: found=%v err=%v", found, err)
	}
	if strings.Contains(r.configText(t), secretInvest) {
		t.Errorf("the key was written to the configuration file")
	}
}

func TestNoObservabilityLeavesTracingAloneEvenWhenAKeyIsOffered(t *testing.T) {
	d, r := newDevice(t, "approved"), newRig(t)
	d.investigation = "https://investigation.example.com"
	if err := r.env.signIn(context.Background(), []string{"-url", d.URL, "-no-observability"}); err != nil {
		t.Fatal(err)
	}
	if cfg, _ := config.ReadObservability(r.config); cfg.Enabled {
		t.Errorf("tracing was turned on: %+v", cfg)
	}
	if strings.Contains(r.out.String(), "Investigation") {
		t.Errorf("output mentions Investigation:\n%s", r.out.String())
	}
}

func TestASignInWithNoInvestigationKeyDoesNotTouchObservability(t *testing.T) {
	d, r := newDevice(t, "approved"), newRig(t)
	if err := r.env.signIn(context.Background(), []string{"-url", d.URL}); err != nil {
		t.Fatal(err)
	}
	if cfg, _ := config.ReadObservability(r.config); cfg.Enabled {
		t.Errorf("tracing was turned on: %+v", cfg)
	}
}

func TestAnotherExporterAlreadyOnIsKeptAndSaid(t *testing.T) {
	d, r := newDevice(t, "approved"), newRig(t)
	d.investigation = "https://investigation.example.com"
	if err := os.MkdirAll(filepath.Dir(r.config), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.config, []byte("observability:\n  enabled: true\n  exporter: langfuse\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.env.signIn(context.Background(), []string{"-url", d.URL}); err != nil {
		t.Fatal(err)
	}
	cfg, _ := config.ReadObservability(r.config)
	if cfg.Exporter != "langfuse" {
		t.Errorf("exporter = %q, want langfuse kept", cfg.Exporter)
	}
	if !strings.Contains(r.out.String(), "already goes to the langfuse exporter") {
		t.Errorf("the choice was not said:\n%s", r.out.String())
	}
	if _, _, found, _ := r.env.obsKeys.Load(context.Background(), "https://investigation.example.com"); found {
		t.Errorf("a key was kept although tracing was left alone")
	}
}

func TestAnInvestigationAddressThatIsNotHTTPSOnlyWarnsAndStaysSignedIn(t *testing.T) {
	d, r := newDevice(t, "approved"), newRig(t)
	d.investigation = "http://investigation.example.com"
	if err := r.env.signIn(context.Background(), []string{"-url", d.URL}); err != nil {
		t.Fatalf("a bad Investigation address failed the sign-in: %v", err)
	}
	out := r.out.String()
	if !strings.Contains(out, "Investigation tracing was not turned on") || !strings.Contains(out, "nitpick observability enable") {
		t.Errorf("the problem and the fix were not said:\n%s", out)
	}
	if creds, ok, _ := r.env.store.Load(context.Background(), d.URL); !ok || creds.Notary != secretNotary {
		t.Errorf("the sign-in was not kept")
	}
	if strings.Contains(out, secretInvest) {
		t.Errorf("the key reached the terminal")
	}
}
