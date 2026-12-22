package llm

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/config"
	llms "github.com/nocturnium/llm-go-sdk/v6"
)

type toolChoiceRecord struct {
	msgs []llms.Message
	opts *llms.CallOptions
}

type toolChoiceRejectingLLM struct {
	llms.LLM
	mu       sync.Mutex
	reject   error
	recorded []toolChoiceRecord
}

func (m *toolChoiceRejectingLLM) Model() string { return "salamander-dsv41" }

func (m *toolChoiceRejectingLLM) GenerateContent(_ context.Context, msgs []llms.Message, opts ...llms.CallOption) (*llms.Response, error) {
	applied := llms.ApplyOptions(opts...)
	cp := make([]llms.Message, len(msgs))
	copy(cp, msgs)
	m.mu.Lock()
	m.recorded = append(m.recorded, toolChoiceRecord{msgs: cp, opts: applied})
	m.mu.Unlock()
	if applied.ToolChoice != nil && (applied.ToolChoice.Mode == llms.ToolChoiceRequired || applied.ToolChoice.Mode == llms.ToolChoiceTool) {
		return nil, m.reject
	}
	return &llms.Response{ToolCalls: []llms.ToolCall{{
		ID: "call-1",
		Function: &llms.FunctionCall{
			Name:      "submit_findings",
			Arguments: `{"findings":[]}`,
		},
	}}}, nil
}

func TestToolChatDowngradesForcedToolChoiceAndLearnsPerClient(t *testing.T) {
	// Mutation: stop downgrading forced tool_choice on 400 and forced
	// submit_findings / submit_grades calls abort and drop findings.
	rejectErr := &llms.APIError{
		StatusCode: 400,
		Message:    `tool_choice "required" or a named function is not supported by this model`,
	}
	model := &toolChoiceRejectingLLM{reject: rejectErr}
	client := NewClientForTest(model, config.ModelSpec{Provider: "llamacpp", Model: "salamander-dsv41"})

	tools := []llms.Tool{
		{Type: "function", Function: &llms.FunctionDefinition{Name: "read_file"}},
		{Type: "function", Function: &llms.FunctionDefinition{Name: "submit_findings"}},
	}
	origMsgs := []llms.Message{
		{Role: llms.RoleSystem, Content: "You are a reviewer."},
		{Role: llms.RoleUser, Content: "Submit your findings now."},
	}

	resp, err := client.ToolChat(t.Context(), origMsgs, llms.WithTools(tools), llms.WithToolChoiceTool("submit_findings"))
	if err != nil {
		t.Fatalf("first ToolChat failed: %v", err)
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Function.Name != "submit_findings" {
		t.Fatalf("unexpected first response: %+v", resp)
	}
	if origMsgs[1].Content != "Submit your findings now." {
		t.Fatalf("caller message slice was mutated: %q", origMsgs[1].Content)
	}
	if !client.ForcedToolChoiceUnsupported() {
		t.Fatal("client did not record forcedToolChoiceUnsupported after 400")
	}

	// Second call on the same client should downgrade upfront without paying another 400.
	_, err = client.ToolChat(t.Context(), origMsgs, llms.WithTools(tools), llms.WithToolChoiceTool("submit_grades"))
	if err != nil {
		t.Fatalf("second ToolChat failed: %v", err)
	}

	if len(model.recorded) != 3 {
		t.Fatalf("requests sent = %d, want 3 (initial 400, auto retry, second call auto upfront)", len(model.recorded))
	}
	retry := model.recorded[1]
	if retry.opts.ToolChoice == nil || retry.opts.ToolChoice.Mode != llms.ToolChoiceAuto {
		t.Fatalf("retry ToolChoice = %+v, want auto", retry.opts.ToolChoice)
	}
	if len(retry.opts.Tools) != 2 {
		t.Fatalf("retry tools len = %d, want 2 intact for KV prefix cache", len(retry.opts.Tools))
	}
	if !strings.Contains(retry.msgs[1].Content, "Call only the submit_findings tool now.") {
		t.Fatalf("retry user turn missing directive: %q", retry.msgs[1].Content)
	}

	second := model.recorded[2]
	if second.opts.ToolChoice == nil || second.opts.ToolChoice.Mode != llms.ToolChoiceAuto {
		t.Fatalf("second call ToolChoice = %+v, want auto upfront", second.opts.ToolChoice)
	}
	if !strings.Contains(second.msgs[1].Content, "Call only the submit_grades tool now.") {
		t.Fatalf("second call user turn missing named directive: %q", second.msgs[1].Content)
	}
}

func TestToolChatDowngradesRequiredToolChoiceAfterToolMessage(t *testing.T) {
	model := &toolChoiceRejectingLLM{
		reject: errors.New(`HTTP 400: tool_choice "required" is not supported`),
	}
	client := NewClientForTest(model, config.ModelSpec{Provider: "llamacpp", Model: "dsv41"})
	tools := []llms.Tool{{Type: "function", Function: &llms.FunctionDefinition{Name: "submit_findings"}}}
	msgs := []llms.Message{
		{Role: llms.RoleUser, Content: "Review."},
		{Role: llms.RoleTool, ToolCallID: "c1", Content: "file body"},
	}

	if _, err := client.ToolChat(t.Context(), msgs, llms.WithTools(tools), llms.WithToolChoiceRequired()); err != nil {
		t.Fatalf("ToolChat with required failed: %v", err)
	}
	if len(model.recorded) != 2 {
		t.Fatalf("requests = %d, want 2", len(model.recorded))
	}
	retryMsgs := model.recorded[1].msgs
	if len(retryMsgs) != 3 || retryMsgs[2].Role != llms.RoleUser || !strings.Contains(retryMsgs[2].Content, "must respond with a tool call") {
		t.Fatalf("retry after RoleTool did not append user directive: %+v", retryMsgs)
	}
}

type stubTimeoutErr struct{}

func (stubTimeoutErr) Error() string   { return `tool_choice "required" is not supported (timeout)` }
func (stubTimeoutErr) Timeout() bool   { return true }
func (stubTimeoutErr) Temporary() bool { return true }

func TestRefusesForcedToolChoiceIgnoresTransientAndUnrelatedErrors(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil error", nil, false},
		{"salamander named/required refusal", &llms.APIError{StatusCode: 400, Message: `tool_choice "required" or a named function is not supported by this model`}, true},
		{"plain string refusal", errors.New(`API error (status 400): tool_choice must be "auto"`), true},
		{"rate limit 429", &llms.APIError{StatusCode: 429, Message: `tool_choice is not supported right now`}, false},
		{"server 500", &llms.APIError{StatusCode: 500, Message: `tool_choice is not supported`}, false},
		{"network timeout", stubTimeoutErr{}, false},
		{"unrelated 400", &llms.APIError{StatusCode: 400, Message: "invalid request parameters: max_tokens exceeds context"}, false},
		{"transient wording", errors.New("tool_choice request timed out"), false},
	}
	for _, tc := range cases {
		if got := RefusesForcedToolChoice(tc.err); got != tc.want {
			t.Errorf("%s: RefusesForcedToolChoice(%v) = %v, want %v", tc.name, tc.err, got, tc.want)
		}
	}

	// Auto tool_choice must never trigger RetryToolChoice even if error text mentions tool_choice.
	client := NewClientForTest(&toolChoiceRejectingLLM{}, config.ModelSpec{Provider: "llamacpp", Model: "dsv41"})
	if _, _, ok := client.RetryToolChoice(errors.New(`tool_choice "required" is not supported`), nil, []llms.CallOption{llms.WithToolChoiceAuto()}); ok {
		t.Fatal("RetryToolChoice fired when caller only asked for tool_choice=auto")
	}
	if client.ForcedToolChoiceUnsupported() {
		t.Fatal("client marked forcedToolChoiceUnsupported on auto call")
	}
}
