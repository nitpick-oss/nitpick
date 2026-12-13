package telemetry

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	colltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/nitpick-oss/nitpick/internal/config"
)

// collector is an OTLP/HTTP receiver that keeps what it was sent.
type collector struct {
	srv *httptest.Server
	mu  sync.Mutex
	req []received
}

type received struct {
	path, auth string
	header     http.Header
	raw        []byte
	spans      []*tracepb.Span
}

func newCollector(t *testing.T, status int) *collector {
	t.Helper()
	c := &collector{}
	c.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var msg colltrace.ExportTraceServiceRequest
		_ = proto.Unmarshal(body, &msg)
		got := received{path: r.URL.Path, auth: r.Header.Get("Authorization"), header: r.Header.Clone(), raw: body}
		for _, rs := range msg.GetResourceSpans() {
			for _, ss := range rs.GetScopeSpans() {
				got.spans = append(got.spans, ss.GetSpans()...)
			}
		}
		c.mu.Lock()
		c.req = append(c.req, got)
		c.mu.Unlock()
		w.WriteHeader(status)
	}))
	t.Cleanup(c.srv.Close)
	return c
}

func (c *collector) all() (spans []*tracepb.Span, reqs []received) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, r := range c.req {
		spans = append(spans, r.spans...)
	}
	return spans, append([]received(nil), c.req...)
}

func attr(s *tracepb.Span, key string) (string, bool) {
	for _, kv := range s.GetAttributes() {
		if kv.GetKey() == key {
			return kv.GetValue().GetStringValue(), true
		}
	}
	return "", false
}

func intAttr(s *tracepb.Span, key string) (int64, bool) {
	for _, kv := range s.GetAttributes() {
		if kv.GetKey() == key {
			return kv.GetValue().GetIntValue(), true
		}
	}
	return 0, false
}

func otlpConfig(endpoint string) config.Observability {
	o := config.DefaultObservability()
	o.Enabled, o.Endpoint = true, endpoint
	return o
}

func flush(t *testing.T, tr Tracer) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := tr.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
}

func TestOTLPExportCarriesTheRunAndItsGenerationWithTokens(t *testing.T) {
	c := newCollector(t, 200)
	tr, err := Build(otlpConfig(c.srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, run := tr.Start(t.Context(), "review", KindRun)
	_, gen := tr.Start(ctx, "model.call", KindGeneration, String("gen_ai.request.model", "m-1"), Int("gen_ai.usage.input_tokens", 123))
	gen.End(nil)
	run.End(nil)
	flush(t, tr)

	spans, reqs := c.all()
	if len(spans) != 2 || reqs[0].path != "/v1/traces" {
		t.Fatalf("got %d spans on %q, want 2 on /v1/traces", len(spans), reqs[0].path)
	}
	byName := map[string]*tracepb.Span{}
	for _, s := range spans {
		byName[s.GetName()] = s
	}
	root, child := byName["review"], byName["model.call"]
	if root == nil || child == nil {
		t.Fatalf("spans = %v", byName)
	}
	if !bytes.Equal(child.GetParentSpanId(), root.GetSpanId()) || len(root.GetParentSpanId()) != 0 {
		t.Fatalf("generation is not a child of the run")
	}
	if n, _ := intAttr(child, "gen_ai.usage.input_tokens"); n != 123 {
		t.Fatalf("input tokens = %d, want 123", n)
	}
	if typ, _ := attr(child, "langfuse.observation.type"); typ != "generation" {
		t.Fatalf("observation type = %q", typ)
	}
}

func TestLangfusePresetUsesItsOTLPPathAndBasicAuthFromTheEnvironment(t *testing.T) {
	c := newCollector(t, 200)
	t.Setenv("LF_PUBLIC", "pk-lf-1")
	t.Setenv("LF_SECRET", "sk-lf-2")
	cfg := config.DefaultObservability()
	cfg.Enabled, cfg.Exporter = true, config.ExporterLangfuse
	cfg.Langfuse = config.LangfuseExport{Host: c.srv.URL, PublicKeyEnv: "LF_PUBLIC", SecretKeyEnv: "LF_SECRET"}
	tr, err := Build(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, sp := tr.Start(t.Context(), "generate", KindGeneration)
	sp.Content("the prompt", "the answer")
	sp.End(nil)
	flush(t, tr)

	spans, reqs := c.all()
	if len(spans) != 1 {
		t.Fatalf("spans = %d", len(spans))
	}
	if reqs[0].path != "/api/public/otel/v1/traces" {
		t.Fatalf("path = %q", reqs[0].path)
	}
	if want := "Basic " + base64.StdEncoding.EncodeToString([]byte("pk-lf-1:sk-lf-2")); reqs[0].auth != want {
		t.Fatalf("Authorization = %q, want %q", reqs[0].auth, want)
	}
	if in, _ := attr(spans[0], "langfuse.observation.input"); in != "the prompt" {
		t.Fatalf("langfuse input = %q", in)
	}
	if out, _ := attr(spans[0], "langfuse.observation.output"); out != "the answer" {
		t.Fatalf("langfuse output = %q", out)
	}
}

func TestLangfuseWithoutItsKeysFailsAtBuildNotAtFlush(t *testing.T) {
	t.Setenv("LF_PUBLIC", "pk")
	t.Setenv("LF_SECRET", "")
	cfg := config.DefaultObservability()
	cfg.Enabled, cfg.Exporter = true, config.ExporterLangfuse
	cfg.Langfuse = config.LangfuseExport{Host: "http://localhost:3000", PublicKeyEnv: "LF_PUBLIC", SecretKeyEnv: "LF_SECRET"}
	_, err := Build(cfg, nil)
	if err == nil || !strings.Contains(err.Error(), "LF_SECRET") {
		t.Fatalf("Build = %v, want an error naming the unset variable", err)
	}
	if strings.Contains(err.Error(), "pk") && strings.Contains(err.Error(), "=pk") {
		t.Fatalf("error leaks a key: %v", err)
	}
}

func TestOTLPHeadersComeFromTheNamedEnvironmentVariable(t *testing.T) {
	c := newCollector(t, 200)
	t.Setenv("OTLP_HDRS", "x-honeycomb-team=abc123, x-dataset=nitpick")
	cfg := otlpConfig(c.srv.URL)
	cfg.HeadersEnv = "OTLP_HDRS"
	tr, err := Build(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, sp := tr.Start(t.Context(), "review", KindRun)
	sp.End(nil)
	flush(t, tr)
	_, reqs := c.all()
	if len(reqs) == 0 || reqs[0].header.Get("x-honeycomb-team") != "abc123" || reqs[0].header.Get("x-dataset") != "nitpick" {
		t.Fatalf("headers not sent: %+v", reqs)
	}

	cfg.HeadersEnv = "OTLP_HDRS_UNSET"
	if _, err := Build(cfg, nil); err == nil {
		t.Fatal("an unset headers_env was accepted")
	}
}

func TestDisabledObservabilitySendsNothingAndCapturesNothing(t *testing.T) {
	c := newCollector(t, 200)
	cfg := otlpConfig(c.srv.URL)
	cfg.Enabled = false
	tr, err := Build(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, sp := tr.Start(t.Context(), "review", KindRun)
	sp.Content("prompt", "answer")
	sp.End(nil)
	flush(t, tr)
	if ctx == nil || tr.CapturesContent() {
		t.Fatal("a disabled tracer reports capturing content")
	}
	if _, reqs := c.all(); len(reqs) != 0 {
		t.Fatalf("disabled exporter sent %d requests", len(reqs))
	}
}

func TestASampledOutRunLeavesNoSpansAtAll(t *testing.T) {
	c := newCollector(t, 200)
	cfg := otlpConfig(c.srv.URL)
	cfg.SampleRatio = 0
	tr, err := Build(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, run := tr.Start(t.Context(), "review", KindRun)
	_, gen := tr.Start(ctx, "model.call", KindGeneration)
	gen.End(nil)
	run.End(nil)
	flush(t, tr)
	if _, reqs := c.all(); len(reqs) != 0 {
		t.Fatalf("ratio 0 still exported %d requests; the run was not dropped whole", len(reqs))
	}
}

func TestContentOffKeepsPromptTextOutOfThePayload(t *testing.T) {
	c := newCollector(t, 200)
	cfg := otlpConfig(c.srv.URL)
	cfg.CaptureContent = false
	tr, err := Build(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, sp := tr.Start(t.Context(), "model.call", KindGeneration, Int("gen_ai.usage.output_tokens", 7))
	sp.Content("PRIVATE-SOURCE-LINE", "PRIVATE-ANSWER")
	sp.End(nil)
	flush(t, tr)
	spans, reqs := c.all()
	if len(spans) != 1 {
		t.Fatalf("metadata span missing: %d spans", len(spans))
	}
	if bytes.Contains(reqs[0].raw, []byte("PRIVATE")) {
		t.Fatal("content reached the collector with capture_content false")
	}
}

func TestContentIsRedactedBeforeItLeaves(t *testing.T) {
	c := newCollector(t, 200)
	tr, err := Build(otlpConfig(c.srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	const key = "AKIAIOSFODNN7EXAMPLE"
	_, sp := tr.Start(t.Context(), "model.call", KindGeneration)
	sp.Content("aws_access_key_id = "+key, "ok")
	sp.End(nil)
	flush(t, tr)
	spans, reqs := c.all()
	if len(spans) != 1 {
		t.Fatalf("spans = %d", len(spans))
	}
	if bytes.Contains(reqs[0].raw, []byte(key)) {
		t.Fatal("a secret reached the collector")
	}
	if in, ok := attr(spans[0], "gen_ai.input.messages"); !ok || !strings.Contains(in, "REDACTED") {
		t.Fatalf("input = %q, want the redaction marker (content must still be sent)", in)
	}
}

func TestACollectorThatIsDownNeverBlocksTheCaller(t *testing.T) {
	c := newCollector(t, 500)
	c.srv.Close()
	tr, err := Build(otlpConfig(c.srv.URL), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	ctx, run := tr.Start(t.Context(), "review", KindRun)
	_, gen := tr.Start(ctx, "model.call", KindGeneration)
	gen.End(nil)
	run.End(errors.New("boom"))
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Fatalf("emitting spans took %v with the collector down", d)
	}
	short, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	begin := time.Now()
	_ = tr.Shutdown(short)
	if d := time.Since(begin); d > 2*time.Second {
		t.Fatalf("Shutdown ignored its deadline: %v", d)
	}
}

type failingExporter struct{ err error }

func (f failingExporter) ExportSpans(context.Context, []sdktrace.ReadOnlySpan) error { return f.err }
func (failingExporter) Shutdown(context.Context) error                               { return nil }

func TestAFailedExportIsLoggedByKindAndNeverReturned(t *testing.T) {
	var buf bytes.Buffer
	e := &loggingExporter{SpanExporter: failingExporter{errors.New("collector said: PRIVATE-SOURCE-LINE")}, log: slog.New(slog.NewTextHandler(&buf, nil))}
	if err := e.ExportSpans(t.Context(), nil); err != nil {
		t.Fatalf("export error escaped: %v", err)
	}
	if !strings.Contains(buf.String(), "trace export failed") {
		t.Fatalf("failure not logged: %q", buf.String())
	}
	if strings.Contains(buf.String(), "PRIVATE") {
		t.Fatalf("collector text reached the log: %q", buf.String())
	}
}

func TestRecorderLinksChildrenAndAppliesTheSameRedaction(t *testing.T) {
	r := NewRecorder(true)
	ctx, run := r.Start(t.Context(), "review", KindRun)
	_, gen := r.Start(ctx, "model.call", KindGeneration)
	gen.Content("aws_access_key_id = AKIAIOSFODNN7EXAMPLE", "fine")
	gen.End(nil)
	run.End(nil)
	spans := r.Spans()
	if len(spans) != 2 || spans[0].Parent != -1 || spans[1].Parent != 0 {
		t.Fatalf("spans = %+v", spans)
	}
	if strings.Contains(spans[1].Input, "AKIAIOSFODNN7EXAMPLE") || !spans[1].Ended {
		t.Fatalf("recorded child = %+v", spans[1])
	}
	off := NewRecorder(false)
	_, sp := off.Start(t.Context(), "x", KindGeneration)
	sp.Content("in", "out")
	if got := off.Spans()[0]; got.Input != "" || got.Output != "" {
		t.Fatalf("a recorder with content off kept %+v", got)
	}
}

func TestBuildWithSendsSpansToTheGivenExporterAndKeepsTheContentSetting(t *testing.T) {
	for name, tc := range map[string]struct {
		capture bool
		sample  float64
		spans   int
		content bool
	}{
		"capture on keeps redacted content":   {true, 1, 1, true},
		"capture off keeps none":              {false, 1, 1, false},
		"a sample ratio of zero keeps no run": {true, 0, 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			exp := tracetest.NewInMemoryExporter()
			cfg := config.DefaultObservability()
			cfg.Enabled, cfg.CaptureContent, cfg.SampleRatio = true, tc.capture, tc.sample
			tr := BuildWith(cfg, exp)
			_, sp := tr.Start(context.Background(), "gateway.chat", KindGeneration)
			sp.Content("in sk-proj-abcdefghijklmnopqrstuvwxyz0123456789ABCD", "out")
			sp.End(nil)
			got := exp.GetSpans()
			if len(got) != tc.spans {
				t.Fatalf("%d spans, want %d", len(got), tc.spans)
			}
			if tc.spans == 0 {
				return
			}
			var in string
			for _, kv := range got[0].Attributes {
				if kv.Key == "gen_ai.input.messages" {
					in = kv.Value.AsString()
				}
			}
			if (in != "") != tc.content || strings.Contains(in, "sk-proj-abcdefghij") {
				t.Errorf("input attribute = %q, want content=%v and no secret", in, tc.content)
			}
		})
	}
}
