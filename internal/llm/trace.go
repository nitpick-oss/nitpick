package llm

import (
	"context"
	"encoding/json"
	"sync/atomic"

	llms "github.com/nocturnium/llm-go-sdk/v6"

	"github.com/nitpick-oss/nitpick/internal/telemetry"
)

type tracerBox struct{ t telemetry.Tracer }

// traceHolder is the tracer a wrapper reports to. It is swapped atomically
// because one client serves every review a long-lived engine runs, and the
// tracer is attached after the client is built.
type traceHolder struct{ p atomic.Pointer[tracerBox] }

func (h *traceHolder) set(t telemetry.Tracer) {
	if t == nil {
		h.p.Store(nil)
		return
	}
	h.p.Store(&tracerBox{t})
}

func (h *traceHolder) get() telemetry.Tracer {
	if b := h.p.Load(); b != nil {
		return b.t
	}
	return nil
}

// generation opens the span for one provider attempt. It returns a nil span
// when nothing is traced, and every caller below treats nil as "do nothing".
func (h *traceHolder) generation(ctx context.Context, provider, model string) (context.Context, telemetry.Span) {
	t := h.get()
	if t == nil {
		return ctx, nil
	}
	return t.Start(ctx, "model.call", telemetry.KindGeneration,
		telemetry.String("gen_ai.system", provider),
		telemetry.String("gen_ai.provider.name", provider),
		telemetry.String("gen_ai.request.model", model),
		telemetry.String("nitpick.role", CallRole(ctx)))
}

// finishGeneration records what the attempt cost and closes its span.
//
// Usage is exported only when the provider reported billable counts, and cost
// only when it reported one: an unreported figure is unknown, and a zero would
// read as a free request.
func (h *traceHolder) finishGeneration(span telemetry.Span, msgs []llms.Message, resp *llms.Response, err error) {
	if span == nil {
		return
	}
	if resp != nil {
		if resp.Model != "" {
			span.Set(telemetry.String("gen_ai.response.model", resp.Model))
		}
		if resp.FinishReason != "" {
			span.Set(telemetry.String("gen_ai.response.finish_reasons", string(resp.FinishReason)))
		}
		if reportedUsage(resp.Usage) {
			u := resp.Usage
			span.Set(
				telemetry.Int("gen_ai.usage.input_tokens", u.PromptTokens+u.CacheReadTokens+u.CacheCreationTokens),
				telemetry.Int("gen_ai.usage.output_tokens", u.CompletionTokens))
			if u.CacheReadTokens > 0 {
				span.Set(telemetry.Int("gen_ai.usage.cache_read.input_tokens", u.CacheReadTokens))
			}
			if u.CacheCreationTokens > 0 {
				span.Set(telemetry.Int("gen_ai.usage.cache_creation.input_tokens", u.CacheCreationTokens))
			}
			if u.ReasoningTokens > 0 {
				span.Set(telemetry.Int("gen_ai.usage.reasoning.output_tokens", u.ReasoningTokens))
			}
			if u.Cost != nil {
				if attr, ok := telemetry.CostDetails(map[string]float64{"total": *u.Cost}); ok {
					span.Set(telemetry.Float("nitpick.cost_usd", *u.Cost), attr)
				}
			}
		} else {
			span.Set(telemetry.Bool("nitpick.usage_reported", false))
		}
	}
	if t := h.get(); t != nil && t.CapturesContent() {
		span.Content(marshalMessages(msgs), responseText(resp))
	}
	span.End(err)
}

// hit marks an answer served from a record, so a replayed review shows where
// it did not ask a model. It is an event and not a generation: no request ran.
func (h *traceHolder) hit(ctx context.Context, source string) {
	t := h.get()
	if t == nil {
		return
	}
	_, ev := t.Start(ctx, "model.cache_hit", telemetry.KindEvent,
		telemetry.String("nitpick.cache", source), telemetry.String("nitpick.role", CallRole(ctx)))
	ev.End(nil)
}

func marshalMessages(msgs []llms.Message) string {
	b, err := json.Marshal(msgs)
	if err != nil {
		return ""
	}
	return string(b)
}

func responseText(resp *llms.Response) string {
	if resp == nil {
		return ""
	}
	return resp.Content
}

// UseTracer reports this client's model calls, and the answers it served from a
// record, to t. Nil stops reporting.
func (c *Client) UseTracer(t telemetry.Tracer) {
	c.tracer = t
	if c.observed == nil {
		c.observed = &observedLLM{inner: c.LLM, provider: c.Spec.Provider, model: c.Spec.Model}
		c.LLM = c.observed
	}
	c.observed.trace.set(t)
	if c.replay != nil {
		c.replay.trace.set(t)
	}
	if c.ledgered != nil {
		c.ledgered.trace.set(t)
	}
	if c.fallback != nil {
		c.fallback.UseTracer(t)
	}
}

// UseTracer reports every client the roles hold, and every client built later
// for a route or an ensemble, to t.
func (r *Roles) UseTracer(t telemetry.Tracer) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.tracer = t
	r.mu.Unlock()
	r.Each(func(c *Client) { c.UseTracer(t) })
}
