package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	llms "github.com/nocturnium/llm-go-sdk/v6"
	"gopkg.in/yaml.v3"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/login"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func TestSigningInToAServerWithAGatewayTurnsItOnAndSaysSoWithoutPrintingTheToken(t *testing.T) {
	d, r := newDevice(t, "approved"), newRig(t)
	d.gateway = true
	if err := r.env.signIn(context.Background(), []string{"-url", d.URL}); err != nil {
		t.Fatal(err)
	}
	out := r.out.String()
	for _, want := range []string{"server.gateway set", "which holds the provider keys", "set server.gateway: false"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, secretGateway) {
		t.Errorf("the gateway token reached the terminal:\n%s", out)
	}
	creds, ok, _ := r.env.store.Load(context.Background(), d.URL)
	if !ok || creds.Gateway != secretGateway {
		t.Errorf("stored = %+v, want the gateway token kept", creds)
	}
	var cfg struct {
		Server struct {
			Gateway bool `yaml:"gateway"`
		} `yaml:"server"`
	}
	if err := yamlUnmarshal(r.configText(t), &cfg); err != nil || !cfg.Server.Gateway {
		t.Errorf("config = %s (%v), want server.gateway: true", r.configText(t), err)
	}
}

func TestSigningInToAServerWithNoGatewayLeavesGatewayRoutingOff(t *testing.T) {
	d, r := newDevice(t, "approved"), newRig(t)
	if err := r.env.signIn(context.Background(), []string{"-url", d.URL}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(r.configText(t), "gateway") || strings.Contains(r.out.String(), "gateway") {
		t.Errorf("a server with no gateway turned it on:\n%s\n%s", r.configText(t), r.out.String())
	}
}

func TestASignInDoesNotUndoAPersonsOwnServerGatewayChoice(t *testing.T) {
	d, r := newDevice(t, "approved"), newRig(t)
	d.gateway = true
	if err := os.MkdirAll(strings.TrimSuffix(r.config, "/config.yaml"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.config, []byte("server:\n  gateway: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.env.signIn(context.Background(), []string{"-url", d.URL}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.configText(t), "gateway: false") || strings.Contains(r.configText(t), "gateway: true") {
		t.Errorf("a sign-in overrode the person's own gateway: false:\n%s", r.configText(t))
	}
	if !strings.Contains(r.out.String(), "already set") {
		t.Errorf("the person was not told the choice was kept:\n%s", r.out.String())
	}
}

func TestLoggingOutAlsoClearsServerGatewaySoNoReviewFailsOnAnOrphanedSetting(t *testing.T) {
	d, r := newDevice(t, "approved"), newRig(t)
	d.gateway = true
	if err := r.env.signIn(context.Background(), []string{"-url", d.URL}); err != nil {
		t.Fatal(err)
	}
	if removed, err := config.ClearServerURL(r.config, d.URL); err != nil || !removed {
		t.Fatalf("clear = %v %v", removed, err)
	}
	if strings.Contains(r.configText(t), "gateway") {
		t.Errorf("server.gateway outlived server.url:\n%s", r.configText(t))
	}
	if cfg, err := config.LoadFile(r.config); err == nil && cfg.Server.Gateway {
		t.Error("the file still turns the gateway on")
	}
}

func TestStatusListsTheGatewayTokenAsHeldAndNeverPrintsIt(t *testing.T) {
	d, r := newDevice(t, "approved"), newRig(t)
	d.gateway = true
	_ = r.env.signIn(context.Background(), []string{"-url", d.URL})
	r.out.Reset()
	if err := r.env.status([]string{"-url", d.URL}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.out.String(), "gateway   token held") || strings.Contains(r.out.String(), secretGateway) {
		t.Errorf("status:\n%s", r.out.String())
	}
}

// fakeServer is the gateway's caller-facing routes, answering from fixed data.
func fakeServer(t *testing.T, hits *[]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*hits = append(*hits, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/gateway/standing":
			exp := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
			_ = json.NewEncoder(w).Encode(map[string]any{"person": "oidc:ana", "budgets": []map[string]any{
				{"scope": "person", "window": "day", "limit_usd": 10, "raised_usd": 3, "spent_usd": 4, "held_usd": 1, "left_usd": 8, "resets_at": exp},
				{"scope": "server", "window": "month", "limit_usd": 500, "raised_usd": 0, "spent_usd": 120, "held_usd": 0, "left_usd": 380, "resets_at": exp},
			}})
		case "GET /v1/gateway/models":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{"id": "openai:gpt-4o"}, {"id": "groq:llama"}}})
		case "POST /v1/gateway/requests":
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			if b["window"] == "year" {
				w.WriteHeader(400)
				_, _ = w.Write([]byte(`{"error":{"message":"the window must be one of hour, day, week or month"}}`))
				return
			}
			w.WriteHeader(201)
			_, _ = w.Write([]byte(`{"id":42}`))
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func gatewayRig(t *testing.T, serverURL, gatewayToken string) (*gatewayEnv, *bytes.Buffer) {
	t.Helper()
	keys := &memKeys{m: map[string]string{}}
	store := login.NewStore(keys, t.TempDir())
	if serverURL != "" {
		exp := time.Now().Add(time.Hour)
		if _, err := store.Save(login.Credentials{Server: serverURL, ApprovedBy: "password:ana", Gateway: gatewayToken, ExpiresAt: &exp, SavedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	out := &bytes.Buffer{}
	env := &gatewayEnv{out: out, http: http.DefaultClient, store: store, configPath: func() (string, bool) { return "", false }, now: time.Now}
	return env, out
}

func TestGatewayStatusShowsEachCapWhatIsLeftAndTheModelsAndSendsOnlyTheGatewayToken(t *testing.T) {
	var hits []string
	srv := fakeServer(t, &hits)
	env, out := gatewayRig(t, srv.URL, "npt_gw")
	if err := env.status(context.Background(), []string{"-url", srv.URL}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"oidc:ana", "$5.00 of $10.00 spent", "includes $3.00 raised", "$8.00 left", "resets 2026-12-10 00:00 UTC", "the server's", "$120.00 of $500.00", "2 model(s) may be called: openai:gpt-4o, groq:llama"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("status lacks %q:\n%s", want, out.String())
		}
	}
	for _, h := range hits {
		if !strings.HasSuffix(h, " Bearer npt_gw") {
			t.Errorf("a request was sent as %q", h)
		}
	}
	if strings.Contains(out.String(), "npt_gw") {
		t.Error("the token was printed")
	}
}

func TestGatewayStatusSaysNoCapAppliesWhenTheServerReportsNone(t *testing.T) {
	env, out := gatewayRig(t, "https://np.example.com", "npt_gw")
	env.http = &http.Client{Transport: fixed(`{"person":"oidc:ana","budgets":[],"data":[]}`)}
	if err := env.status(context.Background(), []string{"-url", "https://np.example.com"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"oidc:ana", "No spend cap applies to you.", "0 model(s) may be called"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("status lacks %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "spent") || strings.Contains(out.String(), "left") {
		t.Errorf("a person with no cap was shown a spend line:\n%s", out.String())
	}
}

func TestGatewayStatusSaysWhenNotSignedInOrExpiredOrWithoutAGatewayToken(t *testing.T) {
	var hits []string
	srv := fakeServer(t, &hits)
	for name, c := range map[string]struct {
		rig  func() *gatewayEnv
		want string
	}{
		"not signed in":     {func() *gatewayEnv { e, _ := gatewayRig(t, "", ""); return e }, "not signed in to any server"},
		"no gateway token":  {func() *gatewayEnv { e, _ := gatewayRig(t, srv.URL, ""); return e }, "has no gateway token"},
		"an unknown server": {func() *gatewayEnv { e, _ := gatewayRig(t, srv.URL, "x"); return e }, "not signed in to https://other.example.com"},
	} {
		args := []string{"-url", srv.URL}
		if name == "an unknown server" {
			args = []string{"-url", "https://other.example.com"}
		}
		if name == "not signed in" {
			args = nil
		}
		err := c.rig().status(context.Background(), args)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want it to say %q", name, err, c.want)
		}
	}
	if len(hits) != 0 {
		t.Errorf("a command that could not sign in still made %d requests", len(hits))
	}
	expired, _ := gatewayRig(t, "", "")
	exp := time.Now().Add(-time.Hour)
	_, _ = expired.store.Save(login.Credentials{Server: srv.URL, Gateway: "npt_gw", ExpiresAt: &exp, SavedAt: time.Now()})
	if err := expired.status(context.Background(), []string{"-url", srv.URL}); err == nil || !strings.Contains(err.Error(), "has expired") {
		t.Errorf("an expired sign-in: %v", err)
	}
}

type fixed string

func (f fixed) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(f)))}, nil
}

func TestGatewayRequestAsksAndReportsTheServersRefusalInItsOwnWords(t *testing.T) {
	var hits []string
	srv := fakeServer(t, &hits)
	env, out := gatewayRig(t, srv.URL, "npt_gw")
	if err := env.request(context.Background(), []string{"-url", srv.URL, "-window", "day", "-amount", "$25", "-note", "release week"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Asked "+srv.URL+" for $25.00 more in your day budget (request 42)") {
		t.Errorf("output:\n%s", out.String())
	}
	err := env.request(context.Background(), []string{"-url", srv.URL, "-window", "year", "-amount", "5"})
	if err == nil || !strings.Contains(err.Error(), "the window must be one of hour, day, week or month") {
		t.Errorf("a refused request = %v, want the server's words", err)
	}
	for name, args := range map[string][]string{
		"no amount":     {"-window", "day"},
		"a bad amount":  {"-window", "day", "-amount", "lots"},
		"a zero amount": {"-window", "day", "-amount", "0"},
		"a negative":    {"-window", "day", "-amount", "-3"},
		"no window":     {"-amount", "5"},
	} {
		before := len(hits)
		if err := env.request(context.Background(), append([]string{"-url", srv.URL}, args...)); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if len(hits) != before {
			t.Errorf("%s: a request that could not be valid reached the server", name)
		}
	}
}

func TestTheGatewayContextIsOffUnlessAskedAndFailsClosedWhenItCannotBeOn(t *testing.T) {
	on := &config.Config{Server: config.Server{URL: "https://np.example.com", Gateway: true}}
	off := &config.Config{Server: config.Server{URL: "https://np.example.com"}}
	keys := &memKeys{m: map[string]string{}}
	store := login.NewStore(keys, t.TempDir())
	ctx := context.Background()

	if got, err := gatewayContext(ctx, off, quiet, store, time.Now()); err != nil || got != ctx {
		t.Errorf("a config that does not ask: %v, context changed = %v", err, got != ctx)
	}
	if got, err := gatewayContext(ctx, nil, quiet, store, time.Now()); err != nil || got != ctx {
		t.Errorf("no config: %v", err)
	}
	if _, err := gatewayContext(ctx, on, quiet, store, time.Now()); err == nil || !strings.Contains(err.Error(), "not signed in") || !strings.Contains(err.Error(), "nitpick login -url https://np.example.com") {
		t.Errorf("not signed in: %v, want it to refuse and say what to run: falling back to the person's own keys would spend outside the cap", err)
	}
	exp := time.Now().Add(time.Hour)
	_, _ = store.Save(login.Credentials{Server: "https://np.example.com", Notary: "n", ExpiresAt: &exp, SavedAt: time.Now()})
	if _, err := gatewayContext(ctx, on, quiet, store, time.Now()); err == nil || !strings.Contains(err.Error(), "no gateway token") {
		t.Errorf("a sign-in with no gateway token: %v", err)
	}
	_, _ = store.Save(login.Credentials{Server: "https://np.example.com", Gateway: "npt_gw", ExpiresAt: &exp, SavedAt: time.Now()})
	if _, err := gatewayContext(ctx, on, quiet, store, time.Now()); err != nil {
		t.Fatal(err)
	}
	// The route is in the context: a routed model reaches the server and not its provider.
	hit := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit++
		w.WriteHeader(402)
		_, _ = w.Write([]byte(`{"error":{"message":"over","type":"insufficient_quota","code":"budget_exceeded"}}`))
	}))
	defer srv.Close()
	_, _ = store.Save(login.Credentials{Server: srv.URL, Gateway: "npt_gw", ExpiresAt: &exp, SavedAt: time.Now()})
	onLocal := &config.Config{Server: config.Server{URL: srv.URL, Gateway: true}}
	got, err := gatewayContext(ctx, onLocal, quiet, store, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	c, err := llm.BuildContext(got, config.ModelSpec{Provider: "openai", Model: "gpt-4o", MaxRetries: ptrInt(0)})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.LLM.GenerateContent(got, []llms.Message{{Role: llms.RoleUser, Content: "hi"}})
	if _, ok := llm.AsBudgetRefusal(err); !ok {
		t.Fatalf("err = %v, want the gateway's budget refusal", err)
	}
	if hit != 1 {
		t.Errorf("the server saw %d calls: a model built under the gateway context did not go through it", hit)
	}
}

func ptrInt(n int) *int { return &n }

func yamlUnmarshal(text string, out any) error { return yaml.Unmarshal([]byte(text), out) }

func TestTheGatewayCommandsNeverFollowARedirectWithTheToken(t *testing.T) {
	var landed int
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		landed++
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{"person":"x","budgets":[]}`))
	}))
	defer target.Close()
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer redirector.Close()
	env, _ := gatewayRig(t, redirector.URL, "npt_gw")
	env.http = defaultGatewayEnv(io.Discard).http
	if err := env.status(context.Background(), []string{"-url", redirector.URL}); err == nil {
		t.Error("a redirected answer was accepted")
	}
	if err := env.request(context.Background(), []string{"-url", redirector.URL, "-window", "day", "-amount", "5"}); err == nil {
		t.Error("a redirected request was accepted")
	}
	if landed != 0 {
		t.Errorf("the token was sent to a second host %d times", landed)
	}
}
