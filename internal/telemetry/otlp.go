package telemetry

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/nitpick-oss/nitpick/internal/config"
)

const (
	// langfuseOTLPPath is where Langfuse accepts OTLP/HTTP, under the host.
	langfuseOTLPPath = "/api/public/otel"
	exportTimeout    = 5 * time.Second
	queueSize        = 2048
)

type otlpTracer struct {
	provider *sdktrace.TracerProvider
	tracer   trace.Tracer
	content  bool
	langfuse bool
}

// Build returns the tracer the operator configured. A disabled section gives
// Noop. An enabled one that cannot be built is an error, not a silent Noop:
// an operator who asked for traces and gets none should be told at startup,
// not discover it in an empty dashboard.
func Build(cfg config.Observability, log *slog.Logger) (Tracer, error) {
	return BuildKeyed(cfg, "", log)
}

// BuildKeyed is Build for the investigation exporter, whose key the caller
// resolved from env, file or keystore. The key is sent as a bearer token and
// appears in no error. Other exporters ignore it.
func BuildKeyed(cfg config.Observability, key string, log *slog.Logger) (Tracer, error) {
	if !cfg.Enabled {
		return Noop(), nil
	}
	if log == nil {
		log = slog.Default()
	}
	opts, err := exporterOptions(cfg, key)
	if err != nil {
		return nil, err
	}
	exp, err := otlptracehttp.New(context.Background(), opts...)
	if err != nil {
		return nil, fmt.Errorf("observability: building the %s exporter: %w", cfg.Exporter, err)
	}
	return newTracer(cfg, sdktrace.WithBatcher(&loggingExporter{SpanExporter: exp, log: log},
		sdktrace.WithMaxQueueSize(queueSize),
		sdktrace.WithBatchTimeout(time.Second),
		sdktrace.WithExportTimeout(exportTimeout))), nil
}

// BuildWith is Build over an exporter the caller supplies, processed one span
// at a time so a test reads what was sent as soon as a span ends. The sampler,
// resource and content setting are the ones Build applies.
func BuildWith(cfg config.Observability, exp sdktrace.SpanExporter) Tracer {
	return newTracer(cfg, sdktrace.WithSyncer(exp))
}

func newTracer(cfg config.Observability, processor sdktrace.TracerProviderOption) Tracer {
	res := resource.NewSchemaless(attribute.String("service.name", cfg.ServiceName))
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithResource(res),
		// The root decides for the whole run, so a sampled-out review leaves no
		// orphaned generation spans behind.
		sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.TraceIDRatioBased(cfg.SampleRatio))),
		processor,
	)
	return &otlpTracer{
		provider: tp,
		tracer:   tp.Tracer("github.com/nitpick-oss/nitpick"),
		content:  cfg.CaptureContent,
		langfuse: cfg.Exporter == config.ExporterLangfuse,
	}
}

func exporterOptions(cfg config.Observability, key string) ([]otlptracehttp.Option, error) {
	var (
		base    string
		headers = map[string]string{}
	)
	switch cfg.Exporter {
	case config.ExporterLangfuse:
		pub, secret := os.Getenv(cfg.Langfuse.PublicKeyEnv), os.Getenv(cfg.Langfuse.SecretKeyEnv)
		if pub == "" || secret == "" {
			return nil, fmt.Errorf("observability: langfuse keys are not set; export %s and %s",
				cfg.Langfuse.PublicKeyEnv, cfg.Langfuse.SecretKeyEnv)
		}
		base = strings.TrimRight(cfg.Langfuse.Host, "/") + langfuseOTLPPath
		headers["Authorization"] = "Basic " + base64.StdEncoding.EncodeToString([]byte(pub+":"+secret))
	case config.ExporterOTLP:
		base = strings.TrimRight(cfg.Endpoint, "/")
		if cfg.HeadersEnv != "" {
			raw := os.Getenv(cfg.HeadersEnv)
			if raw == "" {
				return nil, fmt.Errorf("observability: headers_env names %s, which is not set", cfg.HeadersEnv)
			}
			parsed, err := parseHeaders(raw)
			if err != nil {
				return nil, fmt.Errorf("observability: %s: %w", cfg.HeadersEnv, err)
			}
			for k, v := range parsed {
				headers[k] = v
			}
		}
	case config.ExporterInvestigation:
		if key == "" {
			return nil, errors.New("observability: the investigation exporter was built without a key")
		}
		base = strings.TrimRight(cfg.Investigation.URL, "/")
		headers["Authorization"] = "Bearer " + key
	default:
		return nil, fmt.Errorf("observability: unknown exporter %q", cfg.Exporter)
	}
	return []otlptracehttp.Option{
		otlptracehttp.WithEndpointURL(base + "/v1/traces"),
		otlptracehttp.WithHeaders(headers),
		otlptracehttp.WithTimeout(exportTimeout),
		otlptracehttp.WithRetry(otlptracehttp.RetryConfig{
			Enabled: true, InitialInterval: 500 * time.Millisecond,
			MaxInterval: 2 * time.Second, MaxElapsedTime: exportTimeout,
		}),
	}, nil
}

// parseHeaders reads "key=value,key=value". The error names the position, never
// the text, because the value is a credential.
func parseHeaders(raw string) (map[string]string, error) {
	out := map[string]string{}
	for i, pair := range strings.Split(raw, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(pair), "=")
		if !ok || strings.TrimSpace(k) == "" {
			return nil, fmt.Errorf("header %d is not key=value", i+1)
		}
		out[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	return out, nil
}

func (t *otlpTracer) CapturesContent() bool { return t.content }

func (t *otlpTracer) Shutdown(ctx context.Context) error {
	if err := t.provider.Shutdown(ctx); err != nil && !errors.Is(err, context.Canceled) {
		return fmt.Errorf("observability: flushing spans: %w", err)
	}
	return nil
}

func (t *otlpTracer) Start(ctx context.Context, name string, kind Kind, attrs ...Attr) (context.Context, Span) {
	ctx, sp := t.tracer.Start(ctx, name)
	s := &otlpSpan{span: sp, tracer: t}
	s.Set(String("langfuse.observation.type", observationType(kind)))
	if kind == KindGeneration {
		s.Set(String("gen_ai.operation.name", "chat"))
	}
	s.Set(attrs...)
	sessionID := resolveSession(ctx, attrs)
	if sessionID == "" && kind == KindRun && sp.SpanContext().TraceID().IsValid() {
		sessionID = sp.SpanContext().TraceID().String()
	}
	if sessionID != "" {
		ctx = WithSession(ctx, sessionID)
		s.Set(
			String(AttrSessionID, sessionID),
			String(AttrLangfuseSessionID, sessionID),
		)
	}
	return ctx, s
}

// observationType is the Langfuse type a kind is drawn as.
func observationType(k Kind) string {
	switch k {
	case KindGeneration:
		return "generation"
	case KindEmbedding:
		return "embedding"
	case KindTool:
		return "tool"
	case KindEvent:
		return "event"
	default:
		return "span"
	}
}

type otlpSpan struct {
	span   trace.Span
	tracer *otlpTracer
}

func (s *otlpSpan) Set(attrs ...Attr) { s.span.SetAttributes(keyValues(attrs)...) }

func (s *otlpSpan) Event(name string, attrs ...Attr) {
	s.span.AddEvent(name, trace.WithAttributes(keyValues(attrs)...))
}

func (s *otlpSpan) Content(input, output string) {
	if !s.tracer.content {
		return
	}
	in, out := "gen_ai.input.messages", "gen_ai.output.messages"
	if s.tracer.langfuse {
		in, out = "langfuse.observation.input", "langfuse.observation.output"
	}
	var kvs []attribute.KeyValue
	if input != "" {
		kvs = append(kvs, attribute.String(in, captured(input)))
	}
	if output != "" {
		kvs = append(kvs, attribute.String(out, captured(output)))
	}
	if len(kvs) > 0 {
		s.span.SetAttributes(kvs...)
	}
}

func (s *otlpSpan) End(err error) {
	if err != nil {
		s.span.SetStatus(codes.Error, "failed")
		s.span.SetAttributes(attribute.String("nitpick.error_kind", fmt.Sprintf("%T", err)))
	}
	s.span.End()
}

func keyValues(attrs []Attr) []attribute.KeyValue {
	out := make([]attribute.KeyValue, 0, len(attrs))
	for _, a := range attrs {
		switch v := a.Value.(type) {
		case string:
			out = append(out, attribute.String(a.Key, v))
		case bool:
			out = append(out, attribute.Bool(a.Key, v))
		case int:
			out = append(out, attribute.Int(a.Key, v))
		case int64:
			out = append(out, attribute.Int64(a.Key, v))
		case float64:
			out = append(out, attribute.Float64(a.Key, v))
		}
	}
	return out
}

// loggingExporter reports a failed export by the kind of error alone. The SDK's
// own handler would print the response body, and a collector's error page can
// echo what it was sent.
type loggingExporter struct {
	sdktrace.SpanExporter
	log *slog.Logger
}

func (e *loggingExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	err := e.SpanExporter.ExportSpans(ctx, spans)
	if err != nil {
		e.log.Warn("trace export failed; the review is unaffected", "spans", len(spans), "kind", fmt.Sprintf("%T", err))
	}
	return nil
}
