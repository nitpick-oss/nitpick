package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/nitpick-oss/nitpick/internal/telemetry"
)

// WithTracer reports every proxied model call to t as one generation span. Nil, the default,
// reports nothing. It returns the component so construction reads as one expression.
func (c *Component) WithTracer(t telemetry.Tracer) *Component {
	c.tracer = t
	return c
}

// callSpan is the span of one proxied call. It is opened when the request has been resolved to a
// route, so a call refused before that (a bad token, a malformed body, an unknown model) is not a
// generation, and it ends exactly once, on whichever path the call leaves by.
type callSpan struct {
	span  telemetry.Span
	trace telemetry.Tracer
	begin time.Time
	first time.Time
	done  bool
}

// subjectHash is how a caller appears on a span: a short digest of the owner, never the owner and
// never a token. The same person always gets the same value, so calls can be grouped.
func subjectHash(subject string) string {
	sum := sha256.Sum256([]byte("nitpick-gateway-subject\x00" + subject))
	return hex.EncodeToString(sum[:8])
}

// operation is the gen_ai.operation.name of a call kind.
func operation(kind string) string {
	if kind == "embeddings" {
		return "embeddings"
	}
	return "chat"
}

// startSpan opens the call's span. With no tracer configured it returns a span that does nothing.
func (c *Component) startSpan(ctx context.Context, cl *call) *callSpan {
	if c.tracer == nil {
		return nil
	}
	t := c.tracer
	kind := telemetry.KindGeneration
	if cl.kind == "embeddings" {
		kind = telemetry.KindEmbedding
	}
	callerID := subjectHash(cl.who.Subject)
	_, sp := t.Start(ctx, "gateway."+cl.kind, kind,
		telemetry.String("gen_ai.operation.name", operation(cl.kind)),
		telemetry.String("gen_ai.system", string(cl.route.Kind)),
		telemetry.String("gen_ai.provider.name", string(cl.route.Kind)),
		telemetry.String("gen_ai.request.model", cl.route.UpstreamModel),
		telemetry.String("user.id", callerID),
		telemetry.String("nitpick.alias", cl.route.Alias),
		telemetry.String("nitpick.provider", cl.route.Provider),
		telemetry.String("nitpick.caller", callerID),
		telemetry.Bool("nitpick.stream", cl.stream))
	return &callSpan{span: sp, trace: t, begin: time.Now().UTC()}
}

// firstToken notes the moment the first answer chunk reached the caller. Only the first counts.
func (s *callSpan) firstToken() {
	if s != nil && s.first.IsZero() {
		s.first = time.Now().UTC()
	}
}

// finish records what the call came to and closes the span. status is the HTTP status the caller
// was given, and code the gateway's error code when it refused or failed the call. Usage, cost and
// the price source are set only when the call settled, because an unreported figure is unknown and
// a zero would read as a free call. err marks the span failed; only its type leaves the process.
func (s *callSpan) finish(status int, code string, paid *settled, err error, input, output, respModel, finishReason string) {
	if s == nil || s.done {
		return
	}
	s.done = true
	s.span.Set(
		telemetry.Int("http.response.status_code", status),
		telemetry.Float("nitpick.duration_ms", millis(time.Since(s.begin))))
	if respModel != "" {
		s.span.Set(telemetry.String("gen_ai.response.model", respModel))
	}
	if finishReason != "" {
		s.span.Set(telemetry.String("gen_ai.response.finish_reasons", finishReason))
	}
	if code != "" {
		s.span.Set(telemetry.String("nitpick.error_code", code))
	}
	if !s.first.IsZero() {
		s.span.Set(
			telemetry.Float("nitpick.time_to_first_token_ms", millis(s.first.Sub(s.begin))),
			telemetry.String("langfuse.observation.completion_start_time", s.first.Format(time.RFC3339Nano)))
	}
	if paid != nil {
		s.span.Set(
			telemetry.Float("nitpick.cost_usd", paid.cost.Dollars()),
			telemetry.String("nitpick.price_source", paid.source),
			telemetry.String("nitpick.outcome", paid.outcome))
		if attr, ok := telemetry.CostDetails(costParts(paid)); ok {
			s.span.Set(attr)
		}
		if paid.outcome == OutcomeEstimated {
			s.span.Set(telemetry.Bool("nitpick.usage_reported", false))
		} else {
			s.span.Set(
				telemetry.Int("gen_ai.usage.input_tokens", paid.usage.Input+paid.usage.CacheRead+paid.usage.CacheWrite),
				telemetry.Int("gen_ai.usage.output_tokens", paid.usage.Output))
			if paid.usage.CacheRead > 0 {
				s.span.Set(telemetry.Int("gen_ai.usage.cache_read.input_tokens", paid.usage.CacheRead))
			}
			if paid.usage.CacheWrite > 0 {
				s.span.Set(telemetry.Int("gen_ai.usage.cache_creation.input_tokens", paid.usage.CacheWrite))
			}
			if paid.usage.Reasoning > 0 {
				s.span.Set(telemetry.Int("gen_ai.usage.reasoning.output_tokens", paid.usage.Reasoning))
			}
		}
	}
	if s.trace.CapturesContent() {
		s.span.Content(input, output)
	}
	s.span.End(err)
}

func millis(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// The errors a failed span carries. Only their types are exported, so these name the kind of
// failure for the backend without carrying a provider's words.
type (
	upstreamError   struct{}
	unreadableError struct{}
)

func (upstreamError) Error() string   { return "the provider refused the request" }
func (unreadableError) Error() string { return "the provider's answer could not be read" }

var (
	errUpstream   error = upstreamError{}
	errUnreadable error = unreadableError{}
)

// settled is what a call was charged, as the ledger records it.
type settled struct {
	usage   Usage
	cost    Money
	card    *Card
	tier    int
	source  string
	outcome string
}

func costParts(paid *settled) map[string]float64 {
	parts := map[string]float64{"total": paid.cost.Dollars()}
	if paid.card == nil {
		return parts
	}
	factor := float64(max(1, paid.tier))
	if paid.usage.Input > 0 {
		parts["input"] = float64(paid.usage.Input) * paid.card.Input * factor / 1e6
	}
	if paid.usage.Output > 0 {
		parts["output"] = float64(paid.usage.Output) * paid.card.Output * factor / 1e6
	}
	if paid.usage.CacheRead > 0 {
		parts["cache_read"] = float64(paid.usage.CacheRead) * paid.card.cacheReadRate() * factor / 1e6
	}
	if paid.usage.CacheWrite > 0 {
		parts["cache_creation"] = float64(paid.usage.CacheWrite) * paid.card.cacheWriteRate() * factor / 1e6
	}
	return parts
}

// maxCapturedOutput bounds the answer text kept for a streamed span, so a long stream does not
// grow the gateway's memory to fill a span attribute.
const maxCapturedOutput = 64 << 10

// capture appends streamed answer text to the call's output while capture is on and room is left.
func (cl *call) capture(text string) {
	if room := maxCapturedOutput - len(cl.output); room > 0 {
		cl.output += text[:min(len(text), room)]
	}
}

// outputOf is the answer text of a chat completion body, and "" for anything else, such as an
// embedding, whose vector is not content worth a span.
func outputOf(answer []byte) string {
	var a struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(answer, &a) != nil || len(a.Choices) == 0 {
		return ""
	}
	return a.Choices[0].Message.Content
}

// sseData strips the SSE "data:" field prefix and an optional single space.
func sseData(line []byte) ([]byte, bool) {
	rest, ok := bytes.CutPrefix(line, []byte("data:"))
	if !ok {
		return nil, false
	}
	if len(rest) > 0 && rest[0] == ' ' {
		rest = rest[1:]
	}
	return rest, true
}

func hasUsageData(u usageBody) bool {
	if u.PromptTokens > 0 || u.CompletionTokens > 0 {
		return true
	}
	_, ok := reportedCost(u)
	return ok
}

// streamChunkMeta extracts answer delta text, response model, and finish reason from one streamed chunk.
func streamChunkMeta(rest []byte) (delta, model, finishReason string) {
	var ch struct {
		Model   string `json:"model"`
		Choices []struct {
			Delta struct {
				Content string `json:"content"`
			} `json:"delta"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	if json.Unmarshal(rest, &ch) != nil {
		return "", "", ""
	}
	model = ch.Model
	if len(ch.Choices) > 0 {
		delta = ch.Choices[0].Delta.Content
		finishReason = ch.Choices[0].FinishReason
	}
	return delta, model, finishReason
}
