package llm

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	llms "github.com/nocturnium/llm-go-sdk/v6"
)

type stubTraceLLM struct {
	resp *llms.Response
	err  error
}

func (s *stubTraceLLM) Provider() llms.Provider { return "openai" }
func (s *stubTraceLLM) Model() string           { return "test-model" }
func (s *stubTraceLLM) GenerateContent(_ context.Context, _ []llms.Message, _ ...llms.CallOption) (*llms.Response, error) {
	return s.resp, s.err
}
func (s *stubTraceLLM) Stream(_ context.Context, _ []llms.Message, _ ...llms.CallOption) (<-chan llms.StreamChunk, error) {
	return nil, errors.New("not implemented")
}

func TestTraceDumpWritesMessagesToolsAndResponse(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(EnvTraceDir, dir)

	stub := &stubTraceLLM{
		resp: &llms.Response{
			Content:      "checking definition",
			FinishReason: llms.FinishReasonToolCalls,
			Reasoning:    &llms.ReasoningContent{Content: "inspecting callee first"},
			ToolCalls: []llms.ToolCall{{
				ID:   "call_1",
				Type: "function",
				Function: &llms.FunctionCall{
					Name:      "goto_definition",
					Arguments: `{"symbol":"Foo","path":"a.go"}`,
				},
			}},
			Usage: llms.Usage{PromptTokens: 120, CompletionTokens: 45, ReasoningTokens: 20},
		},
	}
	obs := &observedLLM{inner: stub, provider: "openrouter", model: "neon"}
	ctx := WithCallRole(context.Background(), "deep_critique")
	msgs := []llms.Message{
		{Role: llms.RoleSystem, Content: "grade comments"},
		{Role: llms.RoleUser, Content: "[1] a.go:10"},
	}
	tools := []llms.Tool{{
		Type: "function",
		Function: &llms.FunctionDefinition{
			Name:        "goto_definition",
			Description: "Resolve symbol definition",
		},
	}}
	temp := 0.0
	resp, err := obs.GenerateContent(ctx, msgs,
		llms.WithTools(tools),
		llms.WithToolChoiceAuto(),
		llms.WithTemperature(temp),
		llms.WithMaxTokens(4096),
		llms.WithReasoningEffort(llms.ReasoningEffortHigh),
	)
	if err != nil || resp == nil {
		t.Fatalf("GenerateContent failed: resp=%v err=%v", resp, err)
	}

	raw, err := os.ReadFile(filepath.Join(dir, "traces.jsonl"))
	if err != nil {
		t.Fatalf("read traces.jsonl: %v", err)
	}
	var rec TraceRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatalf("unmarshal trace record: %v", err)
	}
	if rec.Provider != "openrouter" || rec.Model != "neon" || rec.Role != "deep_critique" {
		t.Fatalf("unexpected metadata: %+v", rec)
	}
	if len(rec.Messages) != 2 || len(rec.Tools) != 1 || rec.Tools[0].Function.Name != "goto_definition" {
		t.Fatalf("missing messages/tools in trace: %+v", rec)
	}
	if rec.ToolChoice == nil || rec.ToolChoice.Mode != llms.ToolChoiceAuto {
		t.Fatalf("tool_choice = %+v, want auto", rec.ToolChoice)
	}
	if rec.Temperature == nil || *rec.Temperature != 0.0 || rec.MaxTokens == nil || *rec.MaxTokens != 4096 {
		t.Fatalf("sampling options lost: temp=%v max_tokens=%v", rec.Temperature, rec.MaxTokens)
	}
	if rec.Reasoning == nil || rec.Reasoning.Effort != llms.ReasoningEffortHigh {
		t.Fatalf("reasoning option lost: %+v", rec.Reasoning)
	}
	if rec.Response == nil || len(rec.Response.ToolCalls) != 1 || rec.Response.ReasoningText() != "inspecting callee first" {
		t.Fatalf("response tool_calls/reasoning lost: %+v", rec.Response)
	}
}

func TestTraceDumpRecordsErrorsAndAppendsMultipleLines(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(EnvTraceDir, dir)

	obs := &observedLLM{
		inner:    &stubTraceLLM{err: errors.New("upstream 503")},
		provider: "openai",
		model:    "muse-v3",
	}
	for range 2 {
		_, _ = obs.GenerateContent(WithCallRole(context.Background(), "deep_review"), []llms.Message{{Role: llms.RoleUser, Content: "hi"}})
	}

	f, err := os.Open(filepath.Join(dir, "traces.jsonl"))
	if err != nil {
		t.Fatalf("open traces.jsonl: %v", err)
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	count := 0
	for sc.Scan() {
		var rec TraceRecord
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			t.Fatalf("line %d invalid JSON: %v", count, err)
		}
		if rec.Error != "upstream 503" {
			t.Fatalf("line %d error = %q, want upstream 503", count, rec.Error)
		}
		count++
	}
	if count != 2 {
		t.Fatalf("lines = %d, want 2", count)
	}
}

func TestTraceDumpDisabledWhenEnvUnset(t *testing.T) {
	t.Setenv(EnvTraceDir, "")
	dir := t.TempDir()
	obs := &observedLLM{
		inner:    &stubTraceLLM{resp: &llms.Response{Content: "ok"}},
		provider: "openai",
		model:    "muse-v3",
	}
	if _, err := obs.GenerateContent(context.Background(), []llms.Message{{Role: llms.RoleUser, Content: "hi"}}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("unexpected files created when NITPICK_TRACE_DIR is unset: entries=%d err=%v", len(entries), err)
	}
}
