package review

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

// emptyAtTheCap serves an OpenAI-compatible endpoint where every model answers
// with nothing at the output cap, except answering, which submits an empty list.
func emptyAtTheCap(t *testing.T, answering string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Model string            `json:"model"`
			Tools []json.RawMessage `json:"tools"`
		}
		_ = json.Unmarshal(body, &req)
		message, finish := map[string]any{"role": "assistant", "content": ""}, "length"
		if req.Model == answering {
			finish = "stop"
			message["content"] = `{"summary":"s","findings":[]}`
			if len(req.Tools) > 0 {
				finish = "tool_calls"
				message = map[string]any{"role": "assistant", "content": "", "tool_calls": []any{map[string]any{"id": "c", "type": "function",
					"function": map[string]any{"name": submitFindings, "arguments": `{"findings":[]}`}}}}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "x", "object": "chat.completion", "model": req.Model,
			"choices": []any{map[string]any{"index": 0, "finish_reason": finish, "message": message}},
			"usage":   map[string]any{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2}})
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/v1"
}

func emptyModelEngine(t *testing.T, fallback, answering string) *Engine {
	t.Helper()
	t.Setenv("NITPICK_TEST_KEY", "k")
	spec := config.ModelSpec{Provider: "openrouter", Model: "empty/model", BaseURL: emptyAtTheCap(t, answering), APIKeyEnv: "NITPICK_TEST_KEY", AllowPrivateEndpoint: true}
	if fallback != "" {
		spec.Fallback = &config.ModelSpec{Model: fallback}
	}
	client, err := llm.Build(spec)
	if err != nil {
		t.Fatal(err)
	}
	e, _ := verifyEngine(t, &toolLLM{}, "")
	e.Roles.Review = client
	e.Config.Review.Deep.CoverageSweep = false
	e.Deep, e.RepoRoot = true, appRepo(t)
	return e
}

func TestABatchTheFallbackModelReviewedIsNotReportedAsFailed(t *testing.T) {
	// Mutation: record the primary's agent failures on the review itself and a
	// change the fallback read in full is reported as "every agent failed".
	report, err := emptyModelEngine(t, "good/model", "good/model").Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Escalated) != 1 {
		t.Fatalf("escalated = %v, want the fallback to have answered", report.Escalated)
	}
	if got := report.FailedStages(); len(got) != 0 {
		t.Fatalf("failed stages = %v, want none: the fallback's agents finished", got)
	}
}

func TestAReviewNoModelCouldAnswerSaysWhyAndIsNotClean(t *testing.T) {
	// Mutation: drop the unusable count and the error sends the reader to a log.
	for _, fallback := range []string{"", "also/empty"} {
		_, err := emptyModelEngine(t, fallback, "").Review(context.Background(), vcs.Ref{})
		if err == nil || !strings.Contains(err.Error(), "no usable answer") || !strings.Contains(err.Error(), "models.default.fallback") {
			t.Fatalf("fallback %q: err = %v, want the cause and the setting that helps", fallback, err)
		}
	}
}
