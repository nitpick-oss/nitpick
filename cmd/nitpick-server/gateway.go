package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/nitpick-oss/nitpick/internal/database"
	"github.com/nitpick-oss/nitpick/internal/server"
	"github.com/nitpick-oss/nitpick/internal/server/access"
	"github.com/nitpick-oss/nitpick/internal/server/gateway"
	"github.com/nitpick-oss/nitpick/internal/server/gateway/seal"
	"github.com/nitpick-oss/nitpick/internal/server/notify"
	"github.com/nitpick-oss/nitpick/internal/telemetry"
)

// loadSealer builds the sealer from the configured master key files. The first is the key new
// values are sealed under; the others only open what an earlier key sealed. A key file other
// accounts can read is reported and not refused: a Kubernetes secret mount is group-readable by
// default, and a server that would not start there could not be deployed.
func loadSealer(cfg *fileConfig, log *slog.Logger) (*seal.Sealer, error) {
	g := cfg.Gateway
	current, err := seal.ReadKeyFile(g.MasterKeyFile)
	if err != nil {
		return nil, fmt.Errorf("gateway: %w", err)
	}
	var previous []seal.Key
	for _, path := range g.PreviousKeyFiles {
		k, err := seal.ReadKeyFile(path)
		if err != nil {
			return nil, fmt.Errorf("gateway: previous key: %w", err)
		}
		previous = append(previous, k)
	}
	for _, path := range append([]string{g.MasterKeyFile}, g.PreviousKeyFiles...) {
		if msg := seal.KeyFileExposure(path); msg != "" {
			log.Warn("gateway: " + msg)
		}
	}
	s, err := seal.New(current, previous...)
	if err != nil {
		return nil, fmt.Errorf("gateway: %w", err)
	}
	return s, nil
}

// buildGateway builds the gateway component. It proves the master key works before the server
// listens, because a gateway that cannot open its keys would start, answer, and fail every call.
func buildGateway(ctx context.Context, cfg *fileConfig, db *database.DB, audit server.Auditor, tokens server.TokenSource, log *slog.Logger) (*gateway.Component, func(), error) {
	sealer, err := loadSealer(cfg, log)
	if err != nil {
		return nil, nil, err
	}
	store, err := gateway.NewStore(db, sealer, audit)
	if err != nil {
		return nil, nil, err
	}
	store.OnError = func(op string, err error) { log.Error("gateway: "+op, "error", err) }
	if err := store.Health(ctx); err != nil {
		return nil, nil, fmt.Errorf("gateway: %w", err)
	}
	lost, err := store.Unreadable(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("gateway: %w", err)
	}
	if len(lost) > 0 {
		return nil, nil, fmt.Errorf("gateway: these providers are sealed under a master key that no key file provides: %s. Add the old key file to previous_key_files", strings.Join(lost, ", "))
	}
	providers, err := store.Providers(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("gateway: %w", err)
	}
	stale := 0
	for _, p := range providers {
		if p.NeedsRotation {
			stale++
		}
	}
	if stale > 0 {
		log.Warn("gateway: provider keys are sealed under an earlier master key; move them with nitpick-server rotate-gateway-key, then drop the old key file",
			"keys", stale, "current", sealer.CurrentID())
	}
	tracer, err := telemetry.Build(cfg.Gateway.Observability, log)
	if err != nil {
		return nil, nil, fmt.Errorf("gateway: %w", err)
	}
	flush := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := tracer.Shutdown(ctx); err != nil {
			log.Warn("gateway: " + err.Error())
		}
	}
	return gateway.NewComponent(store, tokens).WithTracer(tracer), flush, nil
}

// runGatewayKeygen prints a new master key, as text the server reads.
func runGatewayKeygen(stdout, stderr io.Writer) int {
	key, err := seal.GenerateKey()
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "nitpick-server gateway-keygen:", err)
		return 1
	}
	_, _ = fmt.Fprintln(stdout, key)
	return 0
}

// warnUnreadableSecrets says at start-up which webhook signing secrets need the operator. One that
// cannot be opened is not a reason to refuse to start, as a provider key is: only that target's
// deliveries fail, an earlier release's rotation left such secrets behind, and the page that
// replaces one is served by this server.
func warnUnreadableSecrets(ctx context.Context, store *notify.Store, sealer *seal.Sealer, log *slog.Logger) error {
	lost, err := store.Unreadable(ctx, sealer)
	if err != nil {
		return fmt.Errorf("notifications: %w", err)
	}
	if len(lost) > 0 {
		log.Error("notifications: these targets get no deliveries, because no key file opens their signing secret; add the old key file to previous_key_files, or give each a new secret",
			"targets", strings.Join(lost, ", "))
	}
	return nil
}

// runRotateGatewayKey reseals every provider key and webhook signing secret under the current master key. It reads the same
// configuration the server does, so the key files named there are the ones it uses: put the new
// key first in master_key_file and the old one in previous_key_files, run this, then remove the old.
func runRotateGatewayKey(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("nitpick-server rotate-gateway-key", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", os.Getenv("NITPICK_SERVER_CONFIG"), "configuration file (default $NITPICK_SERVER_CONFIG)")
	url := fs.String("database-url", "", "the database the server keeps its state in (default $NITPICK_DATABASE_URL)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	fail := func(err error) int {
		_, _ = fmt.Fprintln(stderr, "nitpick-server rotate-gateway-key:", err)
		return 1
	}
	if *configPath == "" {
		_, _ = fmt.Fprintln(stderr, "nitpick-server rotate-gateway-key: -config is required: it names the key files")
		return 2
	}
	cfg, err := loadConfig(*configPath)
	if err != nil {
		return fail(err)
	}
	if !cfg.enabled("gateway") {
		return fail(errors.New("the configuration does not turn the gateway on, so there are no keys to rotate"))
	}
	log := slog.New(slog.NewTextHandler(stderr, nil))
	sealer, err := loadSealer(cfg, log)
	if err != nil {
		return fail(err)
	}
	db, err := database.Open(ctx, databaseURL(*url))
	if err != nil {
		return fail(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.Migrate(ctx, slices.Concat(access.Models(), gateway.Models(), notify.Models())...); err != nil {
		return fail(err)
	}
	const by = "cli:nitpick-server"
	audit := access.NewStore(db)
	audit.OnError = func(op string, err error) { log.Warn("key rotation: "+op, "error", err) }
	store, err := gateway.NewStore(db, sealer, audit)
	if err != nil {
		return fail(err)
	}
	moved, err := store.RotateKeys(ctx, by)
	if err != nil {
		return fail(err)
	}
	_, _ = fmt.Fprintf(stdout, "%d provider keys are now sealed under key %s\n", moved, sealer.CurrentID())
	moved, err = notify.NewStore(db, sealer).RotateSecrets(ctx, sealer)
	if err != nil {
		return fail(fmt.Errorf("the webhook signing secrets were not moved, so keep the old key file: %w", err))
	}
	audit.Record(ctx, server.AuditEvent{Actor: by, Action: "notification.secret.rotate", Target: sealer.CurrentID(), Outcome: "ok", Detail: fmt.Sprintf("%d secrets", moved)})
	_, _ = fmt.Fprintf(stdout, "%d webhook signing secrets are now sealed under key %s\n", moved, sealer.CurrentID())
	return 0
}
