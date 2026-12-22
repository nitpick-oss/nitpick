package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

func TestEmbeddedCanaryCorpusContainsValidPinnedMartianPRs(t *testing.T) {
	cases, err := loadCorpus()
	if err != nil {
		t.Fatalf("loadCorpus: %v", err)
	}
	if len(cases) != 3 {
		t.Fatalf("corpus PR count = %d, want 3", len(cases))
	}
	totalGolden := 0
	for _, c := range cases {
		if c.Slug == "" || c.Owner == "" || c.Repo == "" || c.Number <= 0 {
			t.Errorf("invalid PR identity: %+v", c)
		}
		if len(c.BaseSHA) != 40 || len(c.HeadSHA) != 40 {
			t.Errorf("%s: expected 40-char SHAs, got base=%q head=%q", c.Slug, c.BaseSHA, c.HeadSHA)
		}
		if len(c.Golden) == 0 {
			t.Errorf("%s: expected at least one golden comment", c.Slug)
		}
		totalGolden += len(c.Golden)
	}
	if totalGolden != 9 {
		t.Errorf("total golden comments = %d, want 9", totalGolden)
	}
}

func TestEvaluateGatesFailsOnEveryRegressionCondition(t *testing.T) {
	healthy := ModeSummary{
		Mode:     "deep-review",
		TotalPRs: 3,
		Complete: 3,
		Posted:   12,
		Ungraded: 0,
		Matched:  6,
		Golden:   9,
		Runs: []PRResult{
			{PR: PRCase{Slug: "pr-1"}, Complete: true, CritiqueOK: true, Matched: 2, Golden: 3, Posted: 4, Duration: 30 * time.Second},
			{PR: PRCase{Slug: "pr-2"}, Complete: true, CritiqueOK: true, Matched: 2, Golden: 3, Posted: 4, Duration: 30 * time.Second},
			{PR: PRCase{Slug: "pr-3"}, Complete: true, CritiqueOK: true, Matched: 2, Golden: 3, Posted: 4, Duration: 30 * time.Second},
		},
	}
	gates := ModeGates{MinRecall: 0.55, MaxFindings: 35, MaxUngraded: 0}
	if fails := evaluateGates(healthy, gates); len(fails) != 0 {
		t.Fatalf("healthy summary failed gates: %v", fails)
	}

	mutatedRecall := healthy
	mutatedRecall.Matched = 4
	if fails := evaluateGates(mutatedRecall, gates); len(fails) == 0 || !strings.Contains(fails[0], "recall") {
		t.Errorf("recall drop did not fail gate: %v", fails)
	}

	mutatedNoise := healthy
	mutatedNoise.Posted = 40
	if fails := evaluateGates(mutatedNoise, gates); len(fails) == 0 || !strings.Contains(fails[0], "posted 40") {
		t.Errorf("excessive findings did not fail gate: %v", fails)
	}

	mutatedUngraded := healthy
	mutatedUngraded.Ungraded = 1
	if fails := evaluateGates(mutatedUngraded, gates); len(fails) == 0 || !strings.Contains(fails[0], "ungraded") {
		t.Errorf("ungraded finding did not fail gate: %v", fails)
	}

	mutatedIncomplete := healthy
	mutatedIncomplete.Runs = append([]PRResult(nil), healthy.Runs...)
	mutatedIncomplete.Runs[1].Complete = false
	if fails := evaluateGates(mutatedIncomplete, gates); len(fails) == 0 || !strings.Contains(fails[0], "incomplete") {
		t.Errorf("incomplete review did not fail gate: %v", fails)
	}

	mutatedDegraded := healthy
	mutatedDegraded.Runs = append([]PRResult(nil), healthy.Runs...)
	mutatedDegraded.Runs[0].CritiqueOK = false
	if fails := evaluateGates(mutatedDegraded, gates); len(fails) == 0 || !strings.Contains(fails[0], "critique stage degraded") {
		t.Errorf("degraded critique did not fail gate: %v", fails)
	}

	mutatedErr := healthy
	mutatedErr.Runs = append([]PRResult(nil), healthy.Runs...)
	mutatedErr.Runs[2].Err = errors.New("timeout")
	if fails := evaluateGates(mutatedErr, gates); len(fails) == 0 || !strings.Contains(fails[0], "run error") {
		t.Errorf("PR run error did not fail gate: %v", fails)
	}
}

func TestJudgePRParsesFencedJSONAndRejectsEmptyJudgeOutput(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"message": map[string]string{
					"content": "<think>checking</think>\n```json\n{\"matches\":[{\"golden_index\":1,\"matched\":true,\"finding_index\":1,\"reason\":\"exact root cause\"},{\"golden_index\":2,\"matched\":false,\"finding_index\":0,\"reason\":\"missed\"}]}\n```",
				},
			}},
		})
	}))
	defer srv.Close()

	pr := PRCase{
		Owner: "acme", Repo: "app", Number: 7,
		Golden: []string{"Bug A", "Bug B"},
	}
	matches, err := judgePR(context.Background(), srv.Client(), srv.URL, "test-model", func(context.Context) (string, error) {
		return "oidc-jwt-token", nil
	}, pr, []Finding{{Path: "a.go", Line: 10, Severity: "error", Class: "correctness", Title: "Bug A"}})
	if err != nil {
		t.Fatalf("judgePR: %v", err)
	}
	if gotAuth != "Bearer oidc-jwt-token" {
		t.Errorf("Authorization = %q, want Bearer oidc-jwt-token", gotAuth)
	}
	if len(matches) != 2 || !matches[0].Matched || matches[1].Matched {
		t.Fatalf("matches = %+v, want [true, false]", matches)
	}

	if _, err := parseJudgeMatches(`{"matches":[]}`, 2); err == nil {
		t.Error("empty matches list was accepted instead of failing")
	}
}

func TestChildEnvStripsForgePRVarsAndPreservesOIDCAuth(t *testing.T) {
	raw := []string{
		"PATH=/usr/bin",
		"GITHUB_ACTIONS=true",
		"GITHUB_REPOSITORY=nitpick-oss/nitpick",
		"GITHUB_REF=refs/pull/613/merge",
		"GITHUB_EVENT_PATH=/tmp/event.json",
		"GITHUB_TOKEN=ghs_secret",
		"ACTIONS_ID_TOKEN_REQUEST_URL=https://oidc.example/token",
		"ACTIONS_ID_TOKEN_REQUEST_TOKEN=oidc-req-secret",
	}
	got := childEnv(raw)
	env := make(map[string]string, len(got))
	for _, kv := range got {
		k, v, ok := strings.Cut(kv, "=")
		if ok {
			env[k] = v
		}
	}
	if ref, ok := vcs.RefFromEnv(func(k string) string { return env[k] }); ok {
		t.Fatalf("vcs.RefFromEnv unexpectedly detected PR %+v from childEnv", ref)
	}
	if env["GITHUB_TOKEN"] != "" || env["GITHUB_ACTIONS"] != "" {
		t.Errorf("GitHub workflow vars leaked into childEnv: token=%q actions=%q", env["GITHUB_TOKEN"], env["GITHUB_ACTIONS"])
	}
	if env["ACTIONS_ID_TOKEN_REQUEST_URL"] != "https://oidc.example/token" || env["ACTIONS_ID_TOKEN_REQUEST_TOKEN"] != "oidc-req-secret" {
		t.Errorf("Actions OIDC vars were not preserved: url=%q token=%q", env["ACTIONS_ID_TOKEN_REQUEST_URL"], env["ACTIONS_ID_TOKEN_REQUEST_TOKEN"])
	}
	if env["CI"] != "1" {
		t.Errorf("CI = %q, want 1", env["CI"])
	}
}

func TestBuildJudgeAuthUsesServerGatewayEndpointPath(t *testing.T) {
	tokenFn, baseURL, err := buildJudgeAuth(options{
		gateway:     "https://np.dziat.com/",
		gatewayOIDC: "np.dziat.com",
	})
	if err != nil {
		t.Fatalf("buildJudgeAuth: %v", err)
	}
	if tokenFn == nil {
		t.Fatal("buildJudgeAuth returned nil tokenFn")
	}
	want := llm.GatewayRoute{Server: "https://np.dziat.com"}.Endpoint()
	if baseURL != want {
		t.Fatalf("baseURL = %q, want %q", baseURL, want)
	}
}

func TestJudgePRRetriesTransientGateway524BeforeFailing(t *testing.T) {
	origDelay := judgeRetryDelay
	judgeRetryDelay = 0
	t.Cleanup(func() { judgeRetryDelay = origDelay })

	attempts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts++
		if attempts == 1 {
			w.WriteHeader(524)
			_, _ = w.Write([]byte("cloudflare origin timeout"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"message": map[string]string{
					"content": `{"matches":[{"golden_index":1,"matched":true,"finding_index":1,"reason":"matched"}]}`,
				},
			}},
		})
	}))
	defer srv.Close()

	pr := PRCase{Owner: "acme", Repo: "app", Number: 1, Golden: []string{"Bug A"}}
	matches, err := judgePR(context.Background(), srv.Client(), srv.URL, "test-model", func(context.Context) (string, error) {
		return "tok", nil
	}, pr, []Finding{{Path: "a.go", Line: 1, Severity: "error", Class: "correctness", Title: "Bug A"}})
	if err != nil {
		t.Fatalf("judgePR after transient 524: %v", err)
	}
	if attempts != 2 {
		t.Fatalf("attempts = %d, want 2", attempts)
	}
	if len(matches) != 1 || !matches[0].Matched {
		t.Fatalf("matches = %+v, want 1 matched", matches)
	}
}
