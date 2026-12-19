package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nitpick-oss/nitpick/internal/database"
	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
	"github.com/nitpick-oss/nitpick/internal/insights"
	"github.com/nitpick-oss/nitpick/internal/notary"
	"github.com/nitpick-oss/nitpick/internal/server"
	"github.com/nitpick-oss/nitpick/internal/server/access"
	"github.com/nitpick-oss/nitpick/internal/server/gateway"
	"github.com/nitpick-oss/nitpick/internal/server/gateway/seal"
)

func mustServerOIDCRule(t *testing.T, raw string) server.OIDCRule {
	t.Helper()
	r, err := server.ParseOIDCRule(raw)
	if err != nil {
		t.Fatalf("ParseOIDCRule(%q): %v", raw, err)
	}
	return r
}

// newOIDCServer builds a combined notary + insights + gateway nitpick-server
// backed by a fake upstream OpenAI SSE model and verified solely via OIDC.
func newOIDCServer(t *testing.T, jwksURL string, rules []server.OIDCRule) (*httptest.Server, *insights.Store, *atomic.Int32) {
	t.Helper()
	var upstreamHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		rawBody, _ := io.ReadAll(r.Body)
		var reqBody struct {
			Tools []any `json:"tools"`
		}
		_ = json.Unmarshal(rawBody, &reqBody)
		w.Header().Set("Content-Type", "text/event-stream")
		delta := map[string]any{
			"role":    "assistant",
			"content": `{"findings":[]}`,
		}
		finishReason := "stop"
		if len(reqBody.Tools) > 0 {
			delta = map[string]any{
				"role": "assistant",
				"tool_calls": []map[string]any{{
					"index": 0,
					"id":    "call_1",
					"type":  "function",
					"function": map[string]any{
						"name":      "submit_findings",
						"arguments": `{"findings":[]}`,
					},
				}},
			}
			finishReason = "tool_calls"
		}
		chunk := map[string]any{
			"id": "chatcmpl-oidc",
			"choices": []map[string]any{{
				"index":         0,
				"delta":         delta,
				"finish_reason": finishReason,
			}},
			"usage": map[string]int{"prompt_tokens": 12, "completion_tokens": 4, "total_tokens": 16},
		}
		b, _ := json.Marshal(chunk)
		_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", b)
	}))
	t.Cleanup(upstream.Close)

	var models []any
	models = append(models, notary.Models()...)
	models = append(models, insights.Models()...)
	models = append(models, server.Models()...)
	models = append(models, access.Models()...)
	models = append(models, gateway.Models()...)
	db, err := database.Open(context.Background(), databasetest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(context.Background(), models...); err != nil {
		t.Fatal(err)
	}

	acc := access.NewStore(db)
	keyText, err := seal.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	key, err := seal.ParseKey(keyText)
	if err != nil {
		t.Fatal(err)
	}
	sealer, err := seal.New(key)
	if err != nil {
		t.Fatal(err)
	}
	gwStore, err := gateway.NewStore(db, sealer, acc)
	if err != nil {
		t.Fatal(err)
	}
	p, err := gwStore.CreateProvider(context.Background(), gateway.NewProvider{
		Name: "fake", Kind: gateway.KindCustom, BaseURL: upstream.URL + "/v1", APIKey: "upstream-secret-key", AllowPrivate: true,
	}, "root")
	if err != nil {
		t.Fatal(err)
	}
	price := &gateway.Card{Input: 1.0, Output: 2.0}
	if _, err := gwStore.CreateModel(context.Background(), gateway.NewModel{
		ProviderID: p.ID, Alias: "openai:gpt-4o-mini", UpstreamModel: "gpt-4o-mini", Enabled: true, Price: price,
	}, "root"); err != nil {
		t.Fatal(err)
	}

	verifier := server.NewOIDCVerifier("https://issuer.test", "np.example.com", jwksURL, nil)
	auth := server.NewOIDCAuthorizer(verifier, rules)

	notaryComp := notary.NewComponent(notary.NewDBStore(db), nil, false).WithOIDC(&notary.OIDC{Authorizer: auth})
	insStore := insights.NewStore(db)
	insightsComp := insights.NewComponent(insStore, nil, nil).WithOIDC(auth)
	gatewayComp := gateway.NewComponent(gwStore, acc).WithOIDC(auth)

	handler, err := server.New(server.Config{
		DB:         db,
		Components: []server.Component{notaryComp, insightsComp, gatewayComp},
		Rules:      acc,
		Audit:      acc,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv, insStore, &upstreamHits
}

func gitRepoWithGatewayModel(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	// Deliberately configure provider "nitpick" with ZERO API keys anywhere.
	cfg := "models:\n  default:\n    provider: nitpick\n    model: openai:gpt-4o-mini\n    max_retries: 0\nreview:\n  critique: false\n  deep:\n    critique: false\n    max_turns: 1\n"
	if err := os.WriteFile(filepath.Join(dir, ".nitpick.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "init", "-q")
	git(t, dir, "config", "user.email", "ci@example.com")
	git(t, dir, "config", "user.name", "CI")
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "initial")
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc main() { println(\"hi\") }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestOIDCEndToEndZeroSecretReviewCoversGatewayNotaryAndInsights(t *testing.T) {
	mint, jwks := mintingEndpoint(t, "repo:acme/app:pull_request")
	srv, insStore, upstreamHits := newOIDCServer(t, jwks, []server.OIDCRule{
		mustServerOIDCRule(t, "notary:authoritative:repo:acme/app:*"),
		mustServerOIDCRule(t, "insights:write:repo:acme/app:*"),
		mustServerOIDCRule(t, "gateway:use:repo:acme/app:*"),
	})
	repo := gitRepoWithGatewayModel(t)

	// Zero static secrets in the environment.
	t.Setenv(EnvNotaryToken, "")
	t.Setenv(EnvInsightsToken, "")
	t.Setenv(EnvGatewayToken, "")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_URL", mint+"?api-version=2")
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN", "request-token")

	common := []string{
		"-gateway", srv.URL, "-gateway-oidc-audience", "np.example.com",
		"-notary", srv.URL, "-notary-oidc-audience", "np.example.com",
		"-insights", srv.URL, "-insights-oidc-audience", "np.example.com",
		"-insights-repo", "acme/app",
	}

	first, err := reviewJSON(t, repo, common...)
	if err != nil {
		t.Fatalf("zero-secret review failed: %v", err)
	}
	if upstreamHits.Load() == 0 {
		t.Fatal("gateway upstream received 0 calls; model did not route through the OIDC gateway")
	}
	if got := notaryField(t, first, "Mode"); got != "live" || notaryField(t, first, "Complete") != true {
		t.Fatalf("first notary = %v, want live+complete", first["notary"])
	}
	view, err := insStore.View(context.Background(), insights.Query{Now: time.Now().UTC(), Days: 1, Repo: "acme/app"})
	if err != nil {
		t.Fatal(err)
	}
	revs := view.Reviews(insights.Filter{Repo: "acme/app"})
	if len(revs) != 1 {
		t.Fatalf("insights recorded %d reviews, want 1", len(revs))
	}

	// Second run replays from the notary via OIDC without calling the gateway model again.
	callsBeforeReplay := upstreamHits.Load()
	second, err := reviewJSON(t, repo, common...)
	if err != nil {
		t.Fatalf("replay review failed: %v", err)
	}
	if upstreamHits.Load() != callsBeforeReplay || notaryField(t, second, "Mode") != "replayed" {
		t.Fatalf("replay called upstream again (before=%d after=%d notary=%v)", callsBeforeReplay, upstreamHits.Load(), second["notary"])
	}
}

func TestDoctorOIDCValidatesGatewayReachabilityAuthAndProbe(t *testing.T) {
	mint, jwks := mintingEndpoint(t, "repo:acme/app:pull_request")
	srv, _, upstreamHits := newOIDCServer(t, jwks, []server.OIDCRule{
		mustServerOIDCRule(t, "gateway:use:repo:acme/app:*"),
	})
	repo := gitRepoWithGatewayModel(t)

	newEnv := func(out *bytes.Buffer) *doctorEnv {
		return &doctorEnv{
			out:        out,
			errOut:     io.Discard,
			http:       &http.Client{Timeout: 5 * time.Second},
			loadConfig: loadConfig,
			getenv:     os.Getenv,
			now:        time.Now,
		}
	}

	t.Setenv(EnvGatewayToken, "")
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_URL", mint+"?api-version=2")
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN", "request-token")

	var out bytes.Buffer
	err := newEnv(&out).run(context.Background(), []string{
		"-repo", repo, "-format", "json", "-probe",
		"-gateway", srv.URL, "-gateway-oidc-audience", "np.example.com",
	})
	if err != nil {
		t.Fatalf("doctor OIDC -probe failed: %v\n%s", err, out.String())
	}
	if upstreamHits.Load() != 1 {
		t.Fatalf("upstream hits from -probe = %d, want 1", upstreamHits.Load())
	}
	var report doctorReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatalf("decode doctor json: %v", err)
	}
	if !report.OK {
		t.Fatalf("report.OK = false: %+v", report)
	}

	// Missing GitHub Actions OIDC env vars must fail with an actionable fix hint.
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_URL", "")
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN", "")
	out.Reset()
	err = newEnv(&out).run(context.Background(), []string{
		"-repo", repo, "-format", "json",
		"-gateway", srv.URL, "-gateway-oidc-audience", "np.example.com",
	})
	if err == nil || !strings.Contains(out.String(), "id-token: write") {
		t.Fatalf("missing OIDC env err=%v out=%s, want id-token: write fix hint", err, out.String())
	}
}

func TestOIDCFlagsForInsightsAndGatewayAreRefusedWhenIncomplete(t *testing.T) {
	t.Setenv(EnvInsightsToken, "")
	t.Setenv(EnvGatewayToken, "")
	repo := gitRepo(t, newFakeModel(t))

	cases := map[string]struct {
		args []string
		want string
	}{
		"insights oidc without url":  {[]string{"-insights-oidc-audience", "np"}, "-insights-oidc-audience needs -insights"},
		"insights without cred":      {[]string{"-insights", "http://127.0.0.1:1"}, "-insights needs a credential"},
		"gateway oidc without url":   {[]string{"-gateway-oidc-audience", "np"}, "-gateway-oidc-audience needs -gateway"},
		"gateway without credential": {[]string{"-gateway", "http://127.0.0.1:1"}, "-gateway needs a credential"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := reviewJSON(t, repo, tc.args...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want substring %q", err, tc.want)
			}
		})
	}

	// Check NormalizeServerURL refusal for cleartext remote HTTP gateway.
	var gf gatewayFlags
	gf.url = "http://np.example.com"
	gf.oidcAudience = "np"
	if _, _, err := gf.route(); err == nil {
		t.Fatal("cleartext non-loopback -gateway URL was accepted")
	}
}
