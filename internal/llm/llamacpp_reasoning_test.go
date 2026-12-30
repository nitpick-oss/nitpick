package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	llms "github.com/nocturnium/llm-go-sdk/v6"

	"github.com/nitpick-oss/nitpick/internal/config"
)

func TestLlamaCppReasoningOffSerializesThinkingDisableFields(t *testing.T) {
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
			return
		}
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("unmarshal request body: %v", err)
			return
		}
		bodies = append(bodies, body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"1","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()

	client, err := Build(config.ModelSpec{
		Provider:             "llamacpp",
		Model:                "qwen3-coder",
		BaseURL:              srv.URL,
		AllowPrivateEndpoint: true,
		Reasoning:            config.ReasoningOff,
	})
	if err != nil {
		t.Fatalf("Build llamacpp: %v", err)
	}
	msgs := []llms.Message{{Role: llms.RoleUser, Content: "review"}}
	if _, err := client.LLM.GenerateContent(context.Background(), msgs, client.CallOptions()...); err != nil {
		t.Fatalf("GenerateContent with CallOptions: %v", err)
	}

	// Also verify stage-level ReasoningOff override on a reasoning-enabled spec.
	reasoningClient, err := Build(config.ModelSpec{
		Provider:             "llamacpp",
		Model:                "qwen3-coder",
		BaseURL:              srv.URL,
		AllowPrivateEndpoint: true,
		Reasoning:            config.ReasoningLow,
	})
	if err != nil {
		t.Fatalf("Build reasoning llamacpp: %v", err)
	}
	temp := 0.2
	if _, err := reasoningClient.LLM.GenerateContent(context.Background(), msgs, reasoningClient.CallOptionsWith(&temp, config.ReasoningOff)...); err != nil {
		t.Fatalf("GenerateContent with CallOptionsWith(off): %v", err)
	}

	if len(bodies) != 2 {
		t.Fatalf("captured %d request bodies, want 2", len(bodies))
	}
	for i, body := range bodies {
		kwargs, ok := body["chat_template_kwargs"].(map[string]any)
		if !ok {
			t.Fatalf("body[%d] missing chat_template_kwargs object: %#v", i, body)
		}
		if enabled, ok := kwargs["enable_thinking"].(bool); !ok || enabled {
			t.Errorf("body[%d] chat_template_kwargs.enable_thinking = %#v, want false", i, kwargs["enable_thinking"])
		}
		if got := body["reasoning_effort"]; got != "none" {
			t.Errorf("body[%d] reasoning_effort = %#v, want \"none\"", i, got)
		}
	}
}

func TestLlamaCppThinkingDisableAppliesOnlyToLlamaCppReasoningOff(t *testing.T) {
	cases := []struct {
		name string
		spec config.ModelSpec
	}{
		{name: "llamacpp reasoning low", spec: config.ModelSpec{Provider: "llamacpp", Model: "m", Reasoning: config.ReasoningLow}},
		{name: "llamacpp reasoning unset", spec: config.ModelSpec{Provider: "llamacpp", Model: "m"}},
		{name: "openrouter reasoning off", spec: config.ModelSpec{Provider: "openrouter", Model: "m", Reasoning: config.ReasoningOff}},
		{name: "openai reasoning off", spec: config.ModelSpec{Provider: "openai", Model: "m", Reasoning: config.ReasoningOff}},
		{name: "anthropic reasoning off", spec: config.ModelSpec{Provider: "anthropic", Model: "m", Reasoning: config.ReasoningOff}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			applied := llms.ApplyOptions(callOptions(tc.spec, false)...)
			if _, ok := applied.ExtraBody["chat_template_kwargs"]; ok {
				t.Errorf("unexpected chat_template_kwargs in ExtraBody: %#v", applied.ExtraBody)
			}
			if v, ok := applied.ExtraBody["reasoning_effort"]; ok && v == "none" {
				t.Errorf("unexpected reasoning_effort=none in ExtraBody: %#v", applied.ExtraBody)
			}
		})
	}
}

func TestLlamaCppMandatoryRetryOverridesThinkingDisableFields(t *testing.T) {
	client := NewClientForTest(newFakeLLM(), config.ModelSpec{
		Provider:  "llamacpp",
		Model:     "m",
		Reasoning: config.ReasoningOff,
	})
	retryOpts := client.mandatoryRetryOptions(client.CallOptions())
	applied := llms.ApplyOptions(retryOpts...)
	kwargs, ok := applied.ExtraBody["chat_template_kwargs"].(map[string]any)
	if !ok || kwargs["enable_thinking"] != true {
		t.Errorf("chat_template_kwargs = %#v, want enable_thinking=true", applied.ExtraBody["chat_template_kwargs"])
	}
	if got := applied.ExtraBody["reasoning_effort"]; got != "low" {
		t.Errorf("reasoning_effort = %#v, want \"low\"", got)
	}
}
