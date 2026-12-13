package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/telemetry"
)

// traceFlushTimeout bounds how long exit waits for queued spans. A collector
// that is down must cost the operator seconds, not the review's exit code.
const traceFlushTimeout = 5 * time.Second

// tracers are the exporters this process built. A command builds an engine more
// than once (the MCP server does it per tool call), and an exporter owns a
// queue and a connection, so each distinct setting gets one and all of them are
// flushed together when the process ends.
var tracers = struct {
	mu    sync.Mutex
	built map[config.Observability]telemetry.Tracer
}{built: map[config.Observability]telemetry.Tracer{}}

// tracerFor returns the exporter the operator configured, or nil when the
// section is off so callers leave the model layer untouched. A section that is
// on and cannot be built is an error: an operator who asked for traces should
// learn at startup that none will arrive.
func tracerFor(cfg config.Observability, log *slog.Logger) (telemetry.Tracer, error) {
	if !cfg.Enabled {
		return nil, nil
	}
	tracers.mu.Lock()
	defer tracers.mu.Unlock()
	if t, ok := tracers.built[cfg]; ok {
		return t, nil
	}
	t, err := telemetry.Build(cfg, log)
	if err != nil {
		return nil, err
	}
	tracers.built[cfg] = t
	return t, nil
}

func attachClientTracer(client *llm.Client, cfg config.Observability, log *slog.Logger) error {
	tracer, err := tracerFor(cfg, log)
	if err != nil {
		return err
	}
	if tracer != nil {
		client.UseTracer(tracer)
	}
	return nil
}

// flushTraces sends what is queued and forgets the exporters. A failure is
// logged by the exporter's own handler and never changes the exit status.
func flushTraces() {
	tracers.mu.Lock()
	built := tracers.built
	tracers.built = map[config.Observability]telemetry.Tracer{}
	tracers.mu.Unlock()
	if len(built) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), traceFlushTimeout)
	defer cancel()
	for _, t := range built {
		_ = t.Shutdown(ctx)
	}
}
