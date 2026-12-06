package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	colltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

type sink struct {
	mu    sync.Mutex
	names []string
	raw   [][]byte
}

func newSink(t *testing.T) (*sink, *httptest.Server) {
	t.Helper()
	s := &sink{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var msg colltrace.ExportTraceServiceRequest
		_ = proto.Unmarshal(body, &msg)
		s.mu.Lock()
		s.raw = append(s.raw, body)
		for _, rs := range msg.GetResourceSpans() {
			for _, ss := range rs.GetScopeSpans() {
				for _, sp := range ss.GetSpans() {
					s.names = append(s.names, sp.GetName())
				}
			}
		}
		s.mu.Unlock()
	}))
	t.Cleanup(srv.Close)
	return s, srv
}

func (s *sink) seen() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.names...)
}

func observed(endpoint string) config.Observability {
	o := config.DefaultObservability()
	o.Enabled, o.Endpoint = true, endpoint
	return o
}

func TestTracingOffBuildsNothingAndLeavesTheModelLayerAlone(t *testing.T) {
	got, err := tracerFor(config.DefaultObservability(), slog.New(slog.DiscardHandler))
	if err != nil || got != nil {
		t.Fatalf("a disabled section built %v, %v", got, err)
	}
	cfg := config.Defaults()
	engine, err := newEngine(context.Background(), &reviewFlags{}, t.TempDir(), cfg,
		vcs.NewLocal(t.TempDir(), io.Discard), vcs.Ref{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if engine.Tracer != nil {
		t.Fatal("tracing is off by default and the engine got a tracer anyway")
	}
	if len(tracers.built) != 0 {
		t.Fatalf("%d exporters built with tracing off", len(tracers.built))
	}
}

func TestOneExporterServesEveryEngineBuiltWithTheSameSettings(t *testing.T) {
	t.Cleanup(flushTraces)
	_, srv := newSink(t)
	a, err := tracerFor(observed(srv.URL), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := tracerFor(observed(srv.URL), slog.New(slog.DiscardHandler))
	if a == nil || a != b {
		t.Fatalf("two engines built two exporters: %p %p", a, b)
	}
}

func TestAnOperatorWhoAskedForTracesIsToldAtStartupWhenNoneCanBeSent(t *testing.T) {
	cfg := config.DefaultObservability()
	cfg.Enabled, cfg.Exporter = true, config.ExporterLangfuse
	cfg.Langfuse.Host = "http://localhost:3000"
	cfg.Langfuse.PublicKeyEnv, cfg.Langfuse.SecretKeyEnv = "NITPICK_TEST_LF_PUB", "NITPICK_TEST_LF_SEC"
	loaded := config.Defaults()
	loaded.Observability = cfg
	_, err := newEngine(context.Background(), &reviewFlags{}, t.TempDir(), loaded,
		vcs.NewLocal(t.TempDir(), io.Discard), vcs.Ref{}, slog.New(slog.DiscardHandler))
	if err == nil || !strings.Contains(err.Error(), "NITPICK_TEST_LF_SEC") {
		t.Fatalf("newEngine = %v, want a startup error naming the unset key", err)
	}
}

// A review through the real command: the config loader, newEngine, the roles
// its Models function builds, a fake provider endpoint, and the exporter that
// flushTraces drains. The operator's settings sit in a user-level file, the one
// place a pull request cannot reach.
func TestAReviewRunByTheCommandReachesTheCollectorWithItsModelCalls(t *testing.T) {
	t.Cleanup(flushTraces)
	got, srv := newSink(t)
	userDir := t.TempDir()
	// TestMain switches the user-level file off so a developer's own settings
	// cannot leak into a test. This one is about that file, so it opts back in.
	t.Setenv(config.EnvNoUserConfig, "")
	t.Setenv("XDG_CONFIG_HOME", userDir)
	if err := os.MkdirAll(filepath.Join(userDir, "nitpick"), 0o755); err != nil {
		t.Fatal(err)
	}
	userCfg := "observability:\n  enabled: true\n  exporter: otlp\n  endpoint: " + srv.URL + "\n  capture_content: false\n"
	if err := os.WriteFile(filepath.Join(userDir, "nitpick", config.UserFile), []byte(userCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	model := newFakeModel(t)
	repo := gitRepo(t, model)
	if _, err := reviewJSON(t, repo); err != nil {
		t.Fatalf("review: %v", err)
	}
	flushTraces()

	count := map[string]int{}
	for _, n := range got.seen() {
		count[n]++
	}
	if count["review"] != 1 || count["model.call"] == 0 || count["stage.generation"] == 0 || count["stage.triage"] == 0 {
		t.Fatalf("collector received %v, want one review run with its stages and model calls", count)
	}
	if want := int(model.calls.Load()); count["model.call"] != want {
		t.Fatalf("collector saw %d model calls, the model answered %d", count["model.call"], want)
	}
	for _, raw := range got.raw {
		if bytes.Contains(raw, []byte("http.Get")) || bytes.Contains(raw, []byte("resp may be nil")) {
			t.Fatal("source or model text reached the collector with capture_content false")
		}
	}
}

func TestAReviewWithTracingOffSendsNothingEvenWithACollectorRunning(t *testing.T) {
	t.Cleanup(flushTraces)
	got, srv := newSink(t)
	userDir := t.TempDir()
	t.Setenv(config.EnvNoUserConfig, "")
	t.Setenv("XDG_CONFIG_HOME", userDir)
	if err := os.MkdirAll(filepath.Join(userDir, "nitpick"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Same file as the test above with the one switch off: the collector is
	// named and reachable, so only the switch explains the silence.
	userCfg := "observability:\n  enabled: false\n  exporter: otlp\n  endpoint: " + srv.URL + "\n"
	if err := os.WriteFile(filepath.Join(userDir, "nitpick", config.UserFile), []byte(userCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	model := newFakeModel(t)
	if _, err := reviewJSON(t, gitRepo(t, model)); err != nil {
		t.Fatalf("review: %v", err)
	}
	flushTraces()
	if n := got.seen(); len(n) != 0 {
		t.Fatalf("a disabled section sent %v", n)
	}
	if model.calls.Load() == 0 {
		t.Fatal("the review made no model calls, so the silence above proves nothing")
	}
}
