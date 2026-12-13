package llm

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	llms "github.com/nocturnium/llm-go-sdk/v6"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/telemetry"
)

func generations(rec *telemetry.Recorder) []telemetry.Recorded {
	var out []telemetry.Recorded
	for _, s := range rec.Spans() {
		if s.Kind == telemetry.KindGeneration {
			out = append(out, s)
		}
	}
	return out
}

func tracedClient(t *testing.T, inner llms.LLM, rec *telemetry.Recorder) *Client {
	t.Helper()
	c := NewClientForTest(inner, config.ModelSpec{Provider: "test", Model: "m"})
	c.UseTracer(rec)
	return c
}

func user(text string) []llms.Message { return []llms.Message{{Role: llms.RoleUser, Content: text}} }

func TestAModelCallExportsItsModelRoleTokensAndReportedCost(t *testing.T) {
	cost := 0.0042
	inner := &countingLLM{resp: llms.Response{Content: "answer", FinishReason: llms.FinishReasonStop,
		Usage: llms.Usage{PromptTokens: 100, CompletionTokens: 20, CacheReadTokens: 30, CacheCreationTokens: 10, ReasoningTokens: 5, Cost: &cost}}}
	rec := telemetry.NewRecorder(false)
	c := tracedClient(t, inner, rec)

	ctx := WithCallRole(t.Context(), "triage")
	if _, err := c.LLM.GenerateContent(ctx, user("p")); err != nil {
		t.Fatal(err)
	}
	gens := generations(rec)
	if len(gens) != 1 || !gens[0].Ended || gens[0].Err != nil {
		t.Fatalf("generations = %+v", gens)
	}
	a := gens[0].Attrs
	want := map[string]any{"gen_ai.request.model": "m", "gen_ai.system": "test", "gen_ai.provider.name": "test", "nitpick.role": "triage",
		"gen_ai.usage.input_tokens": 140, "gen_ai.usage.output_tokens": 20,
		"gen_ai.usage.cache_read.input_tokens":     30,
		"gen_ai.usage.cache_creation.input_tokens": 10,
		"gen_ai.usage.reasoning.output_tokens":     5,
		"nitpick.cost_usd":                         0.0042, "langfuse.observation.cost_details": `{"total":0.0042}`}
	for k, v := range want {
		if a[k] != v {
			t.Errorf("%s = %v, want %v", k, a[k], v)
		}
	}
	if _, ok := a["gen_ai.usage.reasoning_tokens"]; ok {
		t.Error("deprecated gen_ai.usage.reasoning_tokens must not be emitted")
	}
}

// Rule 11: a provider that reported no cost has an unknown cost, not a free
// request, and one that reported no usage has unknown tokens.
func TestAnUnreportedCostOrUsageIsLeftOutNotExportedAsZero(t *testing.T) {
	inner := &countingLLM{resp: llms.Response{Content: "answer", FinishReason: llms.FinishReasonStop}}
	rec := telemetry.NewRecorder(false)
	c := tracedClient(t, inner, rec)
	if _, err := c.LLM.GenerateContent(t.Context(), user("p")); err != nil {
		t.Fatal(err)
	}
	a := generations(rec)[0].Attrs
	for _, k := range []string{"nitpick.cost_usd", "langfuse.observation.cost_details", "gen_ai.usage.input_tokens", "gen_ai.usage.output_tokens"} {
		if v, ok := a[k]; ok {
			t.Errorf("%s = %v exported for a call that reported none", k, v)
		}
	}
	if a["nitpick.usage_reported"] != false {
		t.Errorf("usage_reported = %v, want false so a reader can tell unknown from zero", a["nitpick.usage_reported"])
	}

	// Usage with tokens but no cost keeps the tokens and still omits the cost.
	inner.resp.Usage = llms.Usage{PromptTokens: 9, CompletionTokens: 1}
	rec = telemetry.NewRecorder(false)
	c = tracedClient(t, inner, rec)
	_, _ = c.LLM.GenerateContent(t.Context(), user("p"))
	a = generations(rec)[0].Attrs
	if _, ok := a["nitpick.cost_usd"]; ok || a["gen_ai.usage.input_tokens"] != 9 {
		t.Errorf("attrs = %v, want tokens without cost", a)
	}
	if _, ok := a["langfuse.observation.cost_details"]; ok {
		t.Errorf("cost_details exported without a reported cost: %v", a)
	}
	for _, k := range []string{"gen_ai.usage.cache_read.input_tokens", "gen_ai.usage.cache_creation.input_tokens", "gen_ai.usage.reasoning.output_tokens"} {
		if v, ok := a[k]; ok {
			t.Errorf("%s = %v exported when zero", k, v)
		}
	}

	// A negative cost is invalid and must be omitted from both cost attributes.
	badCost := -0.5
	inner.resp.Usage = llms.Usage{PromptTokens: 9, CompletionTokens: 1, Cost: &badCost}
	rec = telemetry.NewRecorder(false)
	c = tracedClient(t, inner, rec)
	_, _ = c.LLM.GenerateContent(t.Context(), user("p"))
	a = generations(rec)[0].Attrs
	for _, k := range []string{"nitpick.cost_usd", "langfuse.observation.cost_details"} {
		if v, ok := a[k]; ok {
			t.Errorf("%s = %v exported for a negative cost", k, v)
		}
	}
}

func TestClientUseTracerPropagatesToFallbackAndPreservesSpecProvider(t *testing.T) {
	inner := &countingLLM{resp: llms.Response{Content: "ok", FinishReason: llms.FinishReasonStop,
		Usage: llms.Usage{PromptTokens: 5, CompletionTokens: 2}}}
	fb := NewClientForTest(inner, config.ModelSpec{Provider: "openrouter", Model: "fb-model"})
	primary := NewClientForTest(inner, config.ModelSpec{Provider: "openrouter", Model: "primary-model"})
	primary.fallback = fb
	rec := telemetry.NewRecorder(false)
	primary.UseTracer(rec)

	if _, err := fb.LLM.GenerateContent(t.Context(), user("p")); err != nil {
		t.Fatal(err)
	}
	gens := generations(rec)
	if len(gens) != 1 {
		t.Fatalf("got %d spans from fallback, want 1", len(gens))
	}
	if gens[0].Attrs["gen_ai.provider.name"] != "openrouter" || gens[0].Attrs["gen_ai.system"] != "openrouter" {
		t.Errorf("provider attrs = %v, want openrouter", gens[0].Attrs)
	}
}

func TestEachRetriedAttemptIsItsOwnGenerationSpan(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"private prompt text"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":12,"completion_tokens":5}}`))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("NITPICK_TEST_KEY", "not-a-real-key")
	retries := 1
	c, err := Build(config.ModelSpec{Provider: "openai", Model: "gpt-4o", BaseURL: srv.URL,
		APIKeyEnv: "NITPICK_TEST_KEY", MaxRetries: &retries, AllowPrivateEndpoint: true})
	if err != nil {
		t.Fatal(err)
	}
	rec := telemetry.NewRecorder(false)
	c.UseTracer(rec)
	if _, err := c.LLM.GenerateContent(t.Context(), user("private prompt text")); err != nil {
		t.Fatal(err)
	}
	gens := generations(rec)
	if len(gens) != 2 {
		t.Fatalf("got %d generation spans for a call retried once, want 2", len(gens))
	}
	if gens[0].Err == nil || gens[1].Err != nil {
		t.Fatalf("first attempt should be failed and second ok: %v / %v", gens[0].Err, gens[1].Err)
	}
	if strings.Contains(gens[0].Output, "private") || strings.Contains(gens[0].Input, "private") {
		t.Fatalf("content recorded with capture off: %+v", gens[0])
	}
}

func TestPromptAndAnswerAreExportedOnlyWhenContentCaptureIsOn(t *testing.T) {
	inner := &countingLLM{resp: llms.Response{Content: "THE-ANSWER", FinishReason: llms.FinishReasonStop,
		Usage: llms.Usage{PromptTokens: 1, CompletionTokens: 1}}}
	for _, capture := range []bool{true, false} {
		rec := telemetry.NewRecorder(capture)
		c := tracedClient(t, inner, rec)
		if _, err := c.LLM.GenerateContent(t.Context(), user("THE-PROMPT")); err != nil {
			t.Fatal(err)
		}
		g := generations(rec)[0]
		has := strings.Contains(g.Input, "THE-PROMPT") && g.Output == "THE-ANSWER"
		if has != capture {
			t.Errorf("capture=%v but content present=%v (%+v)", capture, has, g)
		}
	}
}

func TestAClientWithNoTracerOpensNoSpans(t *testing.T) {
	inner := &countingLLM{resp: llms.Response{Content: "x", FinishReason: llms.FinishReasonStop}}
	rec := telemetry.NewRecorder(true)
	c := NewClientForTest(inner, config.ModelSpec{Provider: "test", Model: "m"})
	c.ObserveCalls(func(CallRecord) {})
	if _, err := c.LLM.GenerateContent(t.Context(), user("p")); err != nil {
		t.Fatal(err)
	}
	if n := len(rec.Spans()); n != 0 {
		t.Fatalf("%d spans without a tracer", n)
	}
	// Detaching stops them too.
	c.UseTracer(rec)
	c.UseTracer(nil)
	_, _ = c.LLM.GenerateContent(t.Context(), user("p"))
	if n := len(rec.Spans()); n != 0 {
		t.Fatalf("%d spans after the tracer was detached", n)
	}
}

type hitLedger struct{ resp *llms.Response }

func (l hitLedger) Lookup(context.Context, string) (*llms.Response, bool) { return l.resp, true }
func (hitLedger) Record(context.Context, string, *llms.Response, bool)    {}

func TestALedgerHitIsAnEventAndNotAGeneration(t *testing.T) {
	inner := &countingLLM{resp: llms.Response{Content: "paid-for"}}
	rec := telemetry.NewRecorder(true)
	c := tracedClient(t, inner, rec)
	c.UseLedger(hitLedger{resp: &llms.Response{Content: "recorded", FinishReason: llms.FinishReasonStop}})

	got, err := c.LLM.GenerateContent(WithCallRole(t.Context(), "review"), user("p"))
	if err != nil || got.Content != "recorded" {
		t.Fatalf("got %+v, %v", got, err)
	}
	if inner.calls.Load() != 0 || len(generations(rec)) != 0 {
		t.Fatalf("a replayed answer reached the model: calls=%d generations=%d", inner.calls.Load(), len(generations(rec)))
	}
	spans := rec.Spans()
	if len(spans) != 1 || spans[0].Kind != telemetry.KindEvent || spans[0].Attrs["nitpick.cache"] != "ledger" {
		t.Fatalf("spans = %+v", spans)
	}
}

func TestAReplayCacheHitIsAnEventAndTheFirstPurchaseIsAGeneration(t *testing.T) {
	inner := &countingLLM{resp: llms.Response{Content: "answer", FinishReason: llms.FinishReasonStop,
		Usage: llms.Usage{PromptTokens: 3, CompletionTokens: 1}}}
	dir := t.TempDir()
	rec := telemetry.NewRecorder(false)

	observed := &observedLLM{inner: inner, model: "m"}
	replay := newReplayLLM(observed, dir)
	c := NewClientForTest(replay, config.ModelSpec{Provider: "test", Model: "m"})
	c.observed, c.replay = observed, replay
	c.UseTracer(rec)

	for i := 0; i < 2; i++ {
		if _, err := replay.GenerateContent(t.Context(), user("same")); err != nil {
			t.Fatal(err)
		}
	}
	if inner.calls.Load() != 1 {
		t.Fatalf("provider called %d times", inner.calls.Load())
	}
	var gens, events int
	for _, s := range rec.Spans() {
		switch s.Kind {
		case telemetry.KindGeneration:
			gens++
		case telemetry.KindEvent:
			events++
			if s.Attrs["nitpick.cache"] != "replay" {
				t.Errorf("event = %+v", s)
			}
		}
	}
	if gens != 1 || events != 1 {
		t.Fatalf("generations=%d events=%d, want 1 and 1", gens, events)
	}
}

func TestARouteClientBuiltAfterTheTracerIsTracedToo(t *testing.T) {
	rec := telemetry.NewRecorder(false)
	inner := &countingLLM{resp: llms.Response{Content: "x", FinishReason: llms.FinishReasonStop}}
	review := NewClientForTest(inner, config.ModelSpec{Provider: "test", Model: "review"})
	roles := &Roles{Review: review, Build: func(spec config.ModelSpec) (*Client, error) {
		return NewClientForTest(inner, spec), nil
	}}
	roles.UseTracer(rec)

	route, err := roles.For(config.ModelSpec{Provider: "test", Model: "route"})
	if err != nil {
		t.Fatal(err)
	}
	if route == review {
		t.Fatal("route shared the review client; the test would not exercise a later build")
	}
	if _, err := route.LLM.GenerateContent(t.Context(), user("p")); err != nil {
		t.Fatal(err)
	}
	if _, err := review.LLM.GenerateContent(t.Context(), user("p")); err != nil {
		t.Fatal(err)
	}
	if n := len(generations(rec)); n != 2 {
		t.Fatalf("%d generations for two traced clients, want 2", n)
	}
}
