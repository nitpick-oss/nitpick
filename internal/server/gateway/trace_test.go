package gateway

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
	"github.com/nitpick-oss/nitpick/internal/server"
	"github.com/nitpick-oss/nitpick/internal/telemetry"
)

const secretInPrompt = "sk-proj-abcdefghijklmnopqrstuvwxyz0123456789ABCD"

func tracedTracer(capture bool) (telemetry.Tracer, *tracetest.InMemoryExporter) {
	exp := tracetest.NewInMemoryExporter()
	cfg := config.DefaultObservability()
	cfg.Enabled, cfg.CaptureContent = true, capture
	return telemetry.BuildWith(cfg, exp), exp
}

func attrs(t *testing.T, exp *tracetest.InMemoryExporter) map[string]attribute.Value {
	t.Helper()
	spans := exp.GetSpans()
	if len(spans) != 1 {
		t.Fatalf("got %d spans, want exactly one per call", len(spans))
	}
	out := map[string]attribute.Value{}
	for _, kv := range spans[0].Attributes {
		out[string(kv.Key)] = kv.Value
	}
	return out
}

func TestEveryProxiedCallEmitsOneGenerationSpan(t *testing.T) {
	sse := func(chunks, usage string) func(testing.TB) *upstream {
		return sseUpstream([]string{chunks}, usage)
	}
	cases := []struct {
		name    string
		up      func(testing.TB) *upstream
		path    string
		extra   map[string]any
		capture bool
		status  int
		want    map[string]any
		absent  []string
		input   string
		output  string
	}{
		{
			name: "a plain success carries usage, cost, price source and the caller's hash", up: answers(1000, 500, ""),
			path: "/v1/gateway/chat/completions", status: 200,
			want: map[string]any{
				"gen_ai.operation.name": "chat", "gen_ai.request.model": "fake-model", "nitpick.alias": gatewayModel,
				"nitpick.provider": "local", "gen_ai.usage.input_tokens": int64(1000), "gen_ai.usage.output_tokens": int64(500),
				"nitpick.price_source": "admin", "nitpick.outcome": OutcomeOK, "http.response.status_code": int64(200), "nitpick.stream": false,
				"langfuse.observation.cost_details": `{"input":0.001,"output":0.001,"total":0.002}`,
			},
			absent: []string{"nitpick.error_code", "nitpick.time_to_first_token_ms", "gen_ai.input.messages", "gen_ai.output.messages"},
		},
		{
			name: "an upstream reported cost exports total cost details without fabricated parts",
			up:   answers(1000, 500, `,"cost":0.0035`),
			path: "/v1/gateway/chat/completions", status: 200,
			want: map[string]any{
				"nitpick.price_source":              SourceReported,
				"nitpick.cost_usd":                  0.0035,
				"langfuse.observation.cost_details": `{"total":0.0035}`,
			},
		},
		{
			name: "an embedding is named for its operation", up: newEmbeddingUpstream,
			path: "/v1/gateway/embeddings", status: 200,
			want:   map[string]any{"langfuse.observation.type": "embedding", "gen_ai.operation.name": "embeddings", "gen_ai.usage.input_tokens": int64(7), "gen_ai.usage.output_tokens": int64(0)},
			absent: []string{"gen_ai.output.messages", "gen_ai.usage.cache_read.input_tokens"},
		},
		{
			name: "an upstream refusal is an error span with the code and no usage", up: refusing(http.StatusBadRequest),
			path: "/v1/gateway/chat/completions", status: 400,
			want:   map[string]any{"nitpick.error_code": "provider_rejected", "http.response.status_code": int64(400)},
			absent: []string{"gen_ai.usage.input_tokens", "nitpick.cost_usd", "langfuse.observation.cost_details"},
		},
		{
			name: "an upstream outage keeps its status", up: refusing(http.StatusServiceUnavailable),
			path: "/v1/gateway/chat/completions", status: 503,
			want: map[string]any{"nitpick.error_code": "provider_busy", "http.response.status_code": int64(503)},
		},
		{
			name: "a stream records time to first token and the final usage",
			up:   sse(`{"choices":[{"delta":{"content":"hel"}}]}`, `{"choices":[],"usage":{"prompt_tokens":40,"completion_tokens":9}}`),
			path: "/v1/gateway/chat/completions", extra: map[string]any{"stream": true}, status: 200,
			want: map[string]any{
				"nitpick.stream": true, "gen_ai.usage.input_tokens": int64(40), "gen_ai.usage.output_tokens": int64(9),
				"nitpick.outcome": OutcomeOK, "langfuse.observation.cost_details": `{"input":0.00004,"output":0.000018,"total":0.000058}`,
			},
		},
		{
			name: "a stream with no usage is charged its reservation and says so",
			up:   sse(`{"choices":[{"delta":{"content":"hel"}}]}`, ""),
			path: "/v1/gateway/chat/completions", extra: map[string]any{"stream": true}, status: 200,
			want:   map[string]any{"nitpick.outcome": OutcomeEstimated, "nitpick.usage_reported": false},
			absent: []string{"gen_ai.usage.input_tokens"},
		},
		{
			name: "capture on keeps the prompt and answer, redacted", up: answers(10, 10, ""),
			path: "/v1/gateway/chat/completions", extra: map[string]any{"messages": []map[string]string{{"role": "user", "content": "key " + secretInPrompt}}},
			capture: true, status: 200, input: "key", output: "ok",
		},
		{
			name: "capture on keeps a streamed answer", up: sse(`{"choices":[{"delta":{"content":"hel"}}]}`, `{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`),
			path: "/v1/gateway/chat/completions", extra: map[string]any{"stream": true}, capture: true, status: 200, input: "messages", output: "hel",
		},
		{
			name: "capture off keeps neither", up: answers(10, 10, ""),
			path: "/v1/gateway/chat/completions", status: 200,
			absent: []string{"gen_ai.input.messages", "gen_ai.output.messages"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			eachGateway(t, c.up, cheap, func(t *databasetest.Sub, g *gwSite) {
				tr, exp := tracedTracer(c.capture)
				comp := NewComponent(g.rig.store, tokenStub{tok: server.MachineToken{Name: "t", Role: string(RoleUse), ID: 9, Owner: "oidc:ana"}}).WithTracer(tr)
				body := chatBody("hello", c.extra)
				if strings.HasSuffix(c.path, "embeddings") {
					body = map[string]any{"model": gatewayModel, "input": "hello"}
				}
				h := comp.chat
				if strings.HasSuffix(c.path, "embeddings") {
					h = comp.embeddings
				}
				req := httptest.NewRequest("POST", c.path, bytes.NewReader(mustJSON(body)))
				req.Header.Set("Authorization", "Bearer anything")
				rec := httptest.NewRecorder()
				h(rec, req)
				if rec.Code != c.status {
					t.Fatalf("status = %d, want %d: %s", rec.Code, c.status, rec.Body)
				}
				got := attrs(t.T, exp)
				for k, want := range c.want {
					v, ok := got[k]
					if !ok || v.AsInterface() != want {
						t.Errorf("%s = %v (present %v), want %v", k, v.AsInterface(), ok, want)
					}
				}
				for _, k := range c.absent {
					if _, ok := got[k]; ok {
						t.Errorf("%s is on the span, want it absent", k)
					}
				}
				if c.input != "" {
					in, out := got["gen_ai.input.messages"].AsString(), got["gen_ai.output.messages"].AsString()
					if !strings.Contains(in, c.input) || !strings.Contains(out, c.output) {
						t.Errorf("content = %q / %q, want %q / %q", in, out, c.input, c.output)
					}
					if strings.Contains(in, secretInPrompt) {
						t.Error("a secret in the prompt reached the span unredacted")
					}
				}
				if want := subjectHash("oidc:ana"); got["nitpick.caller"].AsString() != want || got["user.id"].AsString() != want || strings.Contains(got["nitpick.caller"].AsString(), "ana") {
					t.Errorf("nitpick.caller / user.id = %q / %q, want the hash %q", got["nitpick.caller"].AsString(), got["user.id"].AsString(), want)
				}
				if c.extra["stream"] == true && c.want["nitpick.outcome"] == OutcomeOK {
					if _, ok := got["nitpick.time_to_first_token_ms"]; !ok {
						t.Error("a stream that sent text has no time to first token")
					}
					if _, ok := got["langfuse.observation.completion_start_time"]; !ok {
						t.Error("a stream that sent text has no completion_start_time")
					}
				}
				if c.want["nitpick.outcome"] == OutcomeEstimated {
					details := got["langfuse.observation.cost_details"].AsString()
					if !strings.HasPrefix(details, `{"total":`) || strings.Contains(details, `"input"`) {
						t.Errorf("estimated cost_details = %q, want total only", details)
					}
				}
				if c.status >= 400 && exp.GetSpans()[0].Status.Code.String() != "Error" {
					t.Errorf("status = %s, want Error", exp.GetSpans()[0].Status.Code)
				}
			})
		})
	}
}

func TestACallThatNeverReachedAModelIsNotAGeneration(t *testing.T) {
	eachGateway(t, answers(1, 1, ""), cheap, func(t *databasetest.Sub, g *gwSite) {
		tr, exp := tracedTracer(true)
		comp := NewComponent(g.rig.store, tokenStub{tok: server.MachineToken{Name: "t", Role: string(RoleUse), ID: 9, Owner: "oidc:ana"}}).WithTracer(tr)
		for name, body := range map[string]string{"unknown model": `{"model":"nope","messages":[]}`, "bad json": `{`} {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest("POST", "/v1/gateway/chat/completions", strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer anything")
			comp.chat(rec, req)
			if rec.Code < 400 {
				t.Fatalf("%s: status = %d, want a refusal", name, rec.Code)
			}
		}
		if n := len(exp.GetSpans()); n != 0 {
			t.Errorf("%d spans for calls that named no routable model, want none", n)
		}
	})
}

func TestWithNoTracerTheProxyEmitsNothingAndStillAnswers(t *testing.T) {
	for name, tr := range map[string]telemetry.Tracer{"nil": nil, "noop": telemetry.Noop()} {
		t.Run(name, func(t *testing.T) {
			eachGateway(t, answers(10, 10, ""), cheap, func(t *databasetest.Sub, g *gwSite) {
				comp := NewComponent(g.rig.store, tokenStub{tok: server.MachineToken{Name: "t", Role: string(RoleUse), ID: 9, Owner: "oidc:ana"}}).WithTracer(tr)
				req := httptest.NewRequest("POST", "/v1/gateway/chat/completions", bytes.NewReader(mustJSON(chatBody("x", nil))))
				req.Header.Set("Authorization", "Bearer anything")
				rec := httptest.NewRecorder()
				comp.chat(rec, req)
				if rec.Code != 200 {
					t.Errorf("status = %d, want 200 with tracing off", rec.Code)
				}
			})
		})
	}
}

func TestACallerIsHashedAndNeverNamed(t *testing.T) {
	a, b := subjectHash("oidc:ana"), subjectHash("oidc:bob")
	if a == b || a != subjectHash("oidc:ana") {
		t.Errorf("hashes %q and %q: want stable per person and different between people", a, b)
	}
	if strings.Contains(a, "ana") || len(a) != 16 {
		t.Errorf("hash %q must not contain the subject and must be 16 hex characters", a)
	}
}

func newEmbeddingUpstream(tb testing.TB) *upstream {
	tb.Helper()
	return newUpstream(tb, func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"embedding":[0.1]}],"usage":{"prompt_tokens":7,"total_tokens":7}}`))
	})
}

func refusing(status int) func(testing.TB) *upstream {
	return func(tb testing.TB) *upstream {
		tb.Helper()
		return newUpstream(tb, func(w http.ResponseWriter, _ *http.Request, _ []byte) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":{"message":"boom for acct-1"}}`))
		})
	}
}

func TestABudgetRefusalIsASpanWithNoSpend(t *testing.T) {
	eachGateway(t, answers(10, 10, ""), &Card{Input: 0, Output: 1000}, func(t *databasetest.Sub, g *gwSite) {
		setBudget(t, g.rig, ScopePerson, "oidc:ana", WindowDay, 0.001)
		tr, exp := tracedTracer(false)
		comp := NewComponent(g.rig.store, tokenStub{tok: server.MachineToken{Name: "t", Role: string(RoleUse), ID: 9, Owner: "oidc:ana"}}).WithTracer(tr)
		req := httptest.NewRequest("POST", "/v1/gateway/chat/completions", bytes.NewReader(mustJSON(chatBody("x", nil))))
		req.Header.Set("Authorization", "Bearer anything")
		rec := httptest.NewRecorder()
		comp.chat(rec, req)
		if rec.Code != StatusOverBudget {
			t.Fatalf("status = %d, want %d", rec.Code, StatusOverBudget)
		}
		got := attrs(t.T, exp)
		if got["nitpick.error_code"].AsString() != "budget_exceeded" {
			t.Errorf("error_code = %q, want budget_exceeded", got["nitpick.error_code"].AsString())
		}
		if _, ok := got["nitpick.cost_usd"]; ok {
			t.Error("a refused call has a cost on its span")
		}
		if _, ok := got["langfuse.observation.cost_details"]; ok {
			t.Error("a refused call has cost_details on its span")
		}
	})
}

func TestGatewaySpanExportsCacheCostBreakdownAndCacheCreationTokens(t *testing.T) {
	card := &Card{Input: 1, Output: 2, CacheRead: 0.1, CacheWrite: 0.5}
	extra := `,"prompt_tokens_details":{"cached_tokens":200,"cache_write_tokens":100}`
	eachGateway(t, answers(1000, 500, extra), card, func(t *databasetest.Sub, g *gwSite) {
		tr, exp := tracedTracer(false)
		comp := NewComponent(g.rig.store, tokenStub{tok: server.MachineToken{Name: "t", Role: string(RoleUse), ID: 9, Owner: "oidc:ana"}}).WithTracer(tr)
		req := httptest.NewRequest("POST", "/v1/gateway/chat/completions", bytes.NewReader(mustJSON(chatBody("hello", nil))))
		req.Header.Set("Authorization", "Bearer anything")
		rec := httptest.NewRecorder()
		comp.chat(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", rec.Code, rec.Body)
		}
		got := attrs(t.T, exp)
		if got["gen_ai.usage.input_tokens"].AsInt64() != 1000 {
			t.Errorf("input_tokens = %v, want 1000", got["gen_ai.usage.input_tokens"].AsInterface())
		}
		if got["gen_ai.usage.cache_read.input_tokens"].AsInt64() != 200 {
			t.Errorf("cache_read = %v, want 200", got["gen_ai.usage.cache_read.input_tokens"].AsInterface())
		}
		if got["gen_ai.usage.cache_creation.input_tokens"].AsInt64() != 100 {
			t.Errorf("cache_creation = %v, want 100", got["gen_ai.usage.cache_creation.input_tokens"].AsInterface())
		}
		want := `{"cache_creation":0.00005,"cache_read":0.00002,"input":0.0007,"output":0.001,"total":0.00177}`
		if got["langfuse.observation.cost_details"].AsString() != want {
			t.Errorf("cost_details = %q, want %q", got["langfuse.observation.cost_details"].AsString(), want)
		}
	})
}

func TestCallSpanFinishExportsCostDetailsForCardReportedAndEstimated(t *testing.T) {
	cases := []struct {
		name           string
		paid           *settled
		wantDetails    string
		wantCacheWrite int64
	}{
		{
			name: "card pricing exports per-category breakdown and total",
			paid: &settled{
				usage:   Usage{Input: 700, Output: 500, CacheRead: 200, CacheWrite: 100},
				cost:    Money(1770),
				card:    &Card{Input: 1, Output: 2, CacheRead: 0.1, CacheWrite: 0.5},
				source:  SourceAdmin,
				outcome: OutcomeOK,
			},
			wantDetails:    `{"cache_creation":0.00005,"cache_read":0.00002,"input":0.0007,"output":0.001,"total":0.00177}`,
			wantCacheWrite: 100,
		},
		{
			name: "reported cost exports total only",
			paid: &settled{
				usage:   Usage{Input: 1000, Output: 500},
				cost:    Money(3500),
				source:  SourceReported,
				outcome: OutcomeOK,
			},
			wantDetails: `{"total":0.0035}`,
		},
		{
			name: "estimated call exports total only without token usage",
			paid: &settled{
				cost:    Money(9000),
				source:  SourceNone,
				outcome: OutcomeEstimated,
			},
			wantDetails: `{"total":0.009}`,
		},
		{
			name: "unsettled call exports no cost_details",
			paid: nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tr, exp := tracedTracer(false)
			comp := (&Component{}).WithTracer(tr)
			cl := &call{
				who:   caller{Subject: "oidc:ana"},
				route: Route{Kind: KindCustom, UpstreamModel: "~deepseek/deepseek-flash-latest", Alias: "deepseek-flash-latest", Provider: "or"},
				kind:  "chat",
			}
			sp := comp.startSpan(t.Context(), cl)
			sp.finish(http.StatusOK, "", tc.paid, nil, "", "", "deepseek-v4", "stop")
			got := attrs(t, exp)
			if got["gen_ai.response.model"].AsString() != "deepseek-v4" || got["gen_ai.response.finish_reasons"].AsString() != "stop" {
				t.Errorf("response meta = %v / %v", got["gen_ai.response.model"].AsInterface(), got["gen_ai.response.finish_reasons"].AsInterface())
			}
			if tc.wantDetails == "" {
				if _, ok := got["langfuse.observation.cost_details"]; ok {
					t.Errorf("unexpected cost_details = %q", got["langfuse.observation.cost_details"].AsString())
				}
				return
			}
			if got["langfuse.observation.cost_details"].AsString() != tc.wantDetails {
				t.Errorf("cost_details = %q, want %q", got["langfuse.observation.cost_details"].AsString(), tc.wantDetails)
			}
			if tc.wantCacheWrite > 0 {
				if got["gen_ai.usage.cache_creation.input_tokens"].AsInt64() != tc.wantCacheWrite {
					t.Errorf("cache_creation = %v, want %d", got["gen_ai.usage.cache_creation.input_tokens"].AsInterface(), tc.wantCacheWrite)
				}
			} else if _, ok := got["gen_ai.usage.cache_creation.input_tokens"]; ok {
				t.Errorf("unexpected cache_creation = %v", got["gen_ai.usage.cache_creation.input_tokens"].AsInterface())
			}
		})
	}
}

func TestGatewayUsageParsingTierScalingAndSSEHelpers(t *testing.T) {
	u := usageOf(usageBody{
		PromptTokens:         1000,
		CompletionTokens:     250,
		PromptCacheHitTokens: 400,
		CompletionDetails: &struct {
			Reasoning int `json:"reasoning_tokens"`
		}{Reasoning: 80},
	})
	if u.Input != 600 || u.CacheRead != 400 || u.Output != 250 || u.Reasoning != 80 {
		t.Fatalf("DeepSeek/reasoning usage = %+v", u)
	}
	neg := usageOf(usageBody{
		PromptTokens:     -10,
		CompletionTokens: -5,
		PromptDetails: &struct {
			Cached     int `json:"cached_tokens"`
			CacheWrite int `json:"cache_write_tokens"`
		}{Cached: -3, CacheWrite: -2},
	})
	if neg != (Usage{}) {
		t.Fatalf("negative usage was not clamped to zero: %+v", neg)
	}

	comp := &Component{}
	cl := &call{
		route: Route{Price: Card{Input: 1, Output: 2}, PriceSource: SourceAdmin},
		kind:  "chat",
		tier:  2,
	}
	_, cost, _, outcome := comp.priced(cl, &usageBody{PromptTokens: 1000, CompletionTokens: 500})
	if outcome != OutcomeOK || cost != 4000 {
		t.Fatalf("tier=2 priced = (%d, %s), want (4000, ok)", cost, outcome)
	}

	if rest, ok := sseData([]byte(`data:{"x":1}`)); !ok || string(rest) != `{"x":1}` {
		t.Fatalf("space-less SSE data = (%q, %v)", rest, ok)
	}
	if hasUsageData(usageBody{}) {
		t.Error("empty usageBody must not latch as final usage")
	}
	if !hasUsageData(usageBody{PromptTokens: 1}) {
		t.Error("non-empty usageBody must count as usage data")
	}
}
