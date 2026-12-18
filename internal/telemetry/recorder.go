package telemetry

import (
	"context"
	"sync"
)

// Recorded is a span as a Recorder saw it. Parent is the index of the parent
// in Recorder.Spans, or -1 for a root.
type Recorded struct {
	Name   string
	Kind   Kind
	Parent int
	Attrs  map[string]any
	Events []string
	Input  string
	Output string
	Err    error
	Ended  bool
}

// Recorder is a Tracer that keeps spans in memory, for tests of the code that
// emits them. Content passes through the same redaction the exporter applies,
// so a test reads what would have left the process.
type Recorder struct {
	mu      sync.Mutex
	spans   []*Recorded
	content bool
}

// NewRecorder returns a Recorder. captureContent mirrors the operator setting.
func NewRecorder(captureContent bool) *Recorder { return &Recorder{content: captureContent} }

type recorderKey struct{ r *Recorder }

type recordedSpan struct {
	r   *Recorder
	idx int
}

// Start records a span, parented to the one in ctx when this Recorder made it.
// Recorder stays OTel-SDK-free and assigns no trace ID, so unlike otlpTracer
// it does not synthesize a trace-ID fallback session for anonymous KindRun spans.
func (r *Recorder) Start(ctx context.Context, name string, kind Kind, attrs ...Attr) (context.Context, Span) {
	parent := -1
	if p, ok := ctx.Value(recorderKey{r}).(int); ok {
		parent = p
	}
	r.mu.Lock()
	idx := len(r.spans)
	r.spans = append(r.spans, &Recorded{Name: name, Kind: kind, Parent: parent, Attrs: map[string]any{}})
	r.mu.Unlock()
	s := &recordedSpan{r: r, idx: idx}
	s.Set(attrs...)
	if sessionID := resolveSession(ctx, attrs); sessionID != "" {
		ctx = WithSession(ctx, sessionID)
		s.Set(
			String(AttrSessionID, sessionID),
			String(AttrLangfuseSessionID, sessionID),
		)
	}
	return context.WithValue(ctx, recorderKey{r}, idx), s
}

// CapturesContent reports the setting the Recorder was built with.
func (r *Recorder) CapturesContent() bool { return r.content }

// Shutdown does nothing; a Recorder holds no queue.
func (r *Recorder) Shutdown(context.Context) error { return nil }

// Spans returns a copy of every span started so far, in start order.
func (r *Recorder) Spans() []Recorded {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Recorded, len(r.spans))
	for i, s := range r.spans {
		c := *s
		c.Attrs = make(map[string]any, len(s.Attrs))
		for k, v := range s.Attrs {
			c.Attrs[k] = v
		}
		c.Events = append([]string(nil), s.Events...)
		out[i] = c
	}
	return out
}

func (s *recordedSpan) with(fn func(*Recorded)) {
	s.r.mu.Lock()
	defer s.r.mu.Unlock()
	fn(s.r.spans[s.idx])
}

func (s *recordedSpan) Set(attrs ...Attr) {
	s.with(func(rec *Recorded) {
		for _, a := range attrs {
			rec.Attrs[a.Key] = a.Value
		}
	})
}

func (s *recordedSpan) Event(name string, attrs ...Attr) {
	s.with(func(rec *Recorded) { rec.Events = append(rec.Events, name) })
}

func (s *recordedSpan) Content(input, output string) {
	if !s.r.content {
		return
	}
	s.with(func(rec *Recorded) { rec.Input, rec.Output = captured(input), captured(output) })
}

func (s *recordedSpan) End(err error) {
	s.with(func(rec *Recorded) { rec.Err, rec.Ended = err, true })
}
