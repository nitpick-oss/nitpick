// Package telemetry exports a trace of a review run to an OpenTelemetry
// collector or to Langfuse.
//
// Callers see a Tracer of their own rather than the OpenTelemetry API, for two
// reasons: the model client and the review engine stay free of an SDK import,
// and tests can read what would have been sent without standing up a collector.
// A failure to export is never a failure to review.
package telemetry

import (
	"context"
	"strings"

	"github.com/nitpick-oss/nitpick/internal/redact"
)

// Standard session attributes recognized by Investigation, OpenTelemetry
// collectors, and Langfuse.
const (
	AttrSessionID         = "session.id"
	AttrLangfuseSessionID = "langfuse.session.id"
)

type sessionKey struct{}

// WithSession attaches a session identifier to ctx so every span opened under
// it carries session.id and langfuse.session.id.
func WithSession(ctx context.Context, id string) context.Context {
	id = strings.TrimSpace(id)
	if id == "" {
		return ctx
	}
	return context.WithValue(ctx, sessionKey{}, id)
}

// SessionFromContext returns the session identifier carried by ctx, or empty
// when none has been set.
func SessionFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(sessionKey{}).(string)
	return id
}

func resolveSession(ctx context.Context, attrs []Attr) string {
	for _, a := range attrs {
		if a.Key != AttrSessionID && a.Key != AttrLangfuseSessionID {
			continue
		}
		if s, ok := a.Value.(string); ok {
			if s = strings.TrimSpace(s); s != "" {
				return s
			}
		}
	}
	return SessionFromContext(ctx)
}

// Kind says what a span measures. The exporter maps it to the observation type
// Langfuse draws it as.
type Kind string

// The kinds a review run produces.
const (
	// KindRun is one review, fix or answer from start to finish.
	KindRun Kind = "span"
	// KindStage is a step inside a run, such as triage or validation.
	KindStage Kind = "stage"
	// KindGeneration is one model request.
	KindGeneration Kind = "generation"
	// KindEmbedding is one vector-encoding call, distinct from a chat generation.
	KindEmbedding Kind = "embedding"
	// KindTool is one lookup a model asked for.
	KindTool Kind = "tool"
	// KindEvent is an instant with no duration, such as an answer served from a
	// record instead of a model.
	KindEvent Kind = "event"
)

// Attr is one span attribute. Value is a string, bool, int, int64 or float64;
// any other type is dropped rather than formatted, so a stray struct cannot
// carry text out of the process.
type Attr struct {
	Key   string
	Value any
}

// String returns a string attribute.
func String(key, value string) Attr { return Attr{key, value} }

// Int returns an integer attribute.
func Int(key string, value int) Attr { return Attr{key, value} }

// Float returns a floating-point attribute.
func Float(key string, value float64) Attr { return Attr{key, value} }

// Bool returns a boolean attribute.
func Bool(key string, value bool) Attr { return Attr{key, value} }

// Span is one timed step of a run.
type Span interface {
	// Set adds attributes to the span.
	Set(attrs ...Attr)
	// Event marks a moment inside the span, such as a ledger hit.
	Event(name string, attrs ...Attr)
	// Content attaches the request and the answer. It does nothing unless the
	// operator turned content capture on, and it redacts secrets either way.
	Content(input, output string)
	// End closes the span. A non-nil err marks it failed; only the error's
	// type is exported, because provider error text can carry request content.
	End(err error)
}

// Tracer opens spans. The zero value is not usable; Build and Noop return one.
type Tracer interface {
	// Start opens a span under the one in ctx, or a new run when there is none.
	Start(ctx context.Context, name string, kind Kind, attrs ...Attr) (context.Context, Span)
	// CapturesContent reports whether Span.Content sends anything, so a caller
	// can skip building a large string nobody will read.
	CapturesContent() bool
	// Shutdown flushes queued spans, waiting no longer than ctx allows.
	Shutdown(ctx context.Context) error
}

// OrNoop returns t, or a tracer that records nothing when t is nil.
func OrNoop(t Tracer) Tracer {
	if t == nil {
		return Noop()
	}
	return t
}

// Noop returns a tracer that records nothing.
func Noop() Tracer { return noop{} }

type noop struct{}

func (noop) Start(ctx context.Context, _ string, _ Kind, _ ...Attr) (context.Context, Span) {
	return ctx, noopSpan{}
}
func (noop) CapturesContent() bool          { return false }
func (noop) Shutdown(context.Context) error { return nil }

type noopSpan struct{}

func (noopSpan) Set(...Attr)            {}
func (noopSpan) Event(string, ...Attr)  {}
func (noopSpan) Content(string, string) {}
func (noopSpan) End(error)              {}

// captured is what leaves the process for a piece of content.
func captured(s string) string { return redact.Secrets(s) }
