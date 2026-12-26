// Command nitpick-server hosts nitpick's hosted components behind one listener,
// one sign-in and one web interface. The notary is the first component.
//
// It replaces nitpick-server: the flags, the NITPICK_NOTARY_TOKENS variable and
// the data directory are the same, so a deployment changes its binary name and
// nothing else. Without a -config nothing new is switched on.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"gorm.io/gorm"

	"github.com/nitpick-oss/nitpick/internal/database"
	"github.com/nitpick-oss/nitpick/internal/insights"
	"github.com/nitpick-oss/nitpick/internal/notary"
	"github.com/nitpick-oss/nitpick/internal/scim"
	"github.com/nitpick-oss/nitpick/internal/server"
	"github.com/nitpick-oss/nitpick/internal/server/access"
	"github.com/nitpick-oss/nitpick/internal/server/auth"
	"github.com/nitpick-oss/nitpick/internal/server/device"
	"github.com/nitpick-oss/nitpick/internal/server/gateway"
	"github.com/nitpick-oss/nitpick/internal/server/gateway/seal"
	"github.com/nitpick-oss/nitpick/internal/server/idp"
	"github.com/nitpick-oss/nitpick/internal/server/notify"
	"github.com/nitpick-oss/nitpick/internal/server/settings"
	"github.com/nitpick-oss/nitpick/internal/server/state"
	"github.com/nitpick-oss/nitpick/internal/server/users"
)

type tokenFlags []notary.Token

func (t *tokenFlags) String() string { return fmt.Sprint(len(*t)) }

// hashPrefix marks a token whose secret field is already the hex SHA-256.
const hashPrefix = "sha256:"

// Set parses name:role:secret, or name:role:sha256:<hex> for a deployment that
// should not hold the secret at all.
func (t *tokenFlags) Set(v string) error {
	p := strings.SplitN(v, ":", 3)
	if len(p) != 3 || p[0] == "" || p[2] == "" {
		return fmt.Errorf("token must be name:role:secret")
	}
	switch r := notary.Role(p[1]); r {
	case notary.RoleAuthoritative, notary.RoleProvisional, notary.RoleRead:
		if h, ok := strings.CutPrefix(p[2], hashPrefix); ok {
			tok, err := notary.TokenFromHash(p[0], r, h)
			if err != nil {
				return err
			}
			*t = append(*t, tok)
			return nil
		}
		*t = append(*t, notary.NewToken(p[0], r, p[2]))
	default:
		// The role is not repeated: with the parts out of order it is the secret.
		return errors.New("the second part must be a role: authoritative, provisional or read")
	}
	return nil
}

type insightsTokens []insights.Token

func (t *insightsTokens) String() string { return fmt.Sprint(len(*t)) }

// Set parses name:role:secret, or name:role:sha256:<hex>, with the roles write
// and read.
func (t *insightsTokens) Set(v string) error {
	p := strings.SplitN(v, ":", 3)
	if len(p) != 3 || p[0] == "" || p[2] == "" {
		return fmt.Errorf("token must be name:role:secret")
	}
	role := insights.Role(p[1])
	if role != insights.RoleWrite && role != insights.RoleRead {
		return errors.New("the second part must be a role: write or read")
	}
	if h, ok := strings.CutPrefix(p[2], hashPrefix); ok {
		tok, err := insights.TokenFromHash(p[0], role, h)
		if err != nil {
			return err
		}
		*t = append(*t, tok)
		return nil
	}
	*t = append(*t, insights.NewToken(p[0], role, p[2]))
	return nil
}

type scimTokens []scim.Token

func (t *scimTokens) String() string { return fmt.Sprint(len(*t)) }

// Set parses name:secret, or name:sha256:<hex>. A plain secret must be long enough
// that it cannot be guessed, since a provisioning token can create administrators.
func (t *scimTokens) Set(v string) error {
	name, rest, ok := strings.Cut(v, ":")
	if !ok || name == "" || rest == "" {
		return fmt.Errorf("token must be name:secret")
	}
	if h, ok := strings.CutPrefix(rest, hashPrefix); ok {
		tok, err := scim.TokenFromHash(name, h)
		if err != nil {
			return err
		}
		*t = append(*t, tok)
		return nil
	}
	tok, err := scim.NewToken(name, rest)
	if err != nil {
		return err
	}
	*t = append(*t, tok)
	return nil
}

type oidcRules []server.OIDCRule

func (o *oidcRules) String() string { return fmt.Sprint(len(*o)) }

// Set parses component:role:subject-pattern or notary role:subject-pattern.
func (o *oidcRules) Set(v string) error {
	r, err := server.ParseOIDCRule(v)
	if err != nil {
		return err
	}
	*o = append(*o, r)
	return nil
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

// options are the flags. They are a struct so a test can build a server from them
// without a process.
type options struct {
	addr, databaseURL, config, oidcAudience, oidcIssuer, oidcJWKS, secretsDir, forgeURL string
	allowClear                                                                          bool
	allowInexactTables                                                                  bool
	tokens                                                                              tokenFlags
	insightsTokens                                                                      insightsTokens
	scimTokens                                                                          scimTokens
	rules                                                                               oidcRules

	// The token flags as they were typed, for finish to parse.
	rawTokens, rawInsightsTokens, rawSCIMTokens secretFlags
}

// databaseURLEnv names the variable the database URL may come from. It is read after the flags and
// never as a flag's default: the flag package prints defaults in the usage text, and this one
// holds a password.
const databaseURLEnv = "NITPICK_DATABASE_URL"

func databaseURL(flagged string) string {
	if flagged != "" {
		return flagged
	}
	return os.Getenv(databaseURLEnv)
}

// secretFlags keeps values that hold a secret as they were typed. It takes anything, because the
// flag package answers a value a flag refuses by printing it.
type secretFlags []string

func (s *secretFlags) String() string { return fmt.Sprint(len(*s)) }

// Set implements flag.Value.
func (s *secretFlags) Set(v string) error {
	*s = append(*s, v)
	return nil
}

// finish reads what parsing the flags left: the token flags, and what the environment supplies. A
// token that is refused is named by where it stands and never by what it says.
func (o *options) finish() error {
	o.databaseURL = databaseURL(o.databaseURL)
	for _, from := range []struct {
		name  string
		typed []string
		env   string
		into  flag.Value
	}{
		{"-token", o.rawTokens, "NITPICK_NOTARY_TOKENS", &o.tokens},
		{"-scim-token", o.rawSCIMTokens, "NITPICK_SCIM_TOKENS", &o.scimTokens},
		{"-insights-token", o.rawInsightsTokens, "NITPICK_INSIGHTS_TOKENS", &o.insightsTokens},
	} {
		for i, v := range from.typed {
			if err := from.into.Set(v); err != nil {
				return fmt.Errorf("%s number %d: %w", from.name, i+1, err)
			}
		}
		// The variables carry whitespace-separated entries, so a container orchestrator can supply
		// them from a secret and not from argv.
		for i, v := range strings.Fields(os.Getenv(from.env)) {
			if err := from.into.Set(v); err != nil {
				return fmt.Errorf("%s: entry %d: %w", from.env, i+1, err)
			}
		}
	}
	return nil
}

// parseFlags reads the command line. The notary's flags are the ones its old command
// had, with the same names and meanings.
func parseFlags(args []string, stderr io.Writer) (*options, *flag.FlagSet, error) {
	o := &options{}
	fs := flag.NewFlagSet("nitpick-server", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&o.addr, "addr", "127.0.0.1:8484", "listen address")
	fs.StringVar(&o.databaseURL, "database-url", "", "the database the server keeps its state in, postgres:// or mysql:// (default $NITPICK_DATABASE_URL)")
	fs.StringVar(&o.secretsDir, "secrets-dir", settings.DefaultPolicy().SecretDir, "the directory a secret reference stored in the database may point inside (a variable with the prefix "+settings.DefaultPolicy().SecretEnvPrefix+" is also allowed); references in the configuration file are not bounded")
	fs.BoolVar(&o.allowClear, "author-clear", false, "let provisional tokens clear records")
	fs.BoolVar(&o.allowInexactTables, "allow-inexact-tables", false, "start although MySQL tables for role bindings or SCIM compare strings without regard to case (convert them instead)")
	fs.Var(&o.rawTokens, "token", "name:role:secret (repeatable); the secret is hashed on load and never stored")
	fs.Var(&o.rawInsightsTokens, "insights-token", "name:write|read:secret for the insights component (repeatable; also NITPICK_INSIGHTS_TOKENS)")
	fs.Var(&o.rawSCIMTokens, "scim-token", "name:secret or name:sha256:<hex> for the SCIM component (repeatable; also NITPICK_SCIM_TOKENS); a secret is at least 32 characters")
	fs.StringVar(&o.oidcAudience, "oidc-audience", "", "accept GitHub Actions identity tokens minted for this audience")
	fs.StringVar(&o.oidcIssuer, "oidc-issuer", notary.GitHubIssuer, "issuer the identity tokens must name")
	fs.StringVar(&o.oidcJWKS, "oidc-jwks-url", "", "where the issuer publishes its keys (default: issuer/.well-known/jwks)")
	fs.Var(&o.rules, "oidc-allow", "component:role:subject-pattern (notary|insights|gateway) or notary role:subject-pattern; first match per component wins, * matches any run (repeatable)")
	fs.StringVar(&o.forgeURL, "forge-url", os.Getenv("NITPICK_FORGE_URL"), "where the UI's pull request links point, such as https://github.example.com for a GitHub Enterprise server (default https://github.com, or $NITPICK_FORGE_URL)")
	fs.StringVar(&o.config, "config", os.Getenv("NITPICK_SERVER_CONFIG"), "configuration file: components, sign-in providers and roles (default $NITPICK_SERVER_CONFIG)")
	return o, fs, nil
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	// The modes that do something else and exit are read before the rest.
	for _, a := range args {
		if a == "-healthcheck" || a == "--healthcheck" {
			return healthcheck(args, stderr)
		}
	}
	if len(args) > 0 && args[0] == "gateway-keygen" {
		return runGatewayKeygen(stdout, stderr)
	}
	if len(args) > 0 && args[0] == "rotate-gateway-key" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return runRotateGatewayKey(ctx, args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "import" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return runImport(ctx, args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "invite" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return runInvite(ctx, args[1:], stdout, stderr)
	}
	var mode struct{ hash, hashPassword bool }
	flagsOnly := make([]string, 0, len(args))
	for _, a := range args {
		switch a {
		case "-hash", "--hash":
			mode.hash = true
		case "-hash-password", "--hash-password":
			mode.hashPassword = true
		default:
			flagsOnly = append(flagsOnly, a)
		}
	}
	if mode.hash || mode.hashPassword {
		secret, err := io.ReadAll(io.LimitReader(stdin, 1<<20))
		if err != nil {
			_, _ = fmt.Fprintln(stderr, "nitpick-server:", err)
			return 1
		}
		text := trimLineEnd(string(secret))
		if mode.hash {
			_, _ = fmt.Fprintln(stdout, hashPrefix+notary.HashSecret(text))
			return 0
		}
		h, err := auth.HashPassword(text)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, "nitpick-server:", err)
			return 1
		}
		_, _ = fmt.Fprintln(stdout, h)
		return 0
	}

	o, fs, _ := parseFlags(flagsOnly, stderr)
	if err := fs.Parse(flagsOnly); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if err := o.finish(); err != nil {
		_, _ = fmt.Fprintln(stderr, "nitpick-server:", err)
		return 2
	}

	log := slog.New(slog.NewTextHandler(stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	h, closeStore, err := build(ctx, o, log)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "nitpick-server:", err)
		return 2
	}
	defer closeStore()

	log.Info("nitpick-server listening", "addr", o.addr)
	if err := serveUntil(ctx, newServer(o.addr, h, defaultLimits), h, log); err != nil {
		_, _ = fmt.Fprintln(stderr, "nitpick-server:", err)
		return 1
	}
	return 0
}

// shutdownTimeout bounds the HTTP request drain.
const shutdownTimeout = 20 * time.Second

// serveUntil answers requests until ctx ends or the listener fails. It returns once nothing it started
// still needs the database, so the caller may close that: the requests end first, and then what
// they left to be done, such as a password reset email.
func serveUntil(ctx context.Context, srv *http.Server, app interface{ Close(context.Context) error }, log *slog.Logger) error {
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	var failed error
	select {
	case failed = <-errc:
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdown); err != nil {
		log.Warn("some requests were cut off at shutdown", "error", err)
	}
	closeCtx, closeCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer closeCancel()
	if err := app.Close(closeCtx); err != nil {
		log.Warn("some background work was cut off at shutdown", "error", err)
	}
	return failed
}

// healthcheck is -healthcheck: probe /healthz on -addr and exit 0 if the server
// answers, for a container with no shell.
func healthcheck(args []string, stderr io.Writer) int {
	addr := "127.0.0.1:8484"
	for i, a := range args {
		if (a == "-addr" || a == "--addr") && i+1 < len(args) {
			addr = args[i+1]
		}
		if v, ok := strings.CutPrefix(a, "-addr="); ok {
			addr = v
		}
	}
	if err := probe(addr); err != nil {
		_, _ = fmt.Fprintln(stderr, "nitpick-server:", err)
		return 1
	}
	return 0
}

// build assembles the server from the options and the configuration file, and
// returns what to call to close the database. Every check that can fail before the
// first request does so here, including reaching the database and migrating its
// schema, which runs once however many servers start together.
func build(ctx context.Context, o *options, log *slog.Logger) (*server.Server, func(), error) {
	sc, closeStore, err := assemble(ctx, o, log)
	if err != nil {
		return nil, nil, err
	}
	srv, err := newServerFrom(sc)
	if err != nil {
		closeStore()
		return nil, nil, err
	}
	return srv, closeStore, nil
}

// newServerFrom makes the server from an assembled configuration.
func newServerFrom(sc server.Config) (*server.Server, error) { return server.New(sc) }

// assemble is everything build does short of making the server, so what it wired
// can be looked at.
func assemble(ctx context.Context, o *options, log *slog.Logger) (server.Config, func(), error) {
	var zero server.Config
	cfg, err := loadConfig(o.config)
	if err != nil {
		return zero, nil, err
	}
	enabled := map[string]bool{}
	for _, name := range cfg.components() {
		enabled[name] = true
	}
	oidcAuth, err := resolveWorkloadOIDC(cfg, o, enabled)
	if err != nil {
		return zero, nil, err
	}
	db, err := database.Open(ctx, o.databaseURL)
	if err != nil {
		return zero, nil, err
	}
	var models []any
	models = append(models, notary.Models()...)
	models = append(models, insights.Models()...)
	models = append(models, server.Models()...)
	models = append(models, access.Models()...)
	models = append(models, users.Models()...)
	models = append(models, notify.Models()...)
	if enabled["scim"] {
		models = append(models, scim.Models()...)
	}
	if enabled["gateway"] {
		models = append(models, gateway.Models()...)
	}
	if err := db.Migrate(ctx, models...); err != nil {
		_ = db.Close()
		return zero, nil, err
	}
	log.Info("database ready", "engine", string(db.Dialect))
	if err := checkExactTables(ctx, db, o.allowInexactTables, identityModels(enabled["scim"]), models, log); err != nil {
		_ = db.Close()
		return zero, nil, err
	}
	closeStore := func() { _ = db.Close() }

	var notifySealer *seal.Sealer
	if cfg.Gateway.MasterKeyFile != "" {
		if s, serr := loadSealer(cfg, log); serr == nil {
			notifySealer = s
		}
	}
	notifyStore := notify.NewStore(db, notifySealer)
	if notifySealer != nil {
		if err := warnUnreadableSecrets(ctx, notifyStore, notifySealer, log); err != nil {
			_ = db.Close()
			return zero, nil, err
		}
	}
	notifyDisp := notify.NewDispatcher(notifyStore, log)
	closeNotify := closeStore
	closeStore = func() {
		notifyDisp.Close()
		closeNotify()
	}

	// The settings are known before any provider is built, since the database may
	// set up a provider and the file may override what the database says.
	pol := settings.DefaultPolicy()
	pol.SecretDir = o.secretsDir
	resolved, err := resolveSettings(ctx, db, cfg, pol, log)
	if err != nil {
		closeStore()
		return zero, nil, err
	}
	if err := cfg.checkRoleProviders(cfg.configuredProviders(resolved)); err != nil {
		closeStore()
		return zero, nil, err
	}
	userStore := users.NewStore(db)
	userStore.OnError = func(op string, err error) { log.Error("users: "+op, "error", err) }
	built, err := cfg.buildProviders(ctx, resolved, userStore, log)
	if err != nil {
		closeStore()
		return zero, nil, err
	}
	providers := built.list
	if built.staticUsers != nil {
		userStore.WithStaticUsers(built.staticUsers.Has)
	}
	mailer, err := cfg.buildMailer()
	if err != nil {
		closeStore()
		return zero, nil, err
	}

	// Bindings and the audit trail are in the database whether or not the admin
	// component is on: a sign-in is audited either way, and a binding made earlier keeps
	// applying.
	acc := access.NewStore(db)
	acc.Retention = cfg.auditRetention()
	acc.OnError = func(op string, err error) { log.Error("access: "+op, "error", err) }
	// An administrator can provision a token for a component that is on. The roles are
	// the ones its flags take, so a provisioned token is what a flag would have made.
	acc.AllowTokens(provisionable(enabled))

	var components []server.Component
	var directory server.Directory
	for _, name := range cfg.components() {
		// knownComponents refuses any other name before this point.
		if name == "insights" {
			// An administrator who can sign in can make a token, so the component is
			// reachable without a flag when the access component is on, or when OIDC
			// rules target insights.
			hasInsightsOIDC := oidcAuth.HasComponent("insights")
			reachable := ((cfg.grantsRole(string(insights.RoleView)) || enabled["access"]) && len(providers) > 0) || hasInsightsOIDC
			c, err := buildInsights(o, db, reachable, log)
			if err != nil {
				closeStore()
				return zero, nil, err
			}
			if hasInsightsOIDC {
				c.WithOIDC(oidcAuth)
			}
			c.WithOnReview(func(_ context.Context, rev insights.Review) {
				emitReviewNotifications(notifyDisp, cfg.publicURL(), rev)
			})
			components = append(components, c.WithTokens(acc))
			continue
		}
		switch name {
		case "scim":
			c, d, err := buildSCIM(cfg, o, db, acc, log)
			if err != nil {
				closeStore()
				return zero, nil, err
			}
			components, directory = append(components, c), d
			continue
		case "access":
			// Built after the others, once every role is known.
			continue
		case "gateway":
			c, flush, err := buildGateway(ctx, cfg, db, acc, acc, log)
			if err != nil {
				closeStore()
				return zero, nil, err
			}
			if oidcAuth.HasComponent("gateway") {
				c.WithOIDC(oidcAuth)
			}
			closeDB := closeStore
			closeStore = func() {
				flush()
				closeDB()
			}
			components = append(components, c)
			continue
		}
		if name != "notary" {
			continue
		}
		// A notary no machine can write to and no person can open is not a
		// notary that was meant to be started.
		hasNotaryOIDC := oidcAuth.HasComponent("notary")
		if len(o.tokens) == 0 && !hasNotaryOIDC && len(providers) == 0 {
			closeStore()
			return zero, nil, errors.New("give at least one -token or an -oidc-audience with -oidc-allow, or configure a sign-in")
		}
		store := notary.NewDBStore(db)
		c := notary.NewComponent(store, o.tokens, o.allowClear).WithTokens(acc)
		if hasNotaryOIDC {
			c.WithOIDC(&notary.OIDC{Authorizer: oidcAuth})
		}
		components = append(components, c)
	}

	roles, err := cfg.roleMap()
	if err != nil {
		closeStore()
		return zero, nil, err
	}
	userStore.WithReservedUsernames(acc.ReservedUsername(roles))
	cfg.warnAboutGroupRules(log)
	if cfg.localUsersEnabled() {
		var hasStatic func(string) bool
		if built.staticUsers != nil {
			hasStatic = built.staticUsers.Has
		}
		directory = server.CombineDirectories(users.NewDirectory(userStore, hasStatic), directory)
	}
	// A token a person signed in for stops working when they may no longer sign in.
	acc.WithOwnerCheck(access.DirectoryOwnerCheck(directory))
	if enabled["device"] {
		c, err := buildDevice(cfg, enabled, providers, db, acc, directory, trustForwardedFor(resolved), log)
		if err != nil {
			closeStore()
			return zero, nil, err
		}
		components = append(components, c)
	}
	if enabled["idp"] {
		c, err := buildIDP(cfg, providers, db, acc, userStore, log)
		if err != nil {
			closeStore()
			return zero, nil, err
		}
		components = append(components, c)
	}
	if enabled["access"] {
		if (!cfg.grantsRole(string(access.RoleAdmin)) && !cfg.localUsersEnabled()) || len(providers) == 0 {
			closeStore()
			return zero, nil, errors.New("access: give a role rule that grants the admin role to someone who can sign in, or no one could use it")
		}
		known := []server.Role{access.RoleAdmin}
		for _, c := range components {
			if d, ok := c.(server.RoleDeclarer); ok {
				known = append(known, d.Roles()...)
			}
		}
		var ids []string
		for _, p := range providers {
			ids = append(ids, p.ID())
		}
		var staticNames []string
		if built.staticUsers != nil {
			staticNames = built.staticUsers.Names()
		}
		components = append(components, access.NewComponent(acc, known, ids, roles).
			WithSettings(resolved).
			WithUsers(access.UserAdminConfig{
				Store:        userStore,
				LocalEnabled: cfg.localUsersEnabled(),
				StaticUsers:  staticNames,
				Mailer:       mailer,
				PublicURL:    cfg.publicURL(),
			}).
			WithNotifications(access.NotificationConfig{
				Dispatcher: notifyDisp,
				PublicURL:  cfg.publicURL(),
			}).
			WithSystem(access.System{
				Components: cfg.components(), Providers: ids, Database: string(db.Dialect), Started: processStart,
				Limits: connectionLimits(defaultLimits),
			}))
	}
	var onboarding server.Onboarding
	if len(providers) > 0 {
		grantRoles := func(tx *gorm.DB, provider, subject string, grantList []string, createdBy string) error {
			for _, role := range grantList {
				if _, err := acc.CreateInTx(tx, access.Binding{
					Provider: provider,
					Kind:     access.KindUser,
					Selector: subject,
					Role:     role,
				}, createdBy); err != nil {
					return err
				}
			}
			return nil
		}
		var onReset func(context.Context, string)
		if built.password != nil {
			onReset = built.password.ClearAccountLimit
		}
		onboarding = users.NewOnboardingService(userStore, cfg.localUsersEnabled(), grantRoles, onReset).
			WithPasswordResetMail(mailer, cfg.publicURL())
	}
	return server.Config{
		ForgeURL:   o.forgeURL,
		DB:         db,
		Components: components, Providers: providers, Roles: roles,
		Rules: acc, Audit: acc, Directory: directory, Onboarding: onboarding,
		TrustForwardedFor: trustForwardedFor(resolved),
		Sessions:          sessionConfig(resolved),
		Logger:            log,
	}, closeStore, nil
}

// buildDevice builds the device sign-in. It is refused when no one could approve: a sign-in
// that can never be approved starts, answers, and does nothing, which is worse than a server
// that will not start. The tokens it makes are the least that let a person's machine use what
// is on: an insights writer, and a provisional notary client, which cannot clear a record or
// replace a complete one.
func buildDevice(cfg *fileConfig, enabled map[string]bool, providers []server.Provider, db *database.DB, acc *access.Store, directory server.Directory, trustForwarded bool, log *slog.Logger) (*device.Component, error) {
	var approver server.Role
	switch {
	case enabled["insights"]:
		approver = server.Role(insights.RoleView)
	case enabled["access"]:
		approver = access.RoleAdmin
	default:
		return nil, errors.New("device: turn on the insights or the access component, so that a signed-in person can approve a sign-in")
	}
	if len(providers) == 0 || !cfg.grantsRole(string(approver)) {
		return nil, fmt.Errorf("device: give a role rule that grants the %s role to someone who can sign in, or no one could approve a sign-in", approver)
	}
	var grants []device.Grant
	if enabled["insights"] {
		grants = append(grants, device.Grant{Component: "insights", Role: string(insights.RoleWrite)})
	}
	if enabled["notary"] {
		grants = append(grants, device.Grant{Component: "notary", Role: string(notary.RoleProvisional)})
	}
	if enabled["gateway"] {
		grants = append(grants, device.Grant{Component: "gateway", Role: string(gateway.RoleUse)})
	}
	return device.NewComponent(state.New(db), acc, acc, device.Options{
		Approver: approver, Grants: grants, TokenDays: cfg.Device.TokenDays,
		Investigation: device.Investigation{URL: cfg.Device.Investigation.URL, IssuerKeyFile: cfg.Device.Investigation.IssuerKeyFile},
		Directory:     directory, TrustForwardedFor: trustForwarded,
	}, log)
}

// buildIDP builds the identity provider. A client whose role no rule grants is refused:
// it would start, answer, and let no one in.
func buildIDP(cfg *fileConfig, providers []server.Provider, db *database.DB, acc *access.Store, userStore *users.Store, log *slog.Logger) (*idp.Component, error) {
	if len(providers) == 0 {
		return nil, errors.New("idp: configure a sign-in under auth, or no one could sign in to a client")
	}
	keys, err := idp.LoadKeys(cfg.IDP.KeyFiles)
	if err != nil {
		return nil, err
	}
	var clients []idp.Client
	for _, c := range cfg.IDP.Clients {
		if !cfg.grantsRole(c.Role) {
			return nil, fmt.Errorf("idp: client %q needs the %q role, which no role rule grants to anyone", c.ID, c.Role)
		}
		clients = append(clients, idp.Client{ID: c.ID, SecretHash: c.SecretHash, RedirectURIs: c.RedirectURIs, Role: server.Role(c.Role), Name: c.Name, LaunchURL: c.LaunchURL})
	}
	return idp.NewComponent(state.New(db), acc, idp.Options{
		Issuer: cfg.IDP.Issuer, Keys: keys, Clients: clients, EmailDomain: cfg.IDP.EmailDomain, EmailResolver: userStore.TrustedEmail,
	}, log)
}

// buildSCIM builds the SCIM component and the directory the server asks about the
// people it manages. It is refused with no token, since an endpoint nobody can call is
// not one that was meant to be started.
func buildSCIM(cfg *fileConfig, o *options, db *database.DB, audit server.Auditor, log *slog.Logger) (*scim.Component, server.Directory, error) {
	if len(o.scimTokens) == 0 {
		return nil, nil, errors.New("scim: give at least one -scim-token, or set NITPICK_SCIM_TOKENS")
	}
	require := true
	if cfg.SCIM.RequireProvisioned != nil {
		require = *cfg.SCIM.RequireProvisioned
	}
	store := scim.NewStore(db, scim.Config{Provider: cfg.SCIM.Provider, Match: cfg.SCIM.Match, RequireProvisioned: require, BaseURL: cfg.SCIM.BaseURL, Groups: cfg.SCIM.Groups})
	return scim.NewComponent(store, o.scimTokens, audit, log), scim.NewDirectory(store), nil
}

// provisionable is the roles a token may be made with, for each enabled component that
// takes provisioned tokens. SCIM is not one: its token can create administrators, so it
// stays something whoever runs the server sets in the start-up flags.
func provisionable(enabled map[string]bool) map[string][]string {
	out := map[string][]string{}
	if enabled["insights"] {
		out["insights"] = []string{string(insights.RoleWrite), string(insights.RoleRead)}
	}
	if enabled["notary"] {
		out["notary"] = []string{string(notary.RoleAuthoritative), string(notary.RoleProvisional), string(notary.RoleRead)}
	}
	if enabled["gateway"] {
		out["gateway"] = []string{string(gateway.RoleUse)}
	}
	return out
}

// resolveWorkloadOIDC builds the shared workload OIDC authorizer from either
// command-line flags or server.yaml. Setting both is refused so neither source
// can silently override the other.
func resolveWorkloadOIDC(cfg *fileConfig, o *options, enabled map[string]bool) (*server.OIDCAuthorizer, error) {
	cliSet := o.oidcAudience != "" || len(o.rules) > 0 || o.oidcJWKS != "" ||
		(o.oidcIssuer != "" && o.oidcIssuer != notary.GitHubIssuer)
	if cfg.OIDC != nil && cliSet {
		return nil, errors.New("oidc is configured in both the configuration file and command-line flags; set it in one place")
	}
	if (o.oidcAudience == "") != (len(o.rules) == 0) {
		return nil, errors.New("-oidc-audience and -oidc-allow go together; a token no rule matches is refused")
	}
	if o.oidcAudience != "" {
		for _, r := range o.rules {
			if !enabled[r.Component] {
				return nil, fmt.Errorf("-oidc-allow: component %q is not in components", r.Component)
			}
		}
		issuer := o.oidcIssuer
		if issuer == "" {
			issuer = notary.GitHubIssuer
		}
		verifier := server.NewOIDCVerifier(issuer, o.oidcAudience, o.oidcJWKS, nil)
		return server.NewOIDCAuthorizer(verifier, o.rules), nil
	}
	return cfg.workloadOIDC()
}

// buildInsights builds the insights component over the database. It fails at
// startup unless a static token, an insights OIDC rule, or a browser sign-in
// can reach the component.
func buildInsights(o *options, db *database.DB, reachable bool, log *slog.Logger) (*insights.Component, error) {
	if len(o.insightsTokens) == 0 && !reachable {
		return nil, errors.New("insights: give at least one -insights-token, an insights OIDC rule, turn on the access component and a sign-in so an administrator can make one, or a role rule that grants the insights role to someone who can sign in")
	}
	return insights.NewComponent(insights.NewStore(db), o.insightsTokens, log), nil
}

// connLimits bound how long one connection may hold a goroutine and a file
// descriptor. Without them a client with no token can open connections, send
// one request each, and never close them: the server answers every one and then
// waits on them for ever, until it has no descriptors left for anyone else.
type connLimits struct {
	// header is the time to read a request's headers.
	header time.Duration
	// read is the time to read a whole request, body included. A record can be
	// tens of megabytes, so it is generous, and it ends a client that sends the
	// headers and stalls.
	read  time.Duration
	write time.Duration
	// idle is how long a kept-alive connection may wait for its next request.
	idle time.Duration
}

// processStart is when this process began, read as the package loads. The System page reports uptime from
// it, so a start that waits on a migration lock is not reported as minutes younger than it is.
var processStart = time.Now()

// connectionLimits names the limits a server enforces on a connection, as the System page shows them,
// so a timeout set in front of the server can be set above them on purpose.
func connectionLimits(l connLimits) map[string]string {
	return map[string]string{
		"read_header": l.header.String(), "read": l.read.String(), "write": l.write.String(), "idle": l.idle.String(),
	}
}

var defaultLimits = connLimits{header: 10 * time.Second, read: 2 * time.Minute, write: 2 * time.Minute, idle: 60 * time.Second}

// newServer is the one place the HTTP server is configured, so a test can drive
// the limits with real sockets.
func newServer(addr string, h http.Handler, l connLimits) *http.Server {
	return &http.Server{
		Addr: addr, Handler: h,
		ReadHeaderTimeout: l.header, ReadTimeout: l.read, WriteTimeout: l.write, IdleTimeout: l.idle,
		MaxHeaderBytes: 64 << 10,
	}
}

// probe asks a running server whether it is serving. A listen address of ":8484"
// has no host, and the probe runs in the same container, so it asks localhost.
func probe(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("bad -addr %q: %w", addr, err)
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://" + net.JoinHostPort(host, port) + "/healthz")
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("health check answered %s", resp.Status)
	}
	return nil
}

// trimLineEnd drops one trailing line ending, "\n" or "\r\n", so a secret piped
// from echo on any platform hashes as the client will send it. Nothing else is
// trimmed: a space or a second newline is part of the secret.
func trimLineEnd(s string) string {
	if t, ok := strings.CutSuffix(s, "\r\n"); ok {
		return t
	}
	return strings.TrimSuffix(s, "\n")
}

// identityModels are the tables whose lookups must compare strings exactly: a role
// binding or a SCIM user found by a different case is a different person's access.
func identityModels(scimOn bool) []any {
	models := append(access.Models(), users.Models()...)
	if scimOn {
		models = append(models, scim.Models()...)
	}
	return models
}

// checkExactTables refuses to start on MySQL tables that compare strings loosely when
// access control reads them, and warns about the rest. A database first made by an
// earlier release has such tables, because the migration changes only the tables it
// creates. Starting anyway is a choice the operator makes by name, not a default.
func checkExactTables(ctx context.Context, db *database.DB, allow bool, identity, all []any, log *slog.Logger) error {
	strict, err := db.InexactTables(ctx, identity...)
	if err != nil {
		return fmt.Errorf("check the table collations: %w", err)
	}
	if len(strict) > 0 {
		const fix = "ALTER TABLE <table> CONVERT TO CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_bin"
		if !allow {
			return fmt.Errorf("these tables compare strings without regard to case, and role bindings or SCIM look people up in them: %v. Convert each (%s) or start with -allow-inexact-tables", strict, fix)
		}
		log.Warn("starting with tables that compare strings without regard to case", "tables", strict, "fix", fix)
	}
	rest, err := db.InexactTables(ctx, all...)
	if err != nil {
		log.Warn("could not check the table collations", "error", err)
		return nil
	}
	if len(rest) > len(strict) {
		log.Warn("some tables compare strings without regard to case", "tables", rest)
	}
	return nil
}
