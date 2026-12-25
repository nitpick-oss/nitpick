package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	llms "github.com/nocturnium/llm-go-sdk/v6"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/linters"
	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/md"
	"github.com/nitpick-oss/nitpick/internal/practices"
	"github.com/nitpick-oss/nitpick/internal/prompt"
	"github.com/nitpick-oss/nitpick/internal/review"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

// reviewFlags holds the review command's options.
type reviewFlags struct {
	profile             string
	repo                string
	configPath          string
	base                string
	head                string
	instruction         string
	failOn              string
	maxRounds           int
	stopAt              string
	dryRun              bool
	skipDraft           bool
	allowDegradedTriage bool
	mergeRisk           bool
	verbose             bool
	logFormat           string
	format              string
	noLinters           bool
	full                bool
	swarmPeers          int
	dumpContract        bool
	notary              notaryFlags
	insights            insightsFlags
	gateway             gatewayFlags

	// Pull request selection. When unset, these are read from the CI
	// environment (GitHub Actions or GitLab CI).
	vcsProvider string
	owner       string
	repoName    string
	pr          int
}

// scopedReview runs a review under a command's scope. It is a variable so a
// test can observe what runReview passes it.
var scopedReview = reviewWithScope

func runReview(ctx context.Context, args []string) error {
	return scopedReview(ctx, "review", args, applyReviewScope, configureReview)
}

// defaultReviewMaxTurns and defaultReviewConfidenceFloor are the measured
// defaults for everyday nitpick review: partitioned fast exploration with
// reasoning off over up to five turns, a 0.70 confidence floor, and
// medium-reasoning critique. Explicit review.deep settings override them.
// See docs/findings.md.
const (
	defaultReviewMaxTurns        = 5
	defaultReviewConfidenceFloor = 0.70
)

// applyReviewScope configures nitpick review as the compact multi-agent
// reviewer (partitioned up-to-3-shard sweep + security with reasoning off,
// five turns, 0.70 confidence floor, medium-reasoning critique) unless the
// engineering profile is selected. Explicit operator settings under
// review.deep, review.critique, models.*.reasoning, models.*.temperature, or
// review batch limits are kept.
func applyReviewScope(cfg *config.Config) {
	// The engineering profile packs its design tasks by the configured request
	// limits and validates them under its own expert pipeline, so it keeps its
	// limits, critique setting, and single-pass engine.
	if cfg.Practices.Profile == "engineering" {
		return
	}
	applyDeepReviewScope(cfg)
	builtin := config.Defaults().Review.Deep
	if !cfg.HasExplicit("review.deep.max_turns") && cfg.Review.Deep.MaxTurns == builtin.MaxTurns {
		cfg.Review.Deep.MaxTurns = defaultReviewMaxTurns
	}
	if !cfg.HasExplicit("review.deep.confidence_floor") && cfg.Review.Deep.ConfidenceFloor == builtin.ConfidenceFloor {
		cfg.Review.Deep.ConfidenceFloor = defaultReviewConfidenceFloor
	}
	// Honor an explicit review.critique: false from operators who disabled
	// critique before review switched to the multi-turn engine, unless they
	// configured review.deep.critique directly.
	if cfg.Review.Critique != nil && !*cfg.Review.Critique && !cfg.HasExplicit("review.deep.critique") {
		cfg.Review.Deep.Critique = false
	}
	// Honor explicit model reasoning or temperature overrides when review.deep
	// did not specify its own; otherwise run the parallel exploration agents
	// with reasoning off while deepCritique keeps medium reasoning for precision.
	if !cfg.HasExplicit("review.deep.reasoning") {
		switch {
		case cfg.HasExplicit("models.review.reasoning") && cfg.Models.Review != nil && cfg.Models.Review.Reasoning != "":
			cfg.Review.Deep.Reasoning = cfg.Models.Review.Reasoning
		case cfg.HasExplicit("models.default.reasoning") && cfg.Models.Default.Reasoning != "":
			cfg.Review.Deep.Reasoning = cfg.Models.Default.Reasoning
		case cfg.Review.Deep.Reasoning == builtin.Reasoning:
			cfg.Review.Deep.Reasoning = config.ReasoningOff
		}
	}
	if !cfg.HasExplicit("review.deep.temperature") {
		if cfg.HasExplicit("models.review.temperature") && cfg.Models.Review != nil && cfg.Models.Review.Temperature != nil {
			cfg.Review.Deep.Temperature = *cfg.Models.Review.Temperature
		} else if cfg.HasExplicit("models.default.temperature") && cfg.Models.Default.Temperature != nil {
			cfg.Review.Deep.Temperature = *cfg.Models.Default.Temperature
		}
	}
}

// isExplicitEngineering reports whether the CLI -profile engineering flag
// activated the engineering profile, distinct from an untrusted checkout
// config setting practices.profile: engineering.
func isExplicitEngineering(p review.PolicyResolver) bool {
	ep, ok := p.(*engineeringReviewPolicy)
	return ok && ep.explicit
}

// configureReview enables the multi-agent engine (except under the engineering
// profile) and keeps both the scope and engine.Deep synchronized with the
// accepted policy after base-policy resolution.
func configureReview(engine *review.Engine) {
	explicitEngineering := isExplicitEngineering(engine.Policy)
	engineering := explicitEngineering || (engine.Config != nil && engine.Config.Practices.Profile == "engineering")
	engine.Deep = !engineering
	engine.CompactDeep = !engineering
	engine.Policy = reviewScoped{inner: engine.Policy, explicitEngineering: explicitEngineering}
	engine.OnPolicy = func(e *review.Engine, policy *config.Config) error {
		acceptedEngineering := explicitEngineering || (policy != nil && policy.Practices.Profile == "engineering")
		e.Deep = !acceptedEngineering
		e.CompactDeep = !acceptedEngineering
		return nil
	}
}

// profileForScope tells the scope that -profile engineering selected the
// engineering profile. The profile policy treats the flag and the
// practices.profile setting alike, but it runs after the scope, which would
// otherwise see neither.
func profileForScope(command, profile string, cfg *config.Config) {
	if command == "review" && profile == "engineering" {
		cfg.Practices.Profile = "engineering"
	}
}

// reviewScoped applies the review scope to a policy resolved for one pull
// request. The engine replaces its whole Config with the resolver's answer, so
// a scope applied only to the loaded one is lost on exactly the change that
// edits the configuration.
type reviewScoped struct {
	inner review.PolicyResolver
	// explicitEngineering is true only when the trusted CLI -profile flag
	// selected the engineering profile. An untrusted checkout's
	// practices.profile must never suppress scoping of a resolved base policy
	// that did not select the engineering profile.
	explicitEngineering bool
}

// ResolvePolicy applies the review scope to the resolved policy without
// changing the original.
func (r reviewScoped) ResolvePolicy(ctx context.Context, ref vcs.Ref, pr *vcs.PullRequest, changed []string) (*config.Config, bool, error) {
	if r.inner == nil {
		return nil, false, nil
	}
	cfg, modified, err := r.inner.ResolvePolicy(ctx, ref, pr, changed)
	if cfg == nil {
		return nil, modified, err
	}
	if r.explicitEngineering || cfg.Practices.Profile == "engineering" {
		return cfg, modified, err
	}
	scoped := *cfg
	applyReviewScope(&scoped)
	return &scoped, modified, err
}

// reviewWithScope loads operator settings and applies a command-specific scope.
func reviewWithScope(ctx context.Context, name string, args []string, scope func(*config.Config), configure func(*review.Engine)) error {
	var f reviewFlags
	var level string
	var slop bool

	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.StringVar(&f.profile, "profile", "", "opt-in engineering assessment profile")
	fs.StringVar(&f.repo, "repo", ".", "repository root")
	fs.StringVar(&f.configPath, "config", "", "path to .nitpick.yaml (default: <repo>/.nitpick.yaml)")
	fs.StringVar(&f.base, "base", "", "base revision (default: review uncommitted changes)")
	fs.StringVar(&f.head, "head", "", "head revision (default: the working tree)")
	fs.StringVar(&f.instruction, "instruction", "", "extra instruction for this run only")
	fs.StringVar(&f.failOn, "fail-on", "", "override review.fail_on (nit, info, warning, error, critical, none)")
	fs.IntVar(&f.maxRounds, "max-rounds", -1, "override review.max_rounds: stop calling a model once this many complete reviews are on the pull request (0 is no limit)")
	fs.StringVar(&f.stopAt, "stop-at", "", "override review.stop_at: report the series settled when nothing at or above this severity remains")
	fs.StringVar(&f.vcsProvider, "vcs", "auto", "forge provider: auto, github, gitlab, bitbucket, or azuredevops")
	fs.StringVar(&f.owner, "owner", "", "repository owner or namespace")
	fs.StringVar(&f.repoName, "repo-name", "", "repository name")
	fs.IntVar(&f.pr, "pr", 0, "pull/merge request number to review and comment on")
	fs.BoolVar(&f.dryRun, "dry-run", false, "print the review instead of publishing it")
	fs.BoolVar(&f.skipDraft, "skip-draft", false, "do nothing when the pull request is a draft")
	fs.BoolVar(&f.allowDegradedTriage, "allow-degraded-triage", false, "publish and gate on the findings when only triage or the critique failed, reporting result=degraded instead of exiting 2")
	fs.BoolVar(&f.mergeRisk, "merge-risk", false, "include merge risk score, visual graphic, and Risk Details section in the review summary")
	fs.BoolVar(&f.noLinters, "no-linters", false, "skip linters even when configured")
	fs.BoolVar(&f.full, "full", false, "review the whole change even if an earlier run reviewed part of it (no incremental narrowing)")
	fs.BoolVar(&f.verbose, "v", false, "verbose logging")
	fs.StringVar(&f.logFormat, "log-format", "text", "log format: text or json")
	// improve prints locally and never publishes, so there is no review for a
	// notary to certify and these flags would name something it cannot do.
	if name != "improve" {
		f.notary.register(fs)
		f.insights.register(fs)
	}
	f.gateway.register(fs)
	fs.StringVar(&f.format, "format", "text", "output: text prints the review, json prints the result and published findings as one JSON object")

	// improve only. review generates at config.GenerationLevel whatever the
	// configured level says, so a level flag there would name something the
	// command cannot honour.
	if name == "improve" {
		fs.StringVar(&level, "level", string(config.NitpickPedantic), "how wide to generate: minimal, normal, pedantic")
		fs.BoolVar(&slop, "slop", true, "include the slop class")
	}
	if name == "swarm-review" {
		fs.IntVar(&f.swarmPeers, "peers", defaultSwarmPeers, "number of peer reviewers sharing the async message board")
		fs.BoolVar(&f.dumpContract, "dump-contract", false, "print the swarm system prompt and tool schemas as JSON and exit")
	}

	fs.Usage = func() {
		switch name {
		case "improve":
			fmt.Fprintln(os.Stderr, "Usage: nitpick improve [flags]\n\nThe wider pass: the classes a normal review filters out. Reviews the working tree by default.\n\nFlags:")
		case "fast-review":
			fmt.Fprintln(os.Stderr, "Usage: nitpick fast-review [flags]\n\nReviews changed diffs concurrently and reports the ten highest-ranked findings.\n\nFlags:")
		case "deep-review":
			fmt.Fprintln(os.Stderr, "Usage: nitpick deep-review [flags]\n\nReviews each pull request whole with a general and a security agent over up to ten turns, then withholds findings below a confidence floor or that a critique finds unsupported. Configured under review.deep.\n\nFlags:")
		case "swarm-review":
			fmt.Fprintln(os.Stderr, "Usage: nitpick swarm-review [-peers N] [flags]\n\nReviews each pull request with N peer agents coordinating over a shared asynchronous message board (post_message, read_board, swarm_wait) before critique.\n\nFlags:")
		default:
			fmt.Fprintln(os.Stderr, "Usage: nitpick review [flags]\n\nReviews the working tree by default with parallel repository-reading agents (partitioned sweep + security, five turns, reasoning off) followed by a medium-reasoning critique. Configured under review.deep.\n\nFlags:")
		}
		fs.PrintDefaults()
	}

	if err := fs.Parse(args); err != nil {
		return err
	}
	if f.profile != "" && f.profile != "engineering" {
		return fmt.Errorf("unknown profile %q", f.profile)
	}
	if (name == "fast-review" || name == "deep-review" || name == "swarm-review") && f.profile != "" {
		return fmt.Errorf("%s does not support -profile engineering; run review -profile engineering for the full assessment", name)
	}

	// Go's flag package stops at the first non-flag argument and leaves the
	// rest unread. Silently ignoring them means a misplaced flag, or an
	// action.yml that builds its argv wrongly, changes nothing and says
	// nothing, which is how -fail-on went missing in CI.
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q (flags must precede positional arguments)", fs.Arg(0))
	}

	// -1 is the flag's way of saying "absent"; any other negative was typed,
	// and reading it as absent would quietly hand the decision to the config.
	maxRoundsSet := false
	fs.Visit(func(fl *flag.Flag) { maxRoundsSet = maxRoundsSet || fl.Name == "max-rounds" })
	if maxRoundsSet && f.maxRounds < 0 {
		return fmt.Errorf("invalid -max-rounds %d (0 lifts the limit)", f.maxRounds)
	}
	// "none" is accepted here, unlike in the configuration: it is how one run
	// turns off a configured stop_at, as -max-rounds 0 does for the limit.
	if f.format != "text" && f.format != "json" {
		return fmt.Errorf("invalid -format %q (text, json)", f.format)
	}
	if sev := config.Severity(f.stopAt); f.stopAt != "" && !sev.IsFinding() && sev.String() != string(config.SeverityNone) {
		return fmt.Errorf("invalid -stop-at %q (none, nit, info, warning, error, critical)", f.stopAt)
	}

	// Before the config is read, so a mistyped flag is answered as a mistyped
	// flag rather than as whatever the configuration happens to be missing.
	if name == "improve" {
		switch config.NitpickLevel(level) {
		case config.NitpickMinimal, config.NitpickNormal, config.NitpickPedantic:
		default:
			return fmt.Errorf("invalid -level %q (minimal, normal, pedantic)", level)
		}

		if err := refusePublishing(&f, vcs.Ref{}); err != nil {
			return err
		}
	}

	if name == "swarm-review" {
		if f.dumpContract {
			return dumpSwarmContract()
		}
		if f.swarmPeers <= 0 {
			return fmt.Errorf("invalid -peers %d (must be positive)", f.swarmPeers)
		}
	}

	repo, err := filepath.Abs(f.repo)
	if err != nil {
		return fmt.Errorf("resolve repo path: %w", err)
	}

	cfg, err := loadConfig(repo, f.configPath)
	if err != nil {
		var unresolved *config.UnresolvedModelError
		if name != "fast-review" || !errors.As(err, &unresolved) {
			return err
		}
		cfg = unresolved.Config
		newLogger(f.verbose, f.logFormat).Info("using fast-review fallback for missing model", "reason", err)
	}

	if f.failOn != "" {
		sev := config.Severity(f.failOn)
		if !sev.Valid() {
			return fmt.Errorf("invalid -fail-on %q", f.failOn)
		}
		cfg.Review.FailOn = sev
	}
	if f.full {
		cfg.Review.Incremental = false
	}
	profileForScope(name, f.profile, cfg)
	if scope != nil {
		scope(cfg)
	}
	if f.mergeRisk {
		cfg.Review.MergeRisk = true
	}
	if name == "improve" {
		cfg.Persona.Nitpick = config.NitpickLevel(level)
		cfg.Review.Slop = slop
	}
	if name == "fast-review" {
		// Fast review is a bounded diff pass. Linters may read packages beyond
		// the selected files and can delay feedback, so their
		// absence is recorded with the other intentionally omitted stages.
		f.noLinters = true
	}

	log := newLogger(f.verbose, f.logFormat)

	// Endpoint and credential keys are ignored when the config file is not
	// trusted to supply them. Saying so matters: an ignored base_url that
	// nobody mentions looks exactly like a bug.
	if len(cfg.Dropped) > 0 {
		log.Warn("ignored settings an untrusted config file may not supply",
			"keys", strings.Join(cfg.Dropped, ", "),
			"hint", "set "+config.EnvTrustConfigEndpoints+"=1 if you control this file")
	}

	// Keys this build does not have, ignored on the operator's word that their
	// binary is behind their config. Worth a line whether or not they were
	// right: if they were not, the key is a typo doing nothing.
	if len(cfg.Unknown) > 0 {
		log.Warn("ignored config keys this version does not know",
			"keys", strings.Join(cfg.Unknown, ", "),
			"version", version,
			"hint", "unset "+config.EnvIgnoreUnknownKeys+" to make these fail the run again")
	}

	// A config file that is not there is the one outcome this command used to
	// produce no output for at all: LoadFile treats a missing file as "use
	// defaults", so a mistyped -config path reviewed the repository under
	// settings its maintainers never chose and nothing on stderr said so.
	if cfg.Missing != "" {
		msg := "no configuration file; reviewing under built-in defaults and the environment"
		if f.configPath != "" {
			log.Warn(msg, "looked_for", cfg.Missing, "hint", "-config names a file that is not there")
		} else {
			log.Info(msg, "looked_for", cfg.Missing)
		}
	}

	f.insights.repoDir = repo
	f.insights.useServer(cfg, log)
	if err := f.insights.check(); err != nil {
		return err
	}
	if _, _, err := f.gateway.route(); err != nil {
		return err
	}
	provider, ref, err := selectProvider(&f, repo)
	if err != nil {
		return err
	}
	// Again, because the flags are not the only way a pull request arrives.
	// selectProvider falls back to vcs.RefFromEnv, so improve run with no
	// flags inside a pull-request Actions job would otherwise pass the check
	// above and publish through the GitHub provider.
	if name == "improve" {
		if err := refusePublishing(&f, ref); err != nil {
			return err
		}
	}
	log.Info("reviewing", "provider", provider.Name(), "ref", ref.String())

	actions := actionsFromEnv()

	// Operator configuration errors must surface even when accepted policy skips the PR.
	engine, err := newEngine(ctx, &f, repo, cfg, provider, ref, log)
	if err != nil {
		return err
	}
	if configure != nil {
		configure(engine)
	}
	if name == "swarm-review" {
		configureSwarmPeers(engine, f.swarmPeers)
	}
	if f.mergeRisk {
		prev := engine.OnPolicy
		engine.OnPolicy = func(e *review.Engine, policy *config.Config) error {
			if prev != nil {
				if err := prev(e, policy); err != nil {
					return err
				}
			}
			if policy != nil && !policy.HasExplicit("review.merge_risk") {
				policy.Review.MergeRisk = true
			}
			return nil
		}
	}

	startedAt := time.Now()
	report, err := engine.Review(ctx, ref)
	if engine.ModelCalls != nil {
		if report == nil {
			report = &review.Report{}
		}
		report.ModelCalls = engine.ModelCalls()
	}
	if err == nil && report.Skipped != "" {
		fmt.Fprintln(os.Stderr, report.Skipped)
		actions.setOutputs(resultSkipped, nil)
		actions.writeSummary(resultSkipped, nil, nil, ref, report.Skipped)
		if f.format == "json" {
			return writeJSONReport(os.Stdout, resultSkipped, report)
		}
		return nil
	}
	renderCfg := cfg
	if report != nil && report.Policy.Config != nil {
		renderCfg = report.Policy.Config
	}
	var note string
	switch {
	case err == nil && report.Unofficial:
		// Reviewed, not posted. The findings are the operator's to read, and the
		// gate below still applies: unofficial describes the record, not the
		// result.
		note = "UNOFFICIAL: no notary kept this review's record, so it was not posted; the review is below instead."
		fmt.Fprintln(os.Stderr, note)
		if actions.active() {
			fmt.Printf("::warning::nitpick: %s\n", note)
		}
		if perr := (&dryRunProvider{source: provider, out: textOut(&f)}).PublishReview(ctx, ref,
			review.Render(report, report.Files, renderCfg)); perr != nil {
			log.Warn("could not print the unofficial review", "error", perr)
		}
	case err == nil:
	case errors.Is(err, review.ErrPublish) && report != nil:
		// The review happened; only the delivery failed. Print it where the
		// log can show it and carry on to the gate, so a fork's pull request
		// is still reviewed and still gated, and the failure to post is a
		// warning rather than a broken run.
		reason := "the review could not be published"
		if errors.Is(err, vcs.ErrForbidden) {
			reason = "the token may not post reviews on this pull request (a pull request from a fork under the default GITHUB_TOKEN is read-only)"
		}
		note = reason + "; the review is below instead."
		log.Warn("could not publish the review; printing it instead", "error", err)
		if actions.active() {
			fmt.Printf("::warning::nitpick: %s\n", reason)
		}
		if perr := (&dryRunProvider{source: provider, out: textOut(&f)}).PublishReview(ctx, ref,
			review.Render(report, report.Files, renderCfg)); perr != nil {
			log.Warn("could not print the review either", "error", perr)
		}
	case errors.Is(err, review.ErrRoundLimit) && report != nil && report.Rounds != nil:
		// No model ran. What is left to say is what still stands, so the
		// caller can tell "stopped" from "clean" and see what was unresolved.
		printRoundLimit(report)
		actions.setOutputs(resultLimit, report)
		actions.writeSummary(resultLimit, report, nil, ref, roundLimitNote(report.Rounds))
		reportInsights(ctx, &f.insights, cfg, repo, log, resultLimit, report, ref, startedAt)
		if f.format == "json" {
			if werr := writeJSONReport(os.Stdout, resultLimit, report); werr != nil {
				return errors.Join(errRoundLimit, werr)
			}
		}
		return errRoundLimit
	default:
		actions.setOutputs(resultError, report)
		reportInsights(ctx, &f.insights, cfg, repo, log, resultError, report, ref, startedAt)
		if f.format == "json" {
			if werr := writeJSONReport(os.Stdout, resultError, report); werr != nil {
				return errors.Join(err, werr)
			}
		}
		return err
	}

	fmt.Fprintf(os.Stderr, "\nReviewed %d file(s): %s\n", report.Plan.Files(), report.Counts)
	if report.FastReview {
		fmt.Fprintf(os.Stderr, "Fast review finished in %s; showing up to %d findings.\n", report.Elapsed.Round(time.Millisecond), report.FastLimit)
	}
	printPolicy(report)
	printLinters(report)
	printOverruled(report)

	failGate := gate(report, f.failOn, cfg)
	result := classify(report, failGate, f.allowDegradedTriage)
	printIncomplete(os.Stderr, result, report)
	if report.Rounds != nil {
		fmt.Fprintln(os.Stderr, report.Rounds)
	}
	rendered := review.Render(report, report.Files, renderCfg)
	actions.setOutputs(result, report)
	actions.writeSummary(result, report, &rendered, ref, note)
	reportInsights(ctx, &f.insights, cfg, repo, log, result, report, ref, startedAt)
	if f.format == "json" {
		if err := writeJSONReport(os.Stdout, result, report); err != nil {
			return err
		}
	}

	return exitFor(result)
}

// reportInsights sends a finished review to the insights server, when one was
// named. The review has been published and printed by now, so a failure here is a
// warning: a data point that did not arrive must not fail a build that passed.
// A review with no report, which is one that failed before it began, has nothing
// to send.
func reportInsights(ctx context.Context, f *insightsFlags, cfg *config.Config, repoDir string, log *slog.Logger, result actionResult, report *review.Report, ref vcs.Ref, at time.Time) {
	if f.url == "" || report == nil {
		return
	}
	out := buildJSONReport(result, report)
	enrichInsightsReport(&out, cfg, repoDir, report, log)
	encoded, err := json.Marshal(out)
	if err != nil {
		log.Warn("could not encode the report for the insights server", "error", err)
		return
	}
	if err := f.post(ctx, encoded, ref, at); err != nil {
		log.Warn("could not report to the insights server", "error", err)
		return
	}
	log.Info("reported to the insights server", "url", f.url, "repo", f.repoName(ref))
}

// exitFor turns a classification into the error the process exits on.
//
// A function rather than a switch inline, because the mapping is the contract
// every command shares and the only part of it a test can reach without a
// forge, a model and a diff. Called after the outputs are written, never
// instead: the findings a degraded run did produce are worth reading, and what
// must not happen is the run reporting itself finished.
func exitFor(result actionResult) error {
	switch result {
	case resultFindings:
		return errFindings
	case resultError:
		return errIncomplete
	case resultLimit:
		return review.ErrRoundLimit
	default:
		return nil
	}
}

// skipReason says why a pull request is not reviewed, or "" when it is:
// a draft under -skip-draft, or a skip marker in its title, body or head
// commit message. The reason is what the job summary shows.
func skipReason(pr *vcs.PullRequest, skipDraft bool, markers []string) string {
	if skipDraft && pr.Draft {
		return "Draft pull request; not reviewed. Mark it ready for review to have it reviewed."
	}
	if m, ok := vcs.SkipRequested(pr, markers); ok {
		return fmt.Sprintf("Pull request carries %s; not reviewed. Remove the marker from the title, body or head commit and push to have it reviewed.", m)
	}
	return ""
}

// newEngine wires the review engine this command drives.
//
// It is a function rather than a literal inside runReview because the wiring IS
// the defense: an engine without Policy reviews a config-editing change under
// the configuration that change wrote, and one without Models lets that change
// pick the model that reviews it. Both are optional on the engine (an offline
// driver has no base revision to resolve against), so neither omission is a
// build error, and a test can only pin them by constructing what the command
// constructs.
// newEngine builds the engine every command reviews through, retrieval
// included.
//
// The retriever is built HERE rather than by each caller, and that is the
// point of the signature carrying a context and an error. Wired per command it
// reached one of them: `nitpick review` had it and full-review, slop, the MCP
// tools and improve did not, so `review.knowledge: true` meant four different
// things depending on which command read it. A new entry point now gets
// retrieval by construction instead of by remembering.
func newEngine(ctx context.Context, f *reviewFlags, repo string, cfg *config.Config, provider vcs.Provider, ref vcs.Ref, log *slog.Logger) (*review.Engine, error) {
	// A change may not supply the policy it is reviewed under, and the models
	// are built from the policy the engine resolved rather than the file on
	// disk: models.* names the model, its temperature and its token ceiling, so
	// clients built here from cfg would let a change that edits .nitpick.yaml
	// still choose what reviews it. Both are arguments rather than fields
	// because a review without them means something other than a review.
	//
	// The gateway comes from cfg or explicit CLI flags for the same reason: whether requests go
	// through the server is the operator's setting, and a change's policy never carries it.
	ctx, err := gatewayContextWithFlags(ctx, cfg, f.gateway, log, openStore(), time.Now())
	if err != nil {
		return nil, err
	}
	engine := review.NewEngine(cfg, provider,
		&config.BasePolicy{RepoRoot: repo, Loaded: cfg, Provider: provider},
		func(policy *config.Config) (*llm.Roles, error) { return llm.BuildRolesContext(ctx, policy) },
		log)
	// From the file the operator loaded, not the policy a change resolved: where
	// traces go is not something a pull request gets to choose.
	tracer, err := tracerFor(cfg.Observability, log)
	if err != nil {
		return nil, err
	}
	engine.Tracer = tracer
	if f.insights.url != "" {
		engine.AutoLearnings = f.insights.fetchAutoLearnings
	}
	var usage engineeringUsage
	buildModels := engine.Models
	engine.Models = func(policy *config.Config) (*llm.Roles, error) {
		usage.reset()
		roles, err := buildModels(config.WithReviewModelOverrides(policy, nil))
		if err == nil {
			usage.attach(roles)
			if tracer != nil {
				roles.UseTracer(tracer)
			}
		}
		return roles, err
	}
	engine.ModelUsage = usage.snapshot
	engine.ModelCalls = usage.calls
	engine.ObserveCall = usage.observe
	engine.Instruction = f.instruction
	engine.Policy = &engineeringReviewPolicy{source: engine.Policy, loaded: cfg, explicit: f.profile == "engineering", selected: func() {
		engine.Instruction = engineeringPrompt + "\n" + f.instruction
	}}
	engine.AssessPractices = func(ctx context.Context, ref vcs.Ref, pr *vcs.PullRequest, report *review.Report) *practices.Report {
		accepted := report.Policy.Config
		if accepted == nil {
			return &practices.Report{SchemaVersion: practices.SchemaVersion, Profile: "engineering"}
		}
		if f.profile != "engineering" && accepted.Practices.Profile != "engineering" {
			return nil
		}
		return assessReviewPractices(ctx, repo, accepted, ref, pr, report, engine.Provider)
	}
	engine.SkipDraft = f.skipDraft
	engine.Full = f.full
	engine.Rounds = roundsOverride(f)
	engine.Resume = true
	engine.RepoRoot = repo
	f.notary.useServer(cfg, log)
	if err := f.notary.apply(engine); err != nil {
		return nil, err
	}

	// Built per review from the resolved policy for the same reason. The
	// analyzers read review.ignore themselves, so a change that edits.
	// nitpick.yaml would otherwise silence them on exactly the paths it named
	// even though the model no longer honors that file.
	if !f.noLinters {
		engine.Linters = func(policy *config.Config) review.LinterRunner {
			if policy.Linters.Mode == config.LinterOff {
				return nil
			}
			return linters.New(repo, policy, log)
		}
	}

	// Retrieval is built from the file on disk rather than the resolved
	// policy, and deliberately: it reads models.embed, which the trust prune
	// strips from a repository's own file, so a change cannot point the
	// embedder at an endpoint of its own. A misconfiguration is fatal here
	// because the operator asked for retrieval; a failure to retrieve during a
	// review is not, and lands on the report instead.
	k, status, err := review.BuildKnowledge(ctx, cfg, repo, log)
	if err != nil {
		return nil, fmt.Errorf("knowledge retrieval (%s): %w", status.Reason, err)
	}
	engine.Knowledge = k

	// The conventions this repository was measured to follow, counted at the
	// base revision so the change cannot supply the standard it is reviewed
	// against. Resolved here rather than inside the engine because this layer
	// knows the checkout git can be run in; without one the run says so.
	engine.Standards, engine.StandardsStatus = review.BuildStandards(ctx, cfg, repo,
		baseRevisionFor(ctx, provider, ref, log), log)

	return engine, nil
}

// baseRevisionFor resolves the revision a measurement should read, empty when
// the provider cannot name one.
//
// Empty rather than an error: BuildStandards turns it into a skip with a
// reason on the report, and a review that worked without a convention
// measurement should not fail for want of one.
func baseRevisionFor(ctx context.Context, provider vcs.Provider, ref vcs.Ref, log *slog.Logger) string {
	rev, err := vcs.BaseRevision(ctx, provider, ref)
	if err != nil {
		log.Debug("no base revision for the convention measurement", "error", err)
		return ""
	}
	return rev
}

// gate returns the severity that decides this run's exit status: the
// -fail-on flag, else the resolved policy's fail_on, else the loaded file's.
// The policy comes first because a change that edits .nitpick.yaml must not
// choose the knob that decides whether CI goes red.
func gate(report *review.Report, flag string, cfg *config.Config) config.Severity {
	if flag != "" {
		return config.Severity(flag)
	}
	if policy := report.Policy.Config; policy != nil {
		return policy.Review.FailOn
	}
	return cfg.Review.FailOn
}

// printPolicy reports that the change's own configuration was set aside.
//
// It is on stderr as well as in the published summary because the local and
// dry-run paths are where a contributor checks what their config change does,
// and a run that silently reviewed under something else looks like the config
// had no effect.
func printPolicy(report *review.Report) {
	if !report.Policy.Replaced {
		return
	}

	fmt.Fprintf(os.Stderr,
		"This change edits %s, so the configuration in it was not applied; reviewed under %s.\n",
		report.Policy.Modified, report.Policy.Source())

	// The Dropped reported above resolution belongs to the file that was set
	// aside. These are the keys scrubbed from the policy that ran, and
	// they were being discarded unread, so an operator whose base_url stopped
	// applying was told about the wrong file's keys, or about none at all.
	if policy := report.Policy.Config; policy != nil && len(policy.Dropped) > 0 {
		fmt.Fprintf(os.Stderr,
			"Ignored endpoint settings from that policy: %s (set %s=1 where you control the file).\n",
			strings.Join(policy.Dropped, ", "), config.EnvTrustConfigEndpoints)
	}
}

// printLinters reports how each deterministic analyzer was configured and
// which did not run, every one and not only the degradations, so a shorter
// list next run is visible. This is the local echo; review.linterNotice is
// the disclosure that reaches the pull request.
func printLinters(report *review.Report) {
	if len(report.Linters) == 0 {
		return
	}

	for _, s := range report.Linters {
		fmt.Fprintf(os.Stderr, "Analyzer %s %s: %s.\n", s.Linter, s.Outcome, s.State)
	}
}

// printIncomplete names what made a review incomplete, so the error that ends the run has its
// cause in the same log. exitFor says only that the review did not complete, and the stage list
// otherwise reaches the pull request comment and the job summary but not the output a failed run
// is read from. The causes are the ones incompleteCauses lists, the same list the JSON report and
// the hub carry, so a run that failed with no stage or file to blame still says why.
func printIncomplete(w io.Writer, result actionResult, report *review.Report) {
	causes := incompleteCauses(result, report)
	var unread []string
	for _, c := range causes {
		if c.Kind == "unread" {
			unread = append(unread, c.Name)
		}
	}
	if len(unread) > 0 {
		_, _ = fmt.Fprintf(w, "Not reviewed (a batch failed): %s.\n", strings.Join(unread, ", "))
	}
	for _, c := range causes {
		switch c.Kind {
		case "stage":
			_, _ = fmt.Fprintf(w, "Stage did not complete: %s (%s).\n", c.Name, c.Detail)
		case "practices":
			_, _ = fmt.Fprintf(w, "Practices evidence incomplete: %s.\n", c.Detail)
		case "skipped":
			_, _ = fmt.Fprintf(w, "Not reviewed (%s): %s.\n", c.Detail, c.Name)
		case "result":
			_, _ = fmt.Fprintf(w, "Review did not complete: %s.\n", c.Detail)
		}
	}
}

// printOverruled reports the findings a domain expert kept off the pull
// request.
//
// The counts line above cannot show them: they were removed before it was
// taken. Without this, a run whose only real finding an expert overruled prints
// exactly what a clean run prints, and the operator deciding whether validation
// is worth its recall cost has no way to see what it cost.
func printOverruled(report *review.Report) {
	if len(report.Overruled) == 0 {
		return
	}

	fmt.Fprintf(os.Stderr, "%d finding(s) withheld %s:\n", len(report.Overruled), report.WithheldCause())
	for _, r := range report.Overruled {
		cited := ""
		if r.Cited != "" {
			cited = fmt.Sprintf(" (citing %s)", r.Cited)
		}
		if r.Revised != "" {
			// A re-rating carries a citation like a refutation does, and both
			// remove a finding from the pull request.
			fmt.Fprintf(os.Stderr, "  %s:%d %s — %s re-rated %s → %s: %s%s\n",
				r.Finding.Path, r.Finding.Line, r.Finding.Title, r.Expert,
				r.Finding.Sev(), r.Revised, r.Reason, cited)
			continue
		}
		fmt.Fprintf(os.Stderr, "  %s:%d %s — %s: %s%s\n",
			r.Finding.Path, r.Finding.Line, r.Finding.Title, r.Expert, r.Reason, cited)
	}
}

// selectProvider chooses where the review comes from and goes to.
//
// GitHub is used when a pull request is identified explicitly or by the Actions
// environment; otherwise the review runs locally and prints to stdout. Dry-run
// changes where the review goes, not where it comes from: a named pull
// request is still read from GitHub, and the review is printed instead of
// posted, so a misconfigured CI job cannot post while someone is testing.
func selectProvider(f *reviewFlags, repo string) (vcs.Provider, vcs.Ref, error) {
	local := vcs.NewLocal(repo, textOut(f))
	localRef := vcs.Ref{Base: f.base, Head: f.head}

	ref, detectedForge, wantsPR, err := resolvePullRequest(f)
	if err != nil {
		return nil, vcs.Ref{}, err
	}

	// Dry-run suppresses publishing, not the source. Reviewing the working
	// tree when the user named a pull request would produce a real-looking
	// review of the wrong code.
	if f.dryRun {
		if wantsPR {
			p, err := remoteProvider(repo, f.vcsProvider, detectedForge)
			if err != nil {
				return nil, vcs.Ref{}, err
			}
			return &dryRunProvider{source: p, out: textOut(f)}, ref, nil
		}
		return local, localRef, nil
	}

	if !wantsPR {
		return local, localRef, nil
	}

	p, err := remoteProvider(repo, f.vcsProvider, detectedForge)
	if err != nil {
		return nil, vcs.Ref{}, err
	}
	return p, ref, nil
}

func remoteProvider(repo, kind, detectedForge string) (vcs.Provider, error) {
	selected := strings.ToLower(strings.TrimSpace(kind))
	if selected == "" || selected == "auto" {
		switch {
		case detectedForge != "":
			selected = detectedForge
		case os.Getenv("GITLAB_CI") == "true" && os.Getenv("GITHUB_ACTIONS") != "true":
			selected = "gitlab"
		case os.Getenv("BITBUCKET_BUILD_NUMBER") != "" && os.Getenv("GITHUB_ACTIONS") != "true":
			selected = "bitbucket"
		case os.Getenv("TF_BUILD") == "True" && os.Getenv("GITHUB_ACTIONS") != "true":
			selected = "azuredevops"
		default:
			selected = "github"
		}
	}
	switch selected {
	case "github":
		return githubProvider(repo)
	case "gitlab":
		return gitlabProvider()
	case "bitbucket":
		return bitbucketProvider()
	case "azuredevops":
		return azureDevOpsProvider()
	default:
		return nil, fmt.Errorf("unknown -vcs provider %q (want auto, github, gitlab, bitbucket, or azuredevops)", kind)
	}
}

func gitlabProvider() (*vcs.GitLab, error) {
	return vcs.NewGitLab(vcs.GitLabOptions{
		Token:    firstNonEmpty(os.Getenv("NITPICK_GITLAB_TOKEN"), os.Getenv("GITLAB_TOKEN")),
		BaseURL:  firstNonEmpty(os.Getenv("GITLAB_API_URL"), os.Getenv("CI_API_V4_URL")),
		BotLogin: os.Getenv("NITPICK_BOT_LOGIN"),
	})
}

func bitbucketProvider() (*vcs.Bitbucket, error) {
	return vcs.NewBitbucket(vcs.BitbucketOptions{
		Token:       os.Getenv("NITPICK_BITBUCKET_TOKEN"),
		Username:    os.Getenv("NITPICK_BITBUCKET_USERNAME"),
		AppPassword: os.Getenv("NITPICK_BITBUCKET_APP_PASSWORD"),
		BaseURL:     os.Getenv("NITPICK_BITBUCKET_API_URL"),
	})
}

func azureDevOpsProvider() (*vcs.AzureDevOps, error) {
	pat := os.Getenv("NITPICK_AZURE_DEVOPS_TOKEN")
	oauth := os.Getenv("SYSTEM_ACCESSTOKEN")
	tok := pat
	bearer := false
	if strings.TrimSpace(tok) == "" && strings.TrimSpace(oauth) != "" {
		tok = oauth
		bearer = true
	}
	return vcs.NewAzureDevOps(vcs.AzureDevOpsOptions{
		Token:      tok,
		Bearer:     bearer,
		BaseURL:    firstNonEmpty(os.Getenv("NITPICK_AZURE_DEVOPS_URL"), os.Getenv("SYSTEM_TEAMFOUNDATIONCOLLECTIONURI")),
		Project:    firstNonEmpty(os.Getenv("NITPICK_AZURE_DEVOPS_PROJECT"), os.Getenv("SYSTEM_TEAMPROJECT")),
		ReviewerID: os.Getenv("NITPICK_AZURE_DEVOPS_REVIEWER_ID"),
	})
}

// githubProvider builds the GitHub provider from the environment. App
// credentials win when configured: their tokens refresh themselves, where a
// minted GITHUB_TOKEN dies about an hour into a long review.
func githubProvider(repo string) (*vcs.GitHub, error) {
	app, err := appCredentialsFromEnv()
	if err != nil {
		return nil, err
	}
	opts, _, err := app.providerOptions(
		os.Getenv("GITHUB_API_URL"),
		firstNonEmpty(os.Getenv("NITPICK_GITHUB_TOKEN"), os.Getenv("GITHUB_TOKEN")),
		os.Getenv("NITPICK_BOT_LOGIN"),
	)
	if err != nil {
		return nil, err
	}
	gh, err := vcs.NewGitHub(opts)
	if err != nil {
		return nil, err
	}
	// The checkout the command runs in, for a diff the API refuses as too
	// large; a directory that is not a clone of the pull request's repository
	// fails that fallback loudly rather than silently.
	if _, err := os.Stat(filepath.Join(repo, ".git")); err == nil {
		gh.Checkout = repo
	}
	return gh, nil
}

// dryRunProvider reads from a real forge but prints the review instead of
// publishing it, so --dry-run reviews the code the user named.
type dryRunProvider struct {
	source vcs.Provider
	out    io.Writer
}

func (d *dryRunProvider) Name() string { return d.source.Name() + " (dry run)" }

func (d *dryRunProvider) PullRequest(ctx context.Context, ref vcs.Ref) (*vcs.PullRequest, error) {
	return d.source.PullRequest(ctx, ref)
}

func (d *dryRunProvider) Diff(ctx context.Context, ref vcs.Ref) ([]byte, error) {
	return d.source.Diff(ctx, ref)
}

func (d *dryRunProvider) FileContent(ctx context.Context, ref vcs.Ref, path string) ([]byte, error) {
	return d.source.FileContent(ctx, ref, path)
}

// BaseRevision forwards to the wrapped forge so a dry run resolves policy the
// way the real run will; a wrapper that stayed silent would push every
// config-editing change onto the defaults fallback under -dry-run alone.
func (d *dryRunProvider) BaseRevision(ctx context.Context, ref vcs.Ref) (string, error) {
	resolver, ok := d.source.(vcs.BaseResolver)
	if !ok {
		return "", fmt.Errorf("%s: %w", d.Name(), vcs.ErrNoBaseRevision)
	}
	return resolver.BaseRevision(ctx, ref)
}

// PriorReview and ChangedSince forward for BaseRevision's reason: a dry run
// has to preview the incremental review the real run would make, not a full
// one that will never be published.
func (d *dryRunProvider) PriorReview(ctx context.Context, ref vcs.Ref) (*vcs.PriorReview, error) {
	reader, ok := d.source.(vcs.PriorReviewer)
	if !ok {
		return nil, fmt.Errorf("%s: cannot read earlier reviews", d.Name())
	}
	return reader.PriorReview(ctx, ref)
}

func (d *dryRunProvider) ChangedSince(ctx context.Context, ref vcs.Ref, since string) ([]string, bool, error) {
	differ, ok := d.source.(vcs.IncrementalDiffer)
	if !ok {
		return nil, false, nil
	}
	return differ.ChangedSince(ctx, ref, since)
}

func (d *dryRunProvider) PublishReview(_ context.Context, ref vcs.Ref, review vcs.Review) error {
	var b strings.Builder

	fmt.Fprintf(&b, "--- dry run: would publish to %s ---\n\n", ref)

	if review.Summary != "" {
		fmt.Fprintf(&b, "%s\n\n", review.Summary)
	}
	for _, c := range review.Comments {
		fmt.Fprintf(&b, "%s:%d\n", c.Path, c.Line)
		for line := range strings.SplitSeq(strings.TrimRight(c.Body, "\n"), "\n") {
			fmt.Fprintf(&b, "  %s\n", line)
		}
		b.WriteByte('\n')
	}

	_, err := io.WriteString(d.out, b.String())
	return err
}

// resolvePullRequest determines which pull request to review, from flags first
// and the Actions environment second.
//
// Partially-specified intent is an error rather than a silent fall-through to
// a local review: `-pr 42` that quietly reviews the working tree instead is
// worse than a failure, because the output looks like a real review of the
// wrong thing.
func resolvePullRequest(f *reviewFlags) (vcs.Ref, string, bool, error) {
	explicit := strings.ToLower(strings.TrimSpace(f.vcsProvider))
	if f.pr > 0 && f.owner != "" && f.repoName != "" {
		forge := ""
		if explicit != "" && explicit != "auto" {
			forge = explicit
		}
		return vcs.Ref{Owner: f.owner, Repo: f.repoName, Number: f.pr}, forge, true, nil
	}

	switch explicit {
	case "gitlab":
		if env, ok := vcs.GitLabRefFromEnv(nil); ok {
			if f.pr > 0 {
				env.Number = f.pr
			}
			return env, "gitlab", true, nil
		}
	case "bitbucket":
		if env, ok := vcs.BitbucketRefFromEnv(nil); ok {
			if f.pr > 0 {
				env.Number = f.pr
			}
			return env, "bitbucket", true, nil
		}
	case "azuredevops":
		if env, ok := vcs.AzureDevOpsRefFromEnv(nil); ok {
			if f.pr > 0 {
				env.Number = f.pr
			}
			return env, "azuredevops", true, nil
		}
	case "github":
		if env, ok := vcs.RefFromEnv(nil); ok {
			if f.pr > 0 {
				env.Number = f.pr
			}
			return env, "github", true, nil
		}
	default:
		if env, ok := vcs.RefFromEnv(nil); ok {
			if f.pr > 0 {
				env.Number = f.pr
			}
			return env, "github", true, nil
		}
		if env, ok := vcs.GitLabRefFromEnv(nil); ok {
			if f.pr > 0 {
				env.Number = f.pr
			}
			return env, "gitlab", true, nil
		}
		if env, ok := vcs.BitbucketRefFromEnv(nil); ok {
			if f.pr > 0 {
				env.Number = f.pr
			}
			return env, "bitbucket", true, nil
		}
		if env, ok := vcs.AzureDevOpsRefFromEnv(nil); ok {
			if f.pr > 0 {
				env.Number = f.pr
			}
			return env, "azuredevops", true, nil
		}
	}

	// Nothing in the environment; decide whether the user asked for a pull
	// request review at all.
	if f.pr > 0 || f.owner != "" || f.repoName != "" {
		var missing []string
		if f.owner == "" {
			missing = append(missing, "-owner")
		}
		if f.repoName == "" {
			missing = append(missing, "-repo-name")
		}
		if f.pr <= 0 {
			missing = append(missing, "-pr")
		}
		return vcs.Ref{}, "", false, fmt.Errorf(
			"reviewing a pull request needs %s (or run inside a supported CI pipeline)", strings.Join(missing, ", "))
	}

	return vcs.Ref{}, "", false, nil
}

// firstNonEmpty returns the first non-empty string.
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// loadConfig loads configuration from an explicit path or the repository root.
func loadConfig(repo, explicit string) (*config.Config, error) {
	if explicit != "" {
		return config.LoadFile(explicit)
	}
	return config.Load(repo)
}

func runExplainConfig(args []string) error {
	var (
		repo       string
		configPath string
		forPath    string
	)

	fs := flag.NewFlagSet("explain-config", flag.ContinueOnError)
	fs.StringVar(&repo, "repo", ".", "repository root")
	fs.StringVar(&configPath, "config", "", "path to .nitpick.yaml")
	fs.StringVar(&forPath, "path", "", "show the instructions that apply to this file path")

	// Every other flagged subcommand writes its own header, and this one is the
	// command the documentation points at hardest: the landing page, the quick
	// start and docs/usage.md all send a first-time operator here to see what a
	// review would send before paying for one. Left to Go's default it was the
	// one command in the set that printed no sentence about itself.
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "Usage: nitpick explain-config [flags]\n\n"+
			"Prints the resolved configuration, the model each role will use, and the review prompt\n"+
			"exactly as it will be sent. -path adds the instructions that apply to one file.\n"+
			"No model is called, so this costs nothing.\n\nFlags:")
		fs.PrintDefaults()
	}

	if err := fs.Parse(args); err != nil {
		return err
	}

	return explainConfig(os.Stdout, repo, configPath, forPath)
}

// explainConfig writes the resolved configuration to w. Shared by the
// command and the MCP server.
func explainConfig(w io.Writer, repo, configPath, forPath string) error {
	var b strings.Builder
	pf := func(format string, a ...any) { _, _ = fmt.Fprintf(&b, format, a...) }
	pl := func(a ...any) { _, _ = fmt.Fprintln(&b, a...) }
	root, err := filepath.Abs(repo)
	if err != nil {
		return err
	}

	cfg, err := loadConfig(root, configPath)
	if err != nil {
		return err
	}

	source := cfg.Source
	if source == "" {
		source = fmt.Sprintf("(defaults and environment; no config file at %s)", cfg.Missing)
	}

	pl("Config source:", source)

	// A value that arrived from outside the checkout is the hardest one to
	// account for when a review does something unexpected, so the file is named
	// along with what it supplied and what this repository overruled. Printing
	// nothing when no user-level file applied is what makes these lines
	// evidence rather than boilerplate.
	if cfg.User != "" {
		pf("User config:    %s\n", cfg.User)
		if len(cfg.UserKeys) > 0 {
			pf("                supplied: %s\n", strings.Join(cfg.UserKeys, ", "))
		}
		if len(cfg.UserOverridden) > 0 {
			pf("                overruled by this repository: %s\n", strings.Join(cfg.UserOverridden, ", "))
		}
	}

	// Where the file is and which policy applies are different questions, and
	// they have different answers for exactly one change: the one that edits
	// this file. An operator asking this command what their configuration
	// resolves to gets a misleading answer without this line: they read the
	// resolved ignore list here and then watch a review not honor it.
	//
	// Which answer is right turns on whether the change under review can reach
	// the file at all, so the resolver's own containment rule decides it rather
	// than a paragraph printed unconditionally. Stating the substitution for a
	// -config outside the repository was exactly backwards, and that file is the
	// one the defaults-fallback failure recommends.
	switch rel, inRepo := cfg.RepoRelative(root); {
	case inRepo:
		pf("Policy source:  this file, unless the change under review edits it.\n"+
			"                A change may not supply the policy it is reviewed under, so a change\n"+
			"                that edits %s is reviewed under the version of it at the base\n"+
			"                revision, or under built-in defaults when none can be read. Defaults\n"+
			"                name no model, so that last fallback needs %s and %s set.\n",
			rel, config.EnvProvider, config.EnvModel)
	case cfg.Source != "":
		pf("Policy source:  this file, always. It is outside %s, so no change under\n"+
			"                review can edit it and nothing substitutes it away.\n", root)
	}
	b.WriteString("\n")

	// The keys sanitize discarded, named here as well as in the review log.
	// This command exists to answer "what does my config resolve to",
	// and a key that was silently thrown away is the single most surprising
	// answer it can give; an operator debugging "why is it talking to the
	// wrong endpoint" reads this, not a CI log. Printing nothing when nothing
	// was dropped is also what makes the empty case evidence rather than the
	// same output any config would produce.
	if len(cfg.Dropped) > 0 {
		pl("Ignored (an untrusted config file may not supply these; set NITPICK_TRUST_CONFIG_ENDPOINTS=1 where you control it):")
		for _, key := range cfg.Dropped {
			pf("  %s\n", key)
		}
		b.WriteString("\n")
	}

	// The same answer for the other reason a key is not in force: this build
	// does not have it. An operator reading "why is my setting not doing
	// anything" gets the key, its line and the version that did not know it.
	if len(cfg.Unknown) > 0 {
		pf("Ignored (keys nitpick %s does not know; unset %s to make these fail the run):\n",
			version, config.EnvIgnoreUnknownKeys)
		for _, key := range cfg.Unknown {
			pf("  %s\n", key)
		}
		b.WriteString("\n")
	}

	printModel := func(role config.Role) {
		spec := cfg.Models.ResolveModel(role)
		pf("  %-8s %s/%s", role, spec.Provider, spec.Model)
		if spec.BaseURL != "" {
			pf(" @ %s", spec.BaseURL)
		}
		pf("  [structured output: %s]\n", cmp(spec.StructuredOutput, config.StructuredAuto))

		// The fallback is part of what this role resolves to, and an operator
		// reading "which model reviews my code" is owed the second answer as
		// well as the first.
		if fb, ok := spec.ResolveFallback(); ok {
			pf("           fallback %s/%s\n", fb.Provider, fb.Model)
		}
	}

	pl("Models:")
	printModel(config.RoleReview)
	printModel(config.RoleTriage)
	printModel(config.RoleValidate)

	// The editing model, when one is configured. It is not a role, so it has
	// no printModel arm; an operator asking what this file resolves to is owed
	// it either way, and its absence is the answer to "why did fix refuse".
	if spec, ok := cfg.Models.ResolveFix(); ok {
		pf("  %-8s %s/%s\n", "fix", spec.Provider, spec.Model)
	} else {
		pl("  fix      (none; \"@nitpick-review fix\" refuses without models.fix)")
	}

	// Printed whether or not validation is on, because "which model would
	// check my findings" and "is checking switched on" are separate questions
	// and an operator turning it on wants the answer to the first beforehand.
	pf("\nValidation (a domain expert re-checks each finding before it is published):\n  enabled %t\n  classes %s\n",
		cfg.Validation.Enabled, describeClasses(cfg.Validation.Classes))

	effective := *cfg
	applyReviewScope(&effective)

	pf("\nGating:\n  fail_on      %s\n  min_severity %s\n", effective.Review.FailOn, effective.Review.MinSeverity)
	if effective.Practices.Profile != "engineering" {
		d := effective.Review.Deep
		pf("\nReview agent loop (nitpick review; deep-review uses [general, security] and 10 turns unless configured):\n"+
			"  agents           %s\n  max_turns        %d\n  reasoning        %s\n  temperature      %.2g\n  confidence_floor %.2g\n  critique         %t\n  prompts          %s\n",
			strings.Join(d.Agents, ", "), d.MaxTurns, d.Reasoning, d.Temperature, d.ConfidenceFloor, d.Critique, d.Prompts)
	}
	pf("\nBudget:\n  max_files              %d\n  max_files_per_request  %d\n  token_budget_per_req   %d\n  concurrency            %d\n",
		effective.Review.MaxFiles, effective.Review.MaxFilesPerRequest, effective.Review.TokenBudgetPerRequest, effective.Review.Concurrency)

	pf("\nLinters (%s): %s\n", cfg.Linters.Mode, strings.Join(cfg.Linters.Enabled, ", "))
	pf("\nPersona: %s\n", prompt.Describe(cfg.Persona))

	if forPath != "" {
		pf("\nFor %s:\n", forPath)
		if cfg.Ignored(forPath) {
			pl("  ignored by review.ignore")
		}
		instructions := cfg.InstructionsFor(forPath)
		if len(instructions) == 0 {
			pl("  no path-scoped instructions match")
		}
		for _, ins := range instructions {
			pf("  - %s\n", ins)
		}
	}

	// Printing the exact prompt is what makes prompt tuning possible without
	// spending tokens to discover what was sent.
	opts := prompt.Options{
		PersonaText: prompt.Persona(effective.Persona),
		Repository:  "(pull request title and body are inserted here at review time, fenced as untrusted)",
	}
	heading := "review prompt"
	if effective.Practices.Profile != "engineering" && effective.Review.Deep.Prompts == config.DeepPromptsMira {
		agent := config.DeepAgentGeneral
		if len(effective.Review.Deep.Agents) == 1 {
			agent = effective.Review.Deep.Agents[0]
		}
		var base string
		if agent == config.DeepAgentSecurity {
			base, err = prompt.DeepMiraSecurity()
			opts.PersonaText = prompt.VoiceOnly(effective.Persona)
		} else {
			base, err = prompt.DeepMiraGeneral()
		}
		if err != nil {
			return err
		}
		opts.Override = base
		heading = fmt.Sprintf("review prompt (%s agent, up to %d turns)", agent, effective.Review.Deep.MaxTurns)
	}
	p, err := prompt.Build(prompt.NameReview, opts)
	if err != nil {
		return err
	}
	pf("\n===== %s =====\n\n%s", heading, p.Explain())

	_, err = io.WriteString(w, b.String())
	return err
}

func runProviders() error {
	fmt.Println("Providers available for models.*.provider:")
	for _, name := range llms.RegisteredProviders() {
		fmt.Println("  " + name)
	}
	fmt.Println("\nSet base_url to point any OpenAI-compatible endpoint at a provider,")
	fmt.Println("or use ollama / llamacpp for local models.")
	return nil
}

// runLinters prints the analyzer catalog: what each tool reads, whether it
// is on by default, and where its configuration comes from.
func runLinters() error {
	fmt.Println("Deterministic analyzers. Each runs only when its binary is on PATH and the change contains")
	fmt.Println("files it reads; configuration never comes from the tree under review.")
	fmt.Println("  enabled  in linters.enabled out of the box; strict mode fails when it is missing")
	fmt.Println("  auto     runs when installed (linters.auto_detect); name it in linters.enabled to make it a promise")
	fmt.Println("  opt-in   runs only when named, and configured or trusted as the last column says")
	fmt.Println()
	fmt.Printf("  %-18s %-8s %-52s %s\n", "name", "runs", "covers", "configuration")
	for _, e := range append(linters.Builtins(), linters.Catalog()...) {
		def := "opt-in"
		switch {
		case e.Default:
			def = "enabled"
		case e.Auto:
			def = "auto"
		}
		conf := e.Configuration
		if e.Trusted {
			conf += "; executes tree code: needs linters.trusted"
		}
		fmt.Printf("  %-18s %-8s %-52s %s\n", e.Name, def, truncateTo(e.Languages, 52), conf)
	}
	return nil
}

func truncateTo(s string, n int) string {
	runes := []rune(s)
	if n <= 0 {
		return ""
	}
	if len(runes) <= n {
		return s
	}
	return string(runes[:n-1]) + "…"
}

// describeClasses renders a validation class list. The empty case is spelled
// out rather than printed blank: "" and "every class" mean the same thing here
// and only one of them says so.
func describeClasses(classes []config.Class) string {
	if len(classes) == 0 {
		return "(every class)"
	}

	names := make([]string, 0, len(classes))
	for _, c := range classes {
		names = append(names, string(c))
	}
	return strings.Join(names, ", ")
}

// cmp returns value, or fallback when value is empty.
func cmp(value, fallback config.StructuredMode) config.StructuredMode {
	if value == "" {
		return fallback
	}
	return value
}

// refusePublishing is improve's one difference from review. This path would
// post each pedantic finding as its own inline thread where the comment form
// answers with one comment, which is a different command under the same name.
//
// Called twice, with the flags before any work and with the resolved ref
// after, because vcs.RefFromEnv supplies a pull request that no flag names.
func refusePublishing(f *reviewFlags, ref vcs.Ref) error {
	if f.pr <= 0 && f.owner == "" && f.repoName == "" && ref.Number <= 0 {
		return nil
	}
	return errors.New("improve does not post to a pull request: it prints locally, " +
		`and "@nitpick-review improve" is how the same pass reaches one`)
}

// printRoundLimit lists what still stands when the limit stopped the series.
func printRoundLimit(report *review.Report) {
	st := report.Rounds
	fmt.Fprintf(os.Stderr, "\nReview round limit reached; no model was called.\n%s\n", st)
	for _, c := range st.Unresolved {
		sev := c.Severity
		if sev == "" {
			sev = "unknown severity"
		}
		fmt.Fprintf(os.Stderr, "  unresolved: %s:%d (%s, %s)\n", c.Path, c.Line, sev, c.Class)
	}
}

// roundsOverride carries the round flags to the engine. -max-rounds defaults
// to -1 so that an explicit 0, which lifts the limit, is told apart from the
// flag being absent.
func roundsOverride(f *reviewFlags) review.RoundsOverride {
	var o review.RoundsOverride
	if f.maxRounds >= 0 {
		n := f.maxRounds
		o.MaxRounds = &n
	}
	if f.stopAt != "" {
		o.StopAt = config.Severity(f.stopAt)
	}
	return o
}

// roundLimitNote is the job summary's account of a limited run: the round line
// and every thread still open, since the summary has no findings table to
// show them in.
func roundLimitNote(st *review.RoundState) string {
	var b strings.Builder
	b.WriteString("Review round limit reached; no model was called. " + st.String())
	for _, c := range st.Unresolved {
		sev := c.Severity
		if sev == "" {
			sev = "unknown severity"
		}
		fmt.Fprintf(&b, "\n> - %s (%s, %s)", md.Code(fmt.Sprintf("%s:%d", c.Path, c.Line)), sev, c.Class)
	}
	return b.String()
}

// textOut is where the printed review goes: stdout, unless -format json has
// claimed stdout for the report, when the review is still printed, on stderr.
func textOut(f *reviewFlags) io.Writer {
	if f.format == "json" {
		return os.Stderr
	}
	return os.Stdout
}
