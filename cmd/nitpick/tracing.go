package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/observability"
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
// learn at startup that none will arrive. The investigation exporter is the
// exception: with no key it logs one warning and returns nil.
func tracerFor(cfg config.Observability, log *slog.Logger) (telemetry.Tracer, error) {
	if !cfg.Enabled {
		return nil, nil
	}
	tracers.mu.Lock()
	defer tracers.mu.Unlock()
	if t, ok := tracers.built[cfg]; ok {
		return t, nil
	}
	var t telemetry.Tracer
	var err error
	if cfg.Exporter == config.ExporterInvestigation {
		key, kerr := investigationKey(cfg)
		if kerr != nil {
			warnNoInvestigationKey(cfg, kerr, log)
			return nil, nil
		}
		t, err = telemetry.BuildKeyed(cfg, key, log)
	} else {
		t, err = telemetry.Build(cfg, log)
	}
	if err != nil {
		return nil, err
	}
	tracers.built[cfg] = t
	return t, nil
}

// investigationKeys is where the investigation exporter looks for a key that
// is neither in the environment nor in a file. A test replaces it.
var investigationKeys = func() *observability.Keys {
	return observability.NewKeys(llm.Keystore{}, config.UserConfigDir(nil))
}

func investigationKey(cfg config.Observability) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r, err := observability.ResolveKey(ctx, cfg.Investigation, nil, investigationKeys())
	return r.Key, err
}

// warned remembers which sections already said their key is missing, because a
// command asks for a tracer several times and one warning is enough.
var warned = struct {
	mu   sync.Mutex
	seen map[config.Observability]bool
}{seen: map[config.Observability]bool{}}

// warnNoInvestigationKey is the one place a missing key is reported. Tracing
// is best effort for this exporter: unlike a collector the operator named
// with headers_env, a key can be missing because a keystore entry was never
// made on this machine, and that must not stop a review.
func warnNoInvestigationKey(cfg config.Observability, err error, log *slog.Logger) {
	warned.mu.Lock()
	first := !warned.seen[cfg]
	warned.seen[cfg] = true
	warned.mu.Unlock()
	if !first {
		return
	}
	if log == nil {
		log = slog.Default()
	}
	log.Warn("investigation tracing is off for this run: "+err.Error(), "fix", "nitpick observability status")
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
