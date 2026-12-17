package main

import (
	"context"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/review"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

// runDeepReview reviews a change with both the general and security agents
// over up to ten turns (unless configured under review.deep), then withholds
// findings below a confidence floor or that a critique finds unsupported.
func runDeepReview(ctx context.Context, args []string) error {
	return scopedReview(ctx, "deep-review", args, applyDeepReviewCommandScope, configureDeepReview)
}

// applyDeepReviewCommandScope applies the deep-review command scope and clears
// practices.profile so explicit `nitpick deep-review` works cleanly on
// repositories whose .nitpick.yaml sets practices.profile: engineering for
// default reviews without mixing design-task packing into deep mode.
func applyDeepReviewCommandScope(cfg *config.Config) {
	cfg.Practices.Profile = ""
	applyDeepReviewScope(cfg)
}

// unwrapEngineeringPolicy removes the engineering profile wrapper for commands
// (fast-review, deep-review) that intentionally bypass practices.profile.
func unwrapEngineeringPolicy(p review.PolicyResolver) review.PolicyResolver {
	if ep, ok := p.(*engineeringReviewPolicy); ok {
		return ep.source
	}
	return p
}

// configureDeepReview enables the multi-agent engine, detaches the engineering
// profile wrappers, and keeps the deep-review scope on a policy resolved for
// each pull request.
func configureDeepReview(engine *review.Engine) {
	engine.Deep = true
	engine.AssessPractices = nil
	engine.Policy = deepReviewScoped{inner: unwrapEngineeringPolicy(engine.Policy)}
	engine.OnPolicy = func(e *review.Engine, _ *config.Config) error {
		e.Deep = true
		return nil
	}
}

// applyDeepReviewScope sends each pull request to the agents whole, within the
// limits review.deep sets, unless the operator explicitly narrowed the batch
// limits or turned review.whole_pull_request off. Explicit review.deep batch
// limits take precedence over review batch limits when whole_pull_request is
// enabled.
func applyDeepReviewScope(cfg *config.Config) {
	if cfg.Review.WholePullRequest == nil || *cfg.Review.WholePullRequest {
		// A limit the operator changed is kept, whichever way: a small local
		// model's context window is the operator's to know, and raising its
		// budget behind their back would send requests it cannot hold. One set
		// to the built-in value (including what nitpick init writes) cannot be
		// told from one left alone, so review.whole_pull_request: false is how
		// to keep exactly those.
		builtin := config.Defaults().Review
		if cfg.HasExplicit("review.deep.max_files_per_request") || cfg.Review.MaxFilesPerRequest == builtin.MaxFilesPerRequest {
			cfg.Review.MaxFilesPerRequest = cfg.Review.Deep.MaxFilesPerRequest
		}
		if cfg.HasExplicit("review.deep.token_budget_per_request") || cfg.Review.TokenBudgetPerRequest == builtin.TokenBudgetPerRequest {
			cfg.Review.TokenBudgetPerRequest = cfg.Review.Deep.TokenBudgetPerRequest
		}
	}
	// Triage writes the prose walkthrough, and deep review replaces triage.
	// Left at prose, the review would open with no walkthrough at all.
	cfg.Review.SummaryStyle = config.SummaryReceipt
}

// deepReviewScoped applies the deep-review scope to a policy resolved for one
// pull request, which would otherwise bring back the ordinary batch limits or
// practices.profile: engineering.
type deepReviewScoped struct{ inner review.PolicyResolver }

// ResolvePolicy narrows a resolved policy to the deep-review scope while
// leaving the original config untouched.
func (d deepReviewScoped) ResolvePolicy(ctx context.Context, ref vcs.Ref, pr *vcs.PullRequest, changed []string) (*config.Config, bool, error) {
	if d.inner == nil {
		return nil, false, nil
	}
	cfg, modified, err := d.inner.ResolvePolicy(ctx, ref, pr, changed)
	if cfg == nil {
		return nil, modified, err
	}
	scoped := *cfg
	applyDeepReviewCommandScope(&scoped)
	return &scoped, modified, err
}
