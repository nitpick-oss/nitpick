package main

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/login"
)

// signedIn is what nitpick login left for the configured server, when it is usable.
// Every way it is not usable is said once on the log with what to do, because a review
// that quietly stopped using the notary costs money and reads as nothing at all.
func signedIn(cfg *config.Config, log *slog.Logger, store *login.Store, now time.Time) (login.Credentials, bool) {
	if cfg == nil || cfg.Server.URL == "" {
		return login.Credentials{}, false
	}
	creds, ok, err := store.Load(context.Background(), cfg.Server.URL)
	switch {
	case err != nil:
		log.Warn("the server sign-in could not be read; reviewing without it", "server", cfg.Server.URL, "error", err)
		return login.Credentials{}, false
	case !ok:
		log.Warn("server.url is set but this machine is not signed in; reviewing without the notary and insights", "server", cfg.Server.URL, "fix", "nitpick login -url "+cfg.Server.URL)
		return login.Credentials{}, false
	case creds.Expired(now):
		log.Warn("the server sign-in has expired; reviewing without the notary and insights", "server", cfg.Server.URL, "fix", "nitpick login -url "+cfg.Server.URL)
		return login.Credentials{}, false
	}
	return creds, true
}

func defaultStore() *login.Store { return login.NewStore(llm.Keystore{}, login.DefaultDir()) }

// openStore is how a review gets at the sign-in. A test replaces it so that none of them
// reads the keystore of whoever runs the suite.
var openStore = defaultStore

// useServer points the notary at the signed-in server when nothing else configures it.
//
// A flag, an audience, or a token in the environment is a person choosing a notary and
// how to reach it, and the stored sign-in must not override that or lend its token to a
// different address. Only a run that names no notary at all gets the default.
func (n *notaryFlags) useServer(cfg *config.Config, log *slog.Logger) {
	if n.url != "" || n.oidcAudience != "" || strings.TrimSpace(os.Getenv(EnvNotaryToken)) != "" {
		return
	}
	if creds, ok := signedIn(cfg, log, openStore(), time.Now()); ok && creds.Notary != "" {
		n.url, n.stored = creds.Server, creds.Notary
	}
}

// useServer is the same rule for the insights report.
func (i *insightsFlags) useServer(cfg *config.Config, log *slog.Logger) {
	if i.url != "" || strings.TrimSpace(os.Getenv(EnvInsightsToken)) != "" {
		return
	}
	// The notary's check has already said, once, why a sign-in is not usable.
	if creds, ok := signedIn(cfg, slog.New(slog.DiscardHandler), openStore(), time.Now()); ok && creds.Insights != "" {
		i.url, i.stored = creds.Server, creds.Insights
	}
}
