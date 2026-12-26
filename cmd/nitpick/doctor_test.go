package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/login"
	"github.com/nitpick-oss/nitpick/internal/observability"
	llms "github.com/nocturnium/llm-go-sdk/v6"
)

type doctorTestServer struct {
	*httptest.Server
	healthStatus int
	standing     standingView
	models       []string
	chatHandler  http.HandlerFunc
}

func newDoctorTestServer(t *testing.T) *doctorTestServer {
	t.Helper()
	s := &doctorTestServer{
		healthStatus: http.StatusOK,
		standing:     standingView{Person: "password:alice"},
		models:       []string{"deepseek/deepseek-flash-latest"},
		chatHandler: func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n"))
		},
	}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			w.WriteHeader(s.healthStatus)
		case "/v1/gateway/standing":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(s.standing)
		case "/v1/gateway/models":
			w.Header().Set("Content-Type", "application/json")
			data := make([]map[string]string, 0, len(s.models))
			for _, m := range s.models {
				data = append(data, map[string]string{"id": m})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
		case "/v1/gateway/chat/completions":
			s.chatHandler(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func newDoctorTestEnv(t *testing.T, srv *doctorTestServer, cfg *config.Config, saveCreds bool) (*doctorEnv, *bytes.Buffer) {
	t.Helper()
	keys := &memKeys{m: map[string]string{}}
	store := login.NewStore(keys, t.TempDir())
	if saveCreds && srv != nil {
		exp := time.Now().Add(time.Hour)
		creds := login.Credentials{
			Server:    srv.URL,
			Gateway:   "npt_secret_gateway_token",
			Notary:    "npt_secret_notary_token",
			ExpiresAt: &exp,
		}
		if _, err := store.Save(creds); err != nil {
			t.Fatal(err)
		}
	}
	var out, errOut bytes.Buffer
	env := &doctorEnv{
		out:     &out,
		errOut:  &errOut,
		http:    http.DefaultClient,
		store:   store,
		obsKeys: observability.NewKeys(&memKeys{m: map[string]string{}}, t.TempDir()),
		loadConfig: func(_, _ string) (*config.Config, error) {
			return cfg, nil
		},
		buildModel: func(context.Context, config.ModelSpec) (*llm.Client, error) {
			return nil, nil
		},
		probeDirect: func(context.Context, config.ModelSpec) (time.Duration, error) {
			return 12 * time.Millisecond, nil
		},
		getenv: func(string) string { return "" },
		now:    time.Now,
	}
	return env, &out
}

func doctorGatewayConfig(serverURL string) *config.Config {
	cfg := config.Defaults()
	cfg.Source = "/repo/.nitpick.yaml"
	cfg.Models.Default = config.ModelSpec{Provider: llm.ProviderNitpick, Model: "deepseek/deepseek-flash-latest"}
	cfg.Server.URL = serverURL
	cfg.Server.Gateway = true
	return cfg
}

func TestDoctorHealthyGatewayPassesWithoutProbeAndWithProbeAndNeverLeaksTokens(t *testing.T) {
	srv := newDoctorTestServer(t)
	cfg := doctorGatewayConfig(srv.URL)
	env, out := newDoctorTestEnv(t, srv, cfg, true)

	if err := env.run(context.Background(), []string{"-probe"}); err != nil {
		t.Fatalf("doctor -probe failed: %v\n%s", err, out.String())
	}
	text := out.String()
	for _, want := range []string{"[ok  ] config", "[ok  ] server", "[ok  ] login", "[ok  ] gateway", "[ok  ] probe", "0 failed"} {
		if !strings.Contains(text, want) {
			t.Errorf("output missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "npt_secret_gateway_token") || strings.Contains(text, "npt_secret_notary_token") {
		t.Errorf("doctor output leaked a token:\n%s", text)
	}

	out.Reset()
	if err := env.run(context.Background(), []string{"-format", "json"}); err != nil {
		t.Fatalf("doctor -format json failed: %v", err)
	}
	var rep doctorReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("invalid json output: %v\n%s", err, out.String())
	}
	if !rep.OK {
		t.Errorf("report.OK = false, want true: %+v", rep)
	}
}

func TestDoctorFailsWhenGatewayBudgetCapIsExhausted(t *testing.T) {
	srv := newDoctorTestServer(t)
	srv.standing.Budgets = []struct {
		Scope     string    `json:"scope"`
		Window    string    `json:"window"`
		LimitUSD  float64   `json:"limit_usd"`
		RaisedUSD float64   `json:"raised_usd"`
		SpentUSD  float64   `json:"spent_usd"`
		HeldUSD   float64   `json:"held_usd"`
		LeftUSD   float64   `json:"left_usd"`
		ResetsAt  time.Time `json:"resets_at"`
	}{{
		Scope:    "person",
		Window:   "day",
		LimitUSD: 10,
		SpentUSD: 10,
		LeftUSD:  0,
		ResetsAt: time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC),
	}}
	env, out := newDoctorTestEnv(t, srv, doctorGatewayConfig(srv.URL), true)

	err := env.run(context.Background(), nil)
	if err == nil {
		t.Fatalf("want doctor error when budget is exhausted:\n%s", out.String())
	}
	text := out.String()
	if !strings.Contains(text, "day budget exhausted") || !strings.Contains(text, "nitpick gateway request -window day") {
		t.Errorf("output should name exhausted budget and gateway request fix:\n%s", text)
	}
}

func TestDoctorProbeClassifiesUpstreamBudgetExhaustionAndHTMLProxy502(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		body      string
		wantText  []string
		forbidRaw string
	}{
		{
			name:     "upstream provider 402",
			status:   http.StatusPaymentRequired,
			body:     `{"error":{"type":"insufficient_quota","code":"provider_budget_exceeded","message":"the gateway's upstream provider is out of credits or budget"}}`,
			wantText: []string{"[fail] probe", "out of budget (provider_budget_exceeded)", "top up the upstream provider"},
		},
		{
			name:     "gateway spend cap 402",
			status:   http.StatusPaymentRequired,
			body:     `{"error":{"type":"insufficient_quota","code":"budget_exceeded","message":"your day budget is $10.00"}}`,
			wantText: []string{"[fail] probe", "server spend cap exceeded", "nitpick gateway request"},
		},
		{
			name:      "cloudflare html 502",
			status:    http.StatusBadGateway,
			body:      "<!DOCTYPE html><html><body>Cloudflare 502 Host Error SECRET_HTML_MARKER</body></html>",
			wantText:  []string{"[fail] probe", "HTTP 502 HTML error page", "upstream provider budget"},
			forbidRaw: "SECRET_HTML_MARKER",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newDoctorTestServer(t)
			srv.chatHandler = func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}
			env, out := newDoctorTestEnv(t, srv, doctorGatewayConfig(srv.URL), true)

			if err := env.run(context.Background(), []string{"-probe"}); err == nil {
				t.Fatalf("want error for %s:\n%s", tc.name, out.String())
			}
			text := out.String()
			for _, want := range tc.wantText {
				if !strings.Contains(text, want) {
					t.Errorf("%s: output missing %q:\n%s", tc.name, want, text)
				}
			}
			if tc.forbidRaw != "" && strings.Contains(text, tc.forbidRaw) {
				t.Errorf("%s: output dumped raw HTML:\n%s", tc.name, text)
			}
		})
	}
}

func TestDoctorGatewayProbeRedactsUpstreamCredentials(t *testing.T) {
	secret := "ghp_" + strings.Repeat("Z", 36)
	for _, body := range []string{
		`{"error":{"code":"` + secret + `","message":"provider unavailable: ` + secret + `"}}`,
		strings.Repeat(" ", 10) + "provider unavailable: " + secret,
		strings.Repeat("a", 190) + " " + secret + " provider unavailable",
	} {
		srv := newDoctorTestServer(t)
		srv.chatHandler = func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(body))
		}
		env, out := newDoctorTestEnv(t, srv, doctorGatewayConfig(srv.URL), true)
		if err := env.run(context.Background(), []string{"-probe"}); err == nil {
			t.Fatal("expected a failed probe")
		}
		if text := out.String(); strings.Contains(text, "ghp_") || !strings.Contains(text, "[fail] probe") || !strings.Contains(text, "HTTP 502") {
			t.Error("expected a probe failure with the HTTP status and no credential")
		}
	}
}

func TestDoctorDirectProbeRedactsUpstreamCredentials(t *testing.T) {
	msg := "provider unavailable: ghp_" + strings.Repeat("Z", 36)
	for _, err := range []error{errors.New(msg), &llms.APIError{StatusCode: 502, Message: msg}} {
		got := summarizeProbeError(err)
		if strings.Contains(got, "ghp_") || !strings.Contains(got, "provider unavailable") {
			t.Error("expected actionable provider error without the credential")
		}
	}
}

func TestDoctorDirectBudgetFailureRedactsUpstreamCredentials(t *testing.T) {
	cfg := config.Defaults()
	cfg.Models.Default = config.ModelSpec{Provider: "openrouter", Model: "example/model"}
	env, out := newDoctorTestEnv(t, nil, cfg, false)
	env.probeDirect = func(context.Context, config.ModelSpec) (time.Duration, error) {
		return 0, &llms.APIError{StatusCode: http.StatusPaymentRequired, Message: "insufficient credits: ghp_" + strings.Repeat("Z", 36)}
	}
	if err := env.run(context.Background(), []string{"-probe"}); err == nil {
		t.Fatal("expected a failed probe")
	}
	if text := out.String(); strings.Contains(text, "ghp_") || !strings.Contains(text, "out of budget") || !strings.Contains(text, "insufficient credits") {
		t.Error("expected the budget failure and no credential")
	}
}

func TestDoctorWarnsOnMissingObservabilityCredentialAndFailsOnDirectProviderBudgetError(t *testing.T) {
	cfg := config.Defaults()
	cfg.Source = "/repo/.nitpick.yaml"
	cfg.Models.Default = config.ModelSpec{Provider: "openrouter", Model: "deepseek/deepseek-v4.1-flash-1214"}
	cfg.Observability.Enabled = true
	cfg.Observability.Exporter = config.ExporterInvestigation
	cfg.Observability.HeadersEnv = "INVESTIGATION_TRACE_HEADERS"
	cfg.Observability.Investigation.URL = "https://np.example.com/investigation"

	env, out := newDoctorTestEnv(t, nil, cfg, false)
	if err := env.run(context.Background(), nil); err != nil {
		t.Fatalf("doctor without probe should warn (not fail) on missing observability key: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "[warn] observability") {
		t.Errorf("expected observability warning:\n%s", out.String())
	}

	// Direct provider 402 during -probe must fail clearly with out-of-budget.
	out.Reset()
	env.probeDirect = func(context.Context, config.ModelSpec) (time.Duration, error) {
		return 5 * time.Millisecond, &llms.APIError{StatusCode: 402, Code: "insufficient_quota", Message: "insufficient credits"}
	}
	if err := env.run(context.Background(), []string{"-probe"}); err == nil {
		t.Fatalf("want failure when direct probe returns 402:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "out of budget") || !strings.Contains(out.String(), "insufficient credits") {
		t.Errorf("expected clear out-of-budget message:\n%s", out.String())
	}

	// Missing direct credentials must fail without needing -probe.
	out.Reset()
	env.buildModel = func(context.Context, config.ModelSpec) (*llm.Client, error) {
		return nil, errors.New("OPENROUTER_API_KEY is not set")
	}
	if err := env.run(context.Background(), nil); err == nil {
		t.Fatalf("want failure when direct credential is missing:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "[fail] credentials") {
		t.Errorf("expected credentials failure:\n%s", out.String())
	}
}

func TestDoctorChecksLearningsDefaultBranchProtectionRuleset(t *testing.T) {
	cfg := config.Defaults()
	cfg.Models.Default = config.ModelSpec{Provider: "openrouter", Model: "anthropic/claude-sonnet-4"}
	cfg.Review.Learnings.LearnFromReplies = true
	cfg.Review.Learnings.Repository = "acme/api"

	// Rule 9: missing ruleset on default branch fails doctor.
	env, out := newDoctorTestEnv(t, nil, cfg, false)
	env.checkBranchRule = func(context.Context, string, string) (string, bool, error) {
		return "main", false, nil
	}
	if err := env.run(context.Background(), nil); err == nil {
		t.Fatalf("doctor passed when default branch lacked approving-review ruleset:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "[fail] learnings-branch-protection") {
		t.Errorf("expected learnings-branch-protection failure:\n%s", out.String())
	}

	// Active approving-review ruleset passes doctor.
	out.Reset()
	env.checkBranchRule = func(context.Context, string, string) (string, bool, error) {
		return "main", true, nil
	}
	if err := env.run(context.Background(), nil); err != nil {
		t.Fatalf("doctor failed despite active ruleset: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "[ok  ] learnings-branch-protection") {
		t.Errorf("expected learnings-branch-protection ok:\n%s", out.String())
	}
}
