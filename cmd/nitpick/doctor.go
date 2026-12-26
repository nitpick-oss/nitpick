package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/login"
	"github.com/nitpick-oss/nitpick/internal/observability"
	"github.com/nitpick-oss/nitpick/internal/redact"
	llms "github.com/nocturnium/llm-go-sdk/v6"
)

type doctorStatus string

const (
	doctorOK   doctorStatus = "ok"
	doctorWarn doctorStatus = "warn"
	doctorFail doctorStatus = "fail"
	doctorSkip doctorStatus = "skip"
)

type doctorCheck struct {
	Name   string       `json:"name"`
	Status doctorStatus `json:"status"`
	Detail string       `json:"detail"`
	Fix    string       `json:"fix,omitempty"`
}

type doctorReport struct {
	OK     bool          `json:"ok"`
	Checks []doctorCheck `json:"checks"`
}

// doctorEnv holds the external dependencies of `nitpick doctor` so tests run
// offline against temp directories, stub HTTP servers, and fake keystores.
type doctorEnv struct {
	out, errOut     io.Writer
	http            *http.Client
	store           *login.Store
	obsKeys         *observability.Keys
	loadConfig      func(repo, configPath string) (*config.Config, error)
	buildModel      func(ctx context.Context, spec config.ModelSpec) (*llm.Client, error)
	probeDirect     func(ctx context.Context, spec config.ModelSpec) (time.Duration, error)
	checkBranchRule func(ctx context.Context, owner, repo string) (branch string, required bool, err error)
	getenv          func(string) string
	now             func() time.Time
}

func defaultDoctorEnv() *doctorEnv {
	httpClient := &http.Client{
		Timeout:       20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return &doctorEnv{
		out:        os.Stdout,
		errOut:     os.Stderr,
		http:       httpClient,
		store:      openStore(),
		obsKeys:    observability.NewKeys(llm.Keystore{}, config.UserConfigDir(nil)),
		loadConfig: loadConfig,
		buildModel: llm.BuildContext,
		probeDirect: func(ctx context.Context, spec config.ModelSpec) (time.Duration, error) {
			zero := 0
			spec.MaxRetries = &zero
			client, err := llm.BuildContext(ctx, spec)
			if err != nil {
				return 0, err
			}
			started := time.Now()
			_, err = client.ToolChat(ctx,
				[]llms.Message{{Role: llms.RoleUser, Content: "ok"}},
				llms.WithMaxTokens(1),
			)
			return time.Since(started), err
		},
		checkBranchRule: func(ctx context.Context, owner, repo string) (string, bool, error) {
			gh, err := githubProvider("")
			if err != nil {
				return "", false, err
			}
			branch, _, err := gh.DefaultBranchHead(ctx, owner, repo)
			if err != nil {
				return "", false, err
			}
			required, err := gh.RequiresReview(ctx, owner, repo, branch)
			return branch, required, err
		},
		getenv: os.Getenv,
		now:    time.Now,
	}
}

func runDoctor(ctx context.Context, args []string) error {
	return defaultDoctorEnv().run(ctx, args)
}

func (e *doctorEnv) run(ctx context.Context, args []string) error {
	var (
		repo       string
		configPath string
		format     string
		probe      bool
		gwFlags    gatewayFlags
	)

	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(e.errOut)
	fs.StringVar(&repo, "repo", ".", "repository root")
	fs.StringVar(&configPath, "config", "", "path to .nitpick.yaml")
	fs.StringVar(&format, "format", "text", "output format: text or json")
	fs.BoolVar(&probe, "probe", false, "send a 1-token test call to the resolved review model")
	gwFlags.register(fs)
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "Usage: nitpick doctor [flags]\n\n"+
			"Checks configuration, server reachability, sign-in or OIDC credentials, gateway budgets and models,\n"+
			"provider credentials, and observability setup. Pass -probe to send a 1-token test call\n"+
			"to the resolved review model.\n\nFlags:")
		fs.PrintDefaults()
	}

	if err := fs.Parse(args); err != nil {
		return err
	}
	if format != "text" && format != "json" {
		return fmt.Errorf("unknown format %q; use text or json", format)
	}
	if gwFlags.url == "" && gwFlags.oidcAudience != "" {
		return errors.New("-gateway-oidc-audience needs -gateway")
	}

	report := e.diagnose(ctx, repo, configPath, gwFlags, probe)
	if err := e.render(report, format, probe); err != nil {
		return err
	}
	failed := countStatus(report.Checks, doctorFail)
	if failed > 0 {
		return fmt.Errorf("doctor found %d failing check(s)", failed)
	}
	return nil
}

func (e *doctorEnv) diagnose(ctx context.Context, repo, configPath string, gwFlags gatewayFlags, probe bool) doctorReport {
	var checks []doctorCheck

	root, err := filepath.Abs(repo)
	if err != nil {
		checks = append(checks, doctorCheck{
			Name:   "config",
			Status: doctorFail,
			Detail: fmt.Sprintf("resolve repo path: %v", err),
		})
		return doctorReport{OK: false, Checks: checks}
	}

	cfg, err := e.loadConfig(root, configPath)
	if err != nil {
		checks = append(checks, doctorCheck{
			Name:   "config",
			Status: doctorFail,
			Detail: err.Error(),
			Fix:    "fix the configuration error or run `nitpick explain-config`",
		})
		return doctorReport{OK: false, Checks: checks}
	}

	if gwFlags.url != "" {
		normalized, normErr := config.NormalizeServerURL(gwFlags.url)
		if normErr != nil {
			checks = append(checks, doctorCheck{
				Name:   "server",
				Status: doctorFail,
				Detail: fmt.Sprintf("invalid -gateway URL: %v", normErr),
				Fix:    "pass an https:// URL (or http://localhost for local testing)",
			})
			return doctorReport{OK: false, Checks: checks}
		}
		gwFlags.url = normalized
		cfgCopy := *cfg
		cfgCopy.Server.URL = normalized
		cfgCopy.Server.Gateway = true
		cfg = &cfgCopy
	}

	reviewSpec := cfg.Models.ResolveModel(config.RoleReview)
	hasReview := strings.TrimSpace(reviewSpec.Provider) != "" && strings.TrimSpace(reviewSpec.Model) != ""
	if !hasReview {
		checks = append(checks, doctorCheck{
			Name:   "config",
			Status: doctorFail,
			Detail: "no review model configured",
			Fix:    "run `nitpick init` or set models.default in .nitpick.yaml",
		})
	} else {
		detail := fmt.Sprintf("review=%s/%s", reviewSpec.Provider, reviewSpec.Model)
		if cfg.Source != "" {
			detail += fmt.Sprintf(" (%s)", cfg.Source)
		}
		if cfg.Server.Gateway {
			detail += ", server.gateway=true"
		}
		checks = append(checks, doctorCheck{
			Name:   "config",
			Status: doctorOK,
			Detail: detail,
		})
	}

	needsGateway := cfg.Server.Gateway || (hasReview && strings.EqualFold(reviewSpec.Provider, llm.ProviderNitpick))

	checks = append(checks, e.checkServer(ctx, cfg))

	creds, loginCheck, hasLogin := e.checkAuth(ctx, cfg, gwFlags, needsGateway)
	checks = append(checks, loginCheck)

	gatewayReady := false
	if needsGateway {
		gwCheck, ok := e.checkGateway(ctx, cfg, creds, hasLogin, reviewSpec, hasReview)
		checks = append(checks, gwCheck)
		gatewayReady = ok
	} else {
		checks = append(checks, doctorCheck{
			Name:   "gateway",
			Status: doctorSkip,
			Detail: "server.gateway is off and review model does not use provider nitpick",
		})
	}

	checks = append(checks, e.checkCredentials(ctx, cfg, needsGateway))
	checks = append(checks, e.checkObservability(ctx, cfg))
	checks = append(checks, e.checkLearningsBranchProtection(ctx, cfg, root))
	checks = append(checks, e.checkProbe(ctx, cfg, creds, gatewayReady, reviewSpec, hasReview, probe))

	return doctorReport{
		OK:     countStatus(checks, doctorFail) == 0,
		Checks: checks,
	}
}

func (e *doctorEnv) checkLearningsBranchProtection(ctx context.Context, cfg *config.Config, root string) doctorCheck {
	if !cfg.Review.Learnings.LearnFromReplies {
		return doctorCheck{
			Name:   "learnings-branch-protection",
			Status: doctorSkip,
			Detail: "review.learnings.learn_from_replies is off",
		}
	}
	repoSlug := strings.TrimSpace(cfg.Review.Learnings.Repository)
	if repoSlug == "" {
		repoSlug = strings.TrimSpace(e.getenv("GITHUB_REPOSITORY"))
	}
	if repoSlug == "" {
		repoSlug = gitRemoteRepo(root)
	}
	owner, repo, ok := strings.Cut(repoSlug, "/")
	if !ok || owner == "" || repo == "" || strings.Contains(repo, "/") {
		return doctorCheck{
			Name:   "learnings-branch-protection",
			Status: doctorWarn,
			Detail: "could not determine GitHub owner/repo for branch-protection check",
			Fix:    "set review.learnings.repository or run `nitpick learn check -repository owner/repo`",
		}
	}
	if e.checkBranchRule == nil {
		return doctorCheck{
			Name:   "learnings-branch-protection",
			Status: doctorSkip,
			Detail: "branch-protection checker unavailable",
		}
	}
	branch, required, err := e.checkBranchRule(ctx, owner, repo)
	if err != nil {
		return doctorCheck{
			Name:   "learnings-branch-protection",
			Status: doctorWarn,
			Detail: fmt.Sprintf("could not check rulesets on %s/%s: %v", owner, repo, err),
			Fix:    fmt.Sprintf("run `nitpick learn check -repository %s/%s` with the GitHub App credential", owner, repo),
		}
	}
	if !required {
		return doctorCheck{
			Name:   "learnings-branch-protection",
			Status: doctorFail,
			Detail: fmt.Sprintf("%s/%s branch %q has no active ruleset requiring approving review; `learn accept` will refuse", owner, repo, branch),
			Fix:    fmt.Sprintf("add a GitHub ruleset requiring pull request approvals on %s and keep the nitpick App off its bypass list", branch),
		}
	}
	return doctorCheck{
		Name:   "learnings-branch-protection",
		Status: doctorOK,
		Detail: fmt.Sprintf("%s/%s branch %q requires approving review (confirm the App is not on its bypass list)", owner, repo, branch),
	}
}

func (e *doctorEnv) checkAuth(ctx context.Context, cfg *config.Config, gwFlags gatewayFlags, needsGateway bool) (login.Credentials, doctorCheck, bool) {
	if gwFlags.url == "" {
		return e.checkLogin(ctx, cfg, needsGateway)
	}
	route, _, err := gwFlags.routeWithEnv(e.getenv)
	if err != nil {
		return login.Credentials{}, doctorCheck{
			Name:   "login",
			Status: doctorFail,
			Detail: err.Error(),
			Fix:    fmt.Sprintf("set %s or pass -gateway-oidc-audience <audience>", EnvGatewayToken),
		}, false
	}
	if route.Token != "" {
		return login.Credentials{Server: route.Server, Gateway: route.Token}, doctorCheck{
			Name:   "login",
			Status: doctorOK,
			Detail: fmt.Sprintf("using %s for %s", EnvGatewayToken, route.Server),
		}, true
	}
	if e.getenv("ACTIONS_ID_TOKEN_REQUEST_URL") == "" || e.getenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN") == "" {
		return login.Credentials{}, doctorCheck{
			Name:   "login",
			Status: doctorFail,
			Detail: fmt.Sprintf("GitHub Actions OIDC environment is absent for audience %q", gwFlags.oidcAudience),
			Fix:    "add `permissions: id-token: write` in GitHub Actions (not available on fork PRs)",
		}, false
	}
	tok, err := route.TokenSource(ctx)
	if err != nil {
		return login.Credentials{}, doctorCheck{
			Name:   "login",
			Status: doctorFail,
			Detail: fmt.Sprintf("failed to mint GitHub OIDC token for audience %q: %v", gwFlags.oidcAudience, err),
			Fix:    "confirm `permissions: id-token: write` and GitHub OIDC endpoint connectivity",
		}, false
	}
	return login.Credentials{Server: route.Server, Gateway: tok}, doctorCheck{
		Name:   "login",
		Status: doctorOK,
		Detail: fmt.Sprintf("minted GitHub Actions OIDC token for %s (audience %s)", route.Server, gwFlags.oidcAudience),
	}, true
}

func (e *doctorEnv) checkServer(ctx context.Context, cfg *config.Config) doctorCheck {
	if cfg.Server.URL == "" {
		return doctorCheck{Name: "server", Status: doctorSkip, Detail: "no server.url configured"}
	}
	started := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.Server.URL+"/healthz", nil)
	if err != nil {
		return doctorCheck{Name: "server", Status: doctorFail, Detail: err.Error()}
	}
	resp, err := e.http.Do(req)
	if err != nil {
		return doctorCheck{
			Name:   "server",
			Status: doctorFail,
			Detail: fmt.Sprintf("could not reach %s/healthz: %v", cfg.Server.URL, err),
			Fix:    fmt.Sprintf("check network connectivity and that %s is running", cfg.Server.URL),
		}
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	elapsed := time.Since(started).Round(time.Millisecond)
	if resp.StatusCode != http.StatusOK {
		return doctorCheck{
			Name:   "server",
			Status: doctorFail,
			Detail: fmt.Sprintf("%s/healthz answered HTTP %d (%s)", cfg.Server.URL, resp.StatusCode, elapsed),
			Fix:    fmt.Sprintf("check the server health on %s", cfg.Server.URL),
		}
	}
	return doctorCheck{
		Name:   "server",
		Status: doctorOK,
		Detail: fmt.Sprintf("%s is reachable (%s)", cfg.Server.URL, elapsed),
	}
}

func (e *doctorEnv) checkLogin(ctx context.Context, cfg *config.Config, needsGateway bool) (login.Credentials, doctorCheck, bool) {
	if cfg.Server.URL == "" {
		if needsGateway {
			return login.Credentials{}, doctorCheck{
				Name:   "login",
				Status: doctorFail,
				Detail: "gateway is required but server.url is not set",
				Fix:    "run `nitpick login -url https://your-server`",
			}, false
		}
		return login.Credentials{}, doctorCheck{Name: "login", Status: doctorSkip, Detail: "no server.url configured"}, false
	}
	creds, ok, err := e.store.Load(ctx, cfg.Server.URL)
	if err != nil {
		return login.Credentials{}, doctorCheck{
			Name:   "login",
			Status: doctorFail,
			Detail: fmt.Sprintf("could not read stored sign-in for %s: %v", cfg.Server.URL, err),
			Fix:    fmt.Sprintf("run `nitpick login -url %s`", cfg.Server.URL),
		}, false
	}
	if !ok {
		status := doctorWarn
		if needsGateway {
			status = doctorFail
		}
		return login.Credentials{}, doctorCheck{
			Name:   "login",
			Status: status,
			Detail: fmt.Sprintf("not signed in to %s", cfg.Server.URL),
			Fix:    fmt.Sprintf("run `nitpick login -url %s`", cfg.Server.URL),
		}, false
	}
	if creds.Expired(e.now()) {
		status := doctorWarn
		if needsGateway {
			status = doctorFail
		}
		return login.Credentials{}, doctorCheck{
			Name:   "login",
			Status: status,
			Detail: fmt.Sprintf("sign-in to %s expired at %s", cfg.Server.URL, creds.ExpiresAt.UTC().Format("2006-01-02 15:04 UTC")),
			Fix:    fmt.Sprintf("run `nitpick login -url %s`", cfg.Server.URL),
		}, false
	}
	var caps []string
	if creds.Gateway != "" {
		caps = append(caps, "gateway")
	}
	if creds.Notary != "" {
		caps = append(caps, "notary")
	}
	if creds.Insights != "" {
		caps = append(caps, "insights")
	}
	if needsGateway && creds.Gateway == "" {
		return creds, doctorCheck{
			Name:   "login",
			Status: doctorFail,
			Detail: fmt.Sprintf("signed in to %s without a gateway token", cfg.Server.URL),
			Fix:    fmt.Sprintf("confirm the server's gateway is enabled, then run `nitpick login -url %s`", cfg.Server.URL),
		}, false
	}
	detail := fmt.Sprintf("signed in to %s (%s)", cfg.Server.URL, strings.Join(caps, ", "))
	if len(caps) == 0 {
		detail = fmt.Sprintf("signed in to %s (no capabilities)", cfg.Server.URL)
	}
	return creds, doctorCheck{Name: "login", Status: doctorOK, Detail: detail}, true
}

func (e *doctorEnv) checkGateway(ctx context.Context, cfg *config.Config, creds login.Credentials, hasLogin bool, reviewSpec config.ModelSpec, hasReview bool) (doctorCheck, bool) {
	if !hasLogin || creds.Gateway == "" {
		return doctorCheck{
			Name:   "gateway",
			Status: doctorSkip,
			Detail: "skipped because gateway sign-in is unavailable",
		}, false
	}
	gw := &gatewayEnv{http: e.http, now: e.now}
	var st standingView
	if err := gw.call(ctx, creds, http.MethodGet, "/standing", nil, &st); err != nil {
		return doctorCheck{
			Name:   "gateway",
			Status: doctorFail,
			Detail: fmt.Sprintf("standing check failed: %v", err),
			Fix:    fmt.Sprintf("run `nitpick gateway status` or `nitpick login -url %s`", creds.Server),
		}, false
	}
	var models struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := gw.call(ctx, creds, http.MethodGet, "/models", nil, &models); err != nil {
		return doctorCheck{
			Name:   "gateway",
			Status: doctorFail,
			Detail: fmt.Sprintf("model list check failed: %v", err),
			Fix:    "run `nitpick gateway status`",
		}, false
	}

	var exhausted []string
	var low []string
	var exhaustedWindow string
	for _, b := range st.Budgets {
		who := "your"
		if b.Scope == "server" {
			who = "the server's"
		}
		if b.LeftUSD <= 0 {
			if exhaustedWindow == "" {
				exhaustedWindow = b.Window
			}
			exhausted = append(exhausted, fmt.Sprintf("%s %s budget exhausted ($%.2f of $%.2f spent, resets %s)",
				who, b.Window, b.SpentUSD+b.HeldUSD, b.LimitUSD, b.ResetsAt.UTC().Format("2006-01-02 15:04 UTC")))
		} else if b.LimitUSD > 0 && b.LeftUSD/b.LimitUSD <= 0.10 {
			low = append(low, fmt.Sprintf("%s %s budget low ($%.2f of $%.2f left)", who, b.Window, b.LeftUSD, b.LimitUSD))
		}
	}
	if len(exhausted) > 0 {
		fix := "run `nitpick gateway status`"
		if exhaustedWindow != "" {
			fix = fmt.Sprintf("run `nitpick gateway request -window %s -amount 25` or wait for reset", exhaustedWindow)
		}
		return doctorCheck{
			Name:   "gateway",
			Status: doctorFail,
			Detail: strings.Join(exhausted, "; "),
			Fix:    fix,
		}, true
	}

	allowed := make([]string, 0, len(models.Data))
	for _, m := range models.Data {
		allowed = append(allowed, m.ID)
	}
	if hasReview && specUsesGateway(cfg, reviewSpec) {
		alias := llm.GatewayAlias(reviewSpec.Provider, reviewSpec.Model)
		if len(allowed) > 0 && !slices.Contains(allowed, alias) {
			return doctorCheck{
				Name:   "gateway",
				Status: doctorWarn,
				Detail: fmt.Sprintf("signed in as %s; review model %q is not in the %d listed gateway models (%s)",
					st.Person, alias, len(allowed), strings.Join(allowed, ", ")),
				Fix: "run `nitpick doctor -probe` to confirm passthrough routing, or update models.review",
			}, true
		}
	}

	if len(low) > 0 {
		return doctorCheck{
			Name:   "gateway",
			Status: doctorWarn,
			Detail: fmt.Sprintf("signed in as %s; %s; %d model(s) available", st.Person, strings.Join(low, "; "), len(allowed)),
			Fix:    "run `nitpick gateway status`",
		}, true
	}

	budgetSummary := "no spend cap"
	if len(st.Budgets) > 0 {
		budgetSummary = fmt.Sprintf("%d active budget(s) within limit", len(st.Budgets))
	}
	return doctorCheck{
		Name:   "gateway",
		Status: doctorOK,
		Detail: fmt.Sprintf("signed in as %s, %s, %d model(s) available", st.Person, budgetSummary, len(allowed)),
	}, true
}

func (e *doctorEnv) checkCredentials(ctx context.Context, cfg *config.Config, needsGateway bool) doctorCheck {
	roles := []struct {
		name string
		spec config.ModelSpec
	}{
		{name: "review", spec: cfg.Models.ResolveModel(config.RoleReview)},
		{name: "triage", spec: cfg.Models.ResolveModel(config.RoleTriage)},
	}
	if fixSpec, ok := cfg.Models.ResolveFix(); ok {
		roles = append(roles, struct {
			name string
			spec config.ModelSpec
		}{name: "fix", spec: fixSpec})
	}
	checked := 0
	var problems []string
	seen := map[string]bool{}
	for _, r := range roles {
		spec := r.spec
		if strings.TrimSpace(spec.Provider) == "" || strings.TrimSpace(spec.Model) == "" {
			continue
		}
		if specUsesGateway(cfg, spec) {
			continue
		}
		key := spec.Provider + "/" + spec.Model
		if seen[key] {
			continue
		}
		seen[key] = true
		checked++
		if _, err := e.buildModel(ctx, spec); err != nil {
			problems = append(problems, fmt.Sprintf("%s (%s): %v", r.name, key, err))
		}
	}
	if checked == 0 {
		if needsGateway {
			return doctorCheck{Name: "credentials", Status: doctorSkip, Detail: "all configured models route through the gateway"}
		}
		return doctorCheck{Name: "credentials", Status: doctorSkip, Detail: "no direct provider models configured"}
	}
	if len(problems) > 0 {
		return doctorCheck{
			Name:   "credentials",
			Status: doctorFail,
			Detail: strings.Join(problems, "; "),
			Fix:    "set the provider API key in the environment or run `nitpick auth set <provider>`",
		}
	}
	return doctorCheck{
		Name:   "credentials",
		Status: doctorOK,
		Detail: fmt.Sprintf("%d direct model credential(s) resolved", checked),
	}
}

func (e *doctorEnv) checkObservability(ctx context.Context, cfg *config.Config) doctorCheck {
	obs := cfg.Observability
	if !obs.Enabled {
		return doctorCheck{Name: "observability", Status: doctorSkip, Detail: "disabled"}
	}
	switch obs.Exporter {
	case config.ExporterInvestigation:
		if obs.HeadersEnv != "" && strings.TrimSpace(e.getenv(obs.HeadersEnv)) != "" {
			return doctorCheck{
				Name:   "observability",
				Status: doctorOK,
				Detail: fmt.Sprintf("investigation (%s) via %s", obs.Investigation.URL, obs.HeadersEnv),
			}
		}
		res, err := observability.ResolveKey(ctx, obs.Investigation, e.getenv, e.obsKeys)
		if err != nil {
			fix := "run `nitpick observability enable`"
			if obs.HeadersEnv != "" {
				fix = fmt.Sprintf("export %s or run `nitpick observability enable`", obs.HeadersEnv)
			}
			return doctorCheck{
				Name:   "observability",
				Status: doctorWarn,
				Detail: fmt.Sprintf("investigation (%s) enabled, but trace credential is missing (%v)", obs.Investigation.URL, err),
				Fix:    fix,
			}
		}
		return doctorCheck{
			Name:   "observability",
			Status: doctorOK,
			Detail: fmt.Sprintf("investigation (%s) via %s", obs.Investigation.URL, res.Detail),
		}
	case config.ExporterLangfuse:
		pub := strings.TrimSpace(e.getenv(obs.Langfuse.PublicKeyEnv))
		sec := strings.TrimSpace(e.getenv(obs.Langfuse.SecretKeyEnv))
		if pub == "" || sec == "" {
			return doctorCheck{
				Name:   "observability",
				Status: doctorWarn,
				Detail: fmt.Sprintf("langfuse (%s) enabled, but %s or %s is unset", obs.Langfuse.Host, obs.Langfuse.PublicKeyEnv, obs.Langfuse.SecretKeyEnv),
				Fix:    fmt.Sprintf("export %s and %s", obs.Langfuse.PublicKeyEnv, obs.Langfuse.SecretKeyEnv),
			}
		}
		return doctorCheck{Name: "observability", Status: doctorOK, Detail: fmt.Sprintf("langfuse (%s)", obs.Langfuse.Host)}
	default:
		if obs.HeadersEnv != "" && strings.TrimSpace(e.getenv(obs.HeadersEnv)) == "" {
			return doctorCheck{
				Name:   "observability",
				Status: doctorWarn,
				Detail: fmt.Sprintf("otlp (%s) enabled, but %s is unset", obs.Endpoint, obs.HeadersEnv),
				Fix:    fmt.Sprintf("export %s or clear observability.headers_env", obs.HeadersEnv),
			}
		}
		return doctorCheck{Name: "observability", Status: doctorOK, Detail: fmt.Sprintf("otlp (%s)", obs.Endpoint)}
	}
}

func (e *doctorEnv) checkProbe(ctx context.Context, cfg *config.Config, creds login.Credentials, gatewayReady bool, reviewSpec config.ModelSpec, hasReview, probe bool) doctorCheck {
	if !probe {
		return doctorCheck{
			Name:   "probe",
			Status: doctorSkip,
			Detail: "not run (pass -probe to send a 1-token test call to the review model)",
		}
	}
	if !hasReview {
		return doctorCheck{Name: "probe", Status: doctorSkip, Detail: "no review model configured"}
	}
	if specUsesGateway(cfg, reviewSpec) {
		if !gatewayReady {
			return doctorCheck{Name: "probe", Status: doctorSkip, Detail: "skipped because gateway check did not pass"}
		}
		return e.probeGateway(ctx, creds, reviewSpec)
	}
	elapsed, err := e.probeDirect(ctx, reviewSpec)
	if err != nil {
		if q, ok := llm.AsProviderBudgetError(err); ok {
			return doctorCheck{
				Name:   "probe",
				Status: doctorFail,
				Detail: redact.Secrets(q.Error()),
				Fix:    "top up credits on your provider account or raise its spend limit",
			}
		}
		return doctorCheck{
			Name:   "probe",
			Status: doctorFail,
			Detail: fmt.Sprintf("direct call to %s/%s failed: %s", reviewSpec.Provider, reviewSpec.Model, summarizeProbeError(err)),
		}
	}
	return doctorCheck{
		Name:   "probe",
		Status: doctorOK,
		Detail: fmt.Sprintf("model %s/%s responded (%s)", reviewSpec.Provider, reviewSpec.Model, elapsed.Round(time.Millisecond)),
	}
}

// probeGateway sends a minimal streamed completion to /v1/gateway/chat/completions
// so it exercises the same SSE path real reviews use and can classify HTTP 402
// budget errors, JSON gateway errors, and HTML proxy 502s without retrying.
func (e *doctorEnv) probeGateway(ctx context.Context, creds login.Credentials, spec config.ModelSpec) doctorCheck {
	alias := llm.GatewayAlias(spec.Provider, spec.Model)
	payload, err := json.Marshal(map[string]any{
		"model":      alias,
		"messages":   []map[string]string{{"role": "user", "content": "ok"}},
		"max_tokens": 1,
		"stream":     true,
	})
	if err != nil {
		return doctorCheck{Name: "probe", Status: doctorFail, Detail: redact.Secrets(err.Error())}
	}
	started := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, creds.Server+"/v1/gateway/chat/completions", bytes.NewReader(payload))
	if err != nil {
		return doctorCheck{Name: "probe", Status: doctorFail, Detail: redact.Secrets(err.Error())}
	}
	req.Header.Set("Authorization", "Bearer "+creds.Gateway)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")

	resp, err := e.http.Do(req)
	if err != nil {
		return doctorCheck{
			Name:   "probe",
			Status: doctorFail,
			Detail: fmt.Sprintf("could not reach %s/v1/gateway/chat/completions: %s", creds.Server, redact.Secrets(err.Error())),
		}
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusOK {
		// Read until the first data chunk or EOF so a gateway that flushes
		// headers and immediately drops the stream is still caught.
		sc := bufio.NewScanner(io.LimitReader(resp.Body, 1<<20))
		sawEvent := false
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if strings.HasPrefix(line, "data:") || strings.HasPrefix(line, "{") {
				sawEvent = true
				break
			}
		}
		elapsed := time.Since(started).Round(time.Millisecond)
		if !sawEvent {
			return doctorCheck{
				Name:   "probe",
				Status: doctorFail,
				Detail: fmt.Sprintf("gateway model %s returned HTTP 200 but closed the stream with no data (%s)", alias, elapsed),
				Fix:    fmt.Sprintf("check server logs on %s for /v1/gateway/chat/completions", creds.Server),
			}
		}
		return doctorCheck{
			Name:   "probe",
			Status: doctorOK,
			Detail: fmt.Sprintf("gateway model %s responded (%s)", alias, elapsed),
		}
	}

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var apiErr struct {
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
			Code    string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &apiErr) == nil && (apiErr.Error.Message != "" || apiErr.Error.Code != "") {
		code := redact.Secrets(apiErr.Error.Code)
		msg := redact.Secrets(apiErr.Error.Message)
		switch {
		case resp.StatusCode == http.StatusPaymentRequired && code == "budget_exceeded":
			return doctorCheck{
				Name:   "probe",
				Status: doctorFail,
				Detail: fmt.Sprintf("server spend cap exceeded: %s", msg),
				Fix:    "run `nitpick gateway status` or `nitpick gateway request`",
			}
		case resp.StatusCode == http.StatusPaymentRequired:
			return doctorCheck{
				Name:   "probe",
				Status: doctorFail,
				Detail: fmt.Sprintf("out of budget (%s): %s", code, msg),
				Fix:    "an administrator needs to top up the upstream provider account or raise its spend limit",
			}
		case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
			return doctorCheck{
				Name:   "probe",
				Status: doctorFail,
				Detail: fmt.Sprintf("gateway rejected credentials (HTTP %d %s): %s", resp.StatusCode, code, msg),
				Fix:    fmt.Sprintf("run `nitpick login -url %s`", creds.Server),
			}
		case resp.StatusCode == http.StatusNotFound:
			return doctorCheck{
				Name:   "probe",
				Status: doctorFail,
				Detail: fmt.Sprintf("model %s unavailable (HTTP 404 %s): %s", alias, code, msg),
				Fix:    "run `nitpick gateway status` to list allowed models",
			}
		default:
			return doctorCheck{
				Name:   "probe",
				Status: doctorFail,
				Detail: fmt.Sprintf("gateway error (HTTP %d %s): %s", resp.StatusCode, code, msg),
				Fix:    fmt.Sprintf("check server and upstream provider health on %s", creds.Server),
			}
		}
	}

	trimmed := strings.TrimSpace(string(raw))
	if strings.HasPrefix(strings.ToLower(trimmed), "<!doctype html") || strings.HasPrefix(strings.ToLower(trimmed), "<html") {
		return doctorCheck{
			Name:   "probe",
			Status: doctorFail,
			Detail: fmt.Sprintf("gateway returned HTTP %d HTML error page (proxy/host error, not a gateway JSON response)", resp.StatusCode),
			Fix:    fmt.Sprintf("check upstream provider budget and server logs on %s for /v1/gateway/chat/completions", creds.Server),
		}
	}
	trimmed = redact.Secrets(trimmed)
	if len(trimmed) > 200 {
		trimmed = trimmed[:200] + "..."
	}
	if trimmed == "" {
		trimmed = http.StatusText(resp.StatusCode)
	}
	return doctorCheck{
		Name:   "probe",
		Status: doctorFail,
		Detail: fmt.Sprintf("gateway returned HTTP %d: %s", resp.StatusCode, trimmed),
	}
}

func (e *doctorEnv) render(report doctorReport, format string, probe bool) error {
	if format == "json" {
		enc := json.NewEncoder(e.out)
		enc.SetIndent("", "  ")
		return enc.Encode(report)
	}
	for _, c := range report.Checks {
		_, _ = fmt.Fprintf(e.out, "[%-4s] %-13s %s\n", c.Status, c.Name, c.Detail)
		if c.Fix != "" {
			_, _ = fmt.Fprintf(e.out, "                     fix: %s\n", c.Fix)
		}
	}
	okN := countStatus(report.Checks, doctorOK)
	warnN := countStatus(report.Checks, doctorWarn)
	failN := countStatus(report.Checks, doctorFail)
	_, _ = fmt.Fprintf(e.out, "\n%d passed, %d warnings, %d failed\n", okN, warnN, failN)
	if !probe && failN == 0 {
		_, _ = fmt.Fprintln(e.out, "Tip: run `nitpick doctor -probe` to send a 1-token test call to the review model.")
	}
	return nil
}

func specUsesGateway(cfg *config.Config, spec config.ModelSpec) bool {
	if strings.EqualFold(strings.TrimSpace(spec.Provider), llm.ProviderNitpick) {
		return true
	}
	if cfg == nil || !cfg.Server.Gateway {
		return false
	}
	own := strings.TrimSpace(spec.APIKeyEnv) != "" ||
		strings.TrimSpace(spec.APIKeyKeyring) != "" ||
		len(spec.CredentialCommand) > 0 ||
		strings.TrimSpace(spec.BaseURL) != "" ||
		strings.EqualFold(strings.TrimSpace(spec.Provider), "ollama") ||
		strings.EqualFold(strings.TrimSpace(spec.Provider), "llamacpp")
	return !own
}

func summarizeProbeError(err error) string {
	var api *llms.APIError
	if errors.As(err, &api) {
		msg := strings.TrimSpace(api.Message)
		if strings.HasPrefix(strings.ToLower(msg), "<!doctype html") || strings.HasPrefix(strings.ToLower(msg), "<html") {
			return fmt.Sprintf("HTTP %d HTML error page", api.StatusCode)
		}
		if msg != "" {
			return fmt.Sprintf("HTTP %d: %s", api.StatusCode, redact.Secrets(msg))
		}
		return fmt.Sprintf("HTTP %d", api.StatusCode)
	}
	return redact.Secrets(err.Error())
}

func countStatus(checks []doctorCheck, want doctorStatus) int {
	n := 0
	for _, c := range checks {
		if c.Status == want {
			n++
		}
	}
	return n
}
