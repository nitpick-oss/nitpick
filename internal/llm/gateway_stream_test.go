package llm

import (
	"context"
	"errors"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/config"
	llms "github.com/nocturnium/llm-go-sdk/v6"
)

// scriptedStream is a provider that can only be asked for a stream. A call to its one-piece path fails the
// test, so a wrapper that did not stream cannot pass by accident.
type scriptedStream struct {
	tb      testing.TB
	chunks  []llms.StreamChunk
	openErr error
}

func (s scriptedStream) GenerateContent(context.Context, []llms.Message, ...llms.CallOption) (*llms.Response, error) {
	s.tb.Helper()
	s.tb.Error("the one-piece path was used; a call through the gateway must be a stream")
	return nil, errors.New("not scripted")
}

func (s scriptedStream) Stream(context.Context, []llms.Message, ...llms.CallOption) (<-chan llms.StreamChunk, error) {
	if s.openErr != nil {
		return nil, s.openErr
	}
	ch := make(chan llms.StreamChunk, len(s.chunks))
	for _, c := range s.chunks {
		ch <- c
	}
	close(ch)
	return ch, nil
}

func (scriptedStream) Provider() llms.Provider { return "openai" }
func (scriptedStream) Model() string           { return "m" }

func askStreamed(tb testing.TB, s scriptedStream) (*llms.Response, error) {
	tb.Helper()
	s.tb = tb
	return streamed{s}.GenerateContent(context.Background(), []llms.Message{{Role: llms.RoleUser, Content: "x"}})
}

func TestAStreamedAnswerIsPutBackTogetherWithEverythingTheOneBodyAnswerCarries(t *testing.T) {
	cost := 0.0042
	calls := []llms.ToolCall{{ID: "call_1", Type: "function", Function: &llms.FunctionCall{Name: "lookup", Arguments: `{"q":"x"}`}, Signature: "tool-sig"}}
	resp, err := askStreamed(t, scriptedStream{chunks: []llms.StreamChunk{
		{Content: "hel"},
		{Reasoning: &llms.ReasoningContent{Content: "think "}},
		{Content: "lo", Reasoning: &llms.ReasoningContent{Content: "hard", Signature: "sig-1", Tokens: 7, Provider: "anthropic", Model: "claude"}},
		{Done: true, FinishReason: llms.FinishReasonToolCalls, ToolCalls: calls, ServiceTier: "flex", Provider: "openai", Model: "m", ModelVersion: "m-2026", Adjustments: []string{"a"},
			Usage: &llms.Usage{PromptTokens: 5, CompletionTokens: 3, TotalTokens: 8, CacheReadTokens: 2, ReasoningTokens: 1, Cost: &cost}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Content != "hello" {
		t.Errorf("content = %q, want the chunks joined", resp.Content)
	}
	if resp.Reasoning == nil || resp.Reasoning.Content != "think hard" || resp.Reasoning.Signature != "sig-1" || resp.Reasoning.Tokens != 7 || resp.Reasoning.Provider != "anthropic" {
		t.Errorf("reasoning = %+v, want the text joined and the signature, tokens and provenance kept", resp.Reasoning)
	}
	if resp.FinishReason != llms.FinishReasonToolCalls || len(resp.ToolCalls) != 1 || resp.ToolCalls[0].ID != "call_1" || resp.ToolCalls[0].Signature != "tool-sig" || resp.ToolCalls[0].Function.Arguments != `{"q":"x"}` {
		t.Errorf("finish %q, tool calls %+v", resp.FinishReason, resp.ToolCalls)
	}
	if resp.Usage.PromptTokens != 5 || resp.Usage.CacheReadTokens != 2 || resp.Usage.ReasoningTokens != 1 || resp.Usage.Cost == nil || *resp.Usage.Cost != cost {
		t.Errorf("usage = %+v, want the counts and the cost the gateway charged", resp.Usage)
	}
	if resp.ServiceTier != "flex" || resp.Provider != "openai" || resp.Model != "m" || resp.ModelVersion != "m-2026" || len(resp.Adjustments) != 1 {
		t.Errorf("metadata = %+v", resp)
	}
}

func TestAStreamThatEndsWithoutItsFinalChunkIsAnErrorAndNotAShortAnswer(t *testing.T) {
	resp, err := askStreamed(t, scriptedStream{chunks: []llms.StreamChunk{{Content: "half of an ans"}}})
	if !errors.Is(err, llms.ErrIncompleteResponse) {
		t.Fatalf("err = %v, want an incomplete response", err)
	}
	if resp != nil {
		t.Errorf("a cut stream returned %+v, a caller would take the half for the whole", resp)
	}
}

func TestAnErrorInTheMiddleOfAStreamIsReturnedAndThePartialAnswerIsNot(t *testing.T) {
	boom := errors.New("the provider's stream broke before it finished")
	resp, err := askStreamed(t, scriptedStream{chunks: []llms.StreamChunk{{Content: "par"}, {Error: boom}}})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the stream's error", err)
	}
	if resp != nil {
		t.Errorf("an errored stream returned %+v", resp)
	}
}

func TestAStreamThatCannotBeOpenedFailsWithTheErrorItWasGiven(t *testing.T) {
	refused := &llms.APIError{StatusCode: 402, Code: "budget_exceeded", Message: "over the day cap"}
	_, err := askStreamed(t, scriptedStream{openErr: refused})
	if got, ok := AsBudgetRefusal(err); !ok || got.Message != "over the day cap" {
		t.Fatalf("err = %v, want it still classified as the server's spend cap refusing", err)
	}
}

func TestAStreamedClientCanBeUnwrappedToTheClientItWraps(t *testing.T) {
	inner := scriptedStream{}
	var w llms.Wrapper = streamed{inner}
	if _, ok := w.Unwrap().(scriptedStream); !ok {
		t.Errorf("Unwrap = %T, want the wrapped provider", w.Unwrap())
	}
}

func TestARoutedCallIsSentAsAStreamAndComesBackAsOneAnswerWithTheCostTheGatewayCharged(t *testing.T) {
	g := newFakeGateway(t, okAnswer)
	ctx := WithGateway(t.Context(), routeTo(g, "npt_signin_token"))
	resp, err := generate(ctx, t, config.ModelSpec{Provider: "openrouter", Model: "anthropic/claude-sonnet-4"})
	if err != nil {
		t.Fatal(err)
	}
	if g.bodies[0]["stream"] != true {
		t.Errorf("stream = %v, want true: a call that waits in silence is cut by a proxy in front of the server", g.bodies[0]["stream"])
	}
	if resp.Content != "hello" || resp.FinishReason != llms.FinishReasonStop {
		t.Errorf("answer = %q (%s), want the two chunks joined", resp.Content, resp.FinishReason)
	}
	if resp.Usage.Cost == nil || *resp.Usage.Cost != 0.0042 || resp.Usage.PromptTokens != 5 {
		t.Errorf("usage = %+v, want the cost the gateway put on the last chunk", resp.Usage)
	}
}

func TestACallerWhoCancelsDuringAStreamIsToldItCancelledAndNotThatTheStreamWasShort(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	s := scriptedStream{tb: t}
	s.chunks = nil
	// The provider's pump closes the channel without a final chunk when the caller's context ends.
	cancel()
	_, err := streamed{s}.GenerateContent(ctx, []llms.Message{{Role: llms.RoleUser, Content: "x"}})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want the cancellation", err)
	}
	if errors.Is(err, llms.ErrIncompleteResponse) {
		t.Errorf("a cancelled call was reported as a short stream: %v", err)
	}
}
