package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/login"
	"github.com/nitpick-oss/nitpick/internal/wire"
)

// EnvGatewayToken carries a static gateway token for CI or headless runs, so
// it never appears in argv or a process listing.
const EnvGatewayToken = "NITPICK_GATEWAY_TOKEN"

// gatewayFlags configure an explicit gateway server route from the command line
// (static token or GitHub Actions OIDC), overriding any local `nitpick login`
// sign-in when set.
type gatewayFlags struct {
	url          string
	oidcAudience string
}

func (g *gatewayFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&g.url, "gateway", "", "nitpick-server URL: route model requests through the server's LLM gateway (token in "+EnvGatewayToken+" or -gateway-oidc-audience)")
	fs.StringVar(&g.oidcAudience, "gateway-oidc-audience", "", "authenticate to the gateway with a GitHub Actions identity token for this audience instead of "+EnvGatewayToken)
}

func (g *gatewayFlags) route() (llm.GatewayRoute, bool, error) {
	return g.routeWithEnv(os.Getenv)
}

func (g *gatewayFlags) routeWithEnv(getenv func(string) string) (llm.GatewayRoute, bool, error) {
	if g.url == "" {
		if g.oidcAudience != "" {
			return llm.GatewayRoute{}, false, errors.New("-gateway-oidc-audience needs -gateway")
		}
		return llm.GatewayRoute{}, false, nil
	}
	serverURL, err := config.NormalizeServerURL(g.url)
	if err != nil {
		return llm.GatewayRoute{}, false, fmt.Errorf("-gateway: %w", err)
	}
	if token := strings.TrimSpace(getenv(EnvGatewayToken)); token != "" {
		return llm.GatewayRoute{Server: serverURL, Token: token}, true, nil
	}
	if g.oidcAudience != "" {
		return llm.GatewayRoute{Server: serverURL, TokenSource: wire.CachedGitHubOIDCToken(g.oidcAudience)}, true, nil
	}
	return llm.GatewayRoute{}, false, fmt.Errorf("-gateway needs a credential: set %s or pass -gateway-oidc-audience", EnvGatewayToken)
}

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
	if i.url != "" || i.oidcAudience != "" || strings.TrimSpace(os.Getenv(EnvInsightsToken)) != "" {
		return
	}
	// The notary's check has already said, once, why a sign-in is not usable.
	if creds, ok := signedIn(cfg, slog.New(slog.DiscardHandler), openStore(), time.Now()); ok && creds.Insights != "" {
		i.url, i.stored = creds.Server, creds.Insights
	}
}

// gatewayContext attaches the server's gateway to ctx when the configuration asks for it, so
// every model built under it calls the server and none calls a provider directly.
//
// It fails when it cannot, and does not fall back to the person's own keys. A person whose
// requests are meant to be counted and capped, and whose sign-in has run out, would otherwise
// spend outside the cap without a word. The error says what to run.
func gatewayContext(ctx context.Context, cfg *config.Config, log *slog.Logger, store *login.Store, now time.Time) (context.Context, error) {
	return gatewayContextWithFlags(ctx, cfg, gatewayFlags{}, log, store, now)
}

func gatewayContextWithFlags(ctx context.Context, cfg *config.Config, gf gatewayFlags, log *slog.Logger, store *login.Store, now time.Time) (context.Context, error) {
	if route, ok, err := gf.route(); err != nil {
		return ctx, err
	} else if ok {
		return llm.WithGateway(ctx, route), nil
	}
	if cfg == nil || !cfg.Server.Gateway {
		return ctx, nil
	}
	creds, ok := signedIn(cfg, log, store, now)
	switch {
	case !ok:
		return ctx, fmt.Errorf("server.gateway is on, so model requests go through %s, and this machine is not signed in to it.\nRun: nitpick login -url %s\nOr set server.gateway: false to use your own keys", cfg.Server.URL, cfg.Server.URL)
	case creds.Gateway == "":
		return ctx, fmt.Errorf("server.gateway is on, but the sign-in to %s has no gateway token: the server's gateway may be off.\nAsk whoever runs it, then run: nitpick login -url %s", cfg.Server.URL, cfg.Server.URL)
	}
	return llm.WithGateway(ctx, llm.GatewayRoute{Server: creds.Server, Token: creds.Gateway}), nil
}
