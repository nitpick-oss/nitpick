package main

import (
	"context"
	"errors"
	"strings"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/review"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

// fastReviewFindings bounds output without dropping changed files.
const fastReviewFindings = 10

// fastReviewConfidenceFloor withholds low-confidence findings before FastLimit
// is applied; see docs/findings.md.
const fastReviewConfidenceFloor = 0.70

// fastReviewBatchFiles bounds how many diffs ride in a single request. It
// bounds request size, not how many files are reviewed.
const fastReviewBatchFiles = 4

// fastReviewFallbackModel is the measured default OpenRouter model for
// fast-review (see docs/findings.md: 45.5 F1, 75.8% precision, 3.7 s mean,
// $0.001/PR on Qodo Cohort B).
const fastReviewFallbackModel = "deepseek/deepseek-v4.1-flash-1214"

// runFastReview gives a change a bounded first pass. It is intentionally not
// an approval path: the receipt names the stages the fast pass omitted and the
// highest-ranked findings it withheld.
func runFastReview(ctx context.Context, args []string) error {
	return scopedReview(ctx, "fast-review", args, applyFastReviewScope, func(engine *review.Engine) {
		engine.FastReview = true
		engine.FastLimit = fastReviewFindings
		engine.FastConfidenceFloor = fastReviewConfidenceFloor
		engine.SkipTriage = true
		engine.Resume = false
		engine.AssessPractices = nil
		engine.Policy = fastReviewScoped{inner: unwrapEngineeringPolicy(engine.Policy)}
		engine.OnPolicy = func(e *review.Engine, _ *config.Config) error {
			e.Deep = false
			return nil
		}
	})
}

// applyFastReviewScope keeps every request small enough to return promptly
// while still reading the whole change. The command accepts a reduced review
// surface and renders that fact.
func applyFastReviewScope(cfg *config.Config) {
	cfg.Practices.Profile = ""
	cfg.Persona.Nitpick = config.NitpickNormal
	// The planner requires a positive limit even when every file is wanted.
	cfg.Review.MaxFiles = 1 << 30
	cfg.Review.MaxFilesPerRequest = fastReviewBatchFiles
	cfg.Review.TokenBudgetPerRequest = min(cfg.Review.TokenBudgetPerRequest, 12000)
	cfg.Review.IncludeFullFiles = false
	cfg.Review.RelatedContext = false
	cfg.Review.RelatedContextCallers = false
	cfg.Review.Knowledge = false
	cfg.Review.Learnings = config.Learnings{}
	cfg.Review.Standards = false
	cfg.Validation.Enabled = false
	cfg.Review.Critique = nil
	cfg.Review.Verify = ""
	cfg.Review.Jev = config.JevFilter{}
	cfg.Review.Votes = 0
	cfg.Review.Flow = false
	cfg.Execution.Enabled = false
	cfg.Review.Incremental = false
	cfg.Review.Approve.Enabled = false
	// Start from an explicit models.review when configured so fast-review does
	// not discard it in favor of models.default or the OpenRouter fallback.
	reviewModel := cfg.Models.Default
	if cfg.Models.Review != nil && (cfg.Models.Review.Provider != "" || cfg.Models.Review.Model != "") {
		reviewModel = cfg.Models.ResolveModel(config.RoleReview)
	}
	// The fallback model belongs to OpenRouter, so it is set only when the
	// provider is also falling back. A config that names a provider without a
	// model must be left for internal/llm to reject: substituting an OpenRouter
	// slug here would turn that rejection into a request the named provider
	// cannot serve.
	if reviewModel.Provider == "" {
		reviewModel.Provider = "openrouter"
		if reviewModel.Model == "" {
			reviewModel.Model = fastReviewFallbackModel
		}
		if cfg.Models.Default.Provider == "" {
			cfg.Models.Default.Provider = reviewModel.Provider
			if cfg.Models.Default.Model == "" {
				cfg.Models.Default.Model = reviewModel.Model
			}
		}
	}
	// A bounded output cap and disabled reasoning keep the pass responsive
	// without cancelling a provider that needs longer to finish. The cap is
	// wide enough that a model that ignores the off switch can think and still
	// answer: at 4096, deepseek-flash-latest spent every token on reasoning
	// and returned an empty answer.
	boundFastReviewModel(&cfg.Models.Default)
	if fallback := cfg.Models.Default.Fallback; fallback != nil {
		bounded := *fallback
		boundFastReviewModel(&bounded)
		cfg.Models.Default.Fallback = &bounded
	}
	boundFastReviewModel(&reviewModel)
	if fallback := reviewModel.Fallback; fallback != nil {
		bounded := *fallback
		boundFastReviewModel(&bounded)
		reviewModel.Fallback = &bounded
	}
	cfg.Models.Routes = nil
	cfg.Models.Ensemble = nil
	cfg.Models.ValidateEnsemble = nil
	cfg.Review.Concurrency = fastReviewConcurrency(reviewModel.Provider)
	// Preserve the configured provider, model, and timeout; bound tokens and
	// reasoning so each request returns quickly.
	cfg.Models.Review = &reviewModel
}

func boundFastReviewModel(model *config.ModelSpec) {
	model.MaxTokens = fastReviewMaxTokens
	model.Reasoning = config.ReasoningOff
	model.StructuredOutput = config.StructuredText
}

// fastReviewMaxTokens is the answer cap a fast review sets on its model.
const fastReviewMaxTokens = 16384

// fastReviewConcurrency chooses a conservative starting width by provider.
// Account-specific rate limits can be lower than these defaults.
func fastReviewConcurrency(provider string) int {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "openrouter":
		// OpenRouter fronts many upstreams and tolerates wide fan-out.
		return 8
	case "deepseek", "fireworks", "togetherai", "groq", "cerebras":
		return 6
	case "openai", "anthropic", "azure", "mistral":
		return 4
	case "ollama", "llamacpp":
		// Local models are bounded by the machine, not a vendor.
		return 2
	default:
		return 4
	}
}

// fastReviewScoped reapplies the command scope after policy substitution.
type fastReviewScoped struct{ inner review.PolicyResolver }

// ResolvePolicy narrows a resolved policy to the fast-review scope while
// leaving the original config untouched.
func (f fastReviewScoped) ResolvePolicy(ctx context.Context, ref vcs.Ref, pr *vcs.PullRequest, changed []string) (*config.Config, bool, error) {
	if f.inner == nil {
		return nil, false, nil
	}
	cfg, modified, err := f.inner.ResolvePolicy(ctx, ref, pr, changed)
	if err != nil {
		var unresolved *config.UnresolvedModelError
		if errors.As(err, &unresolved) && unresolved.Config != nil {
			scoped := *unresolved.Config
			applyFastReviewScope(&scoped)
			return &scoped, modified, nil
		}
	}
	if cfg == nil {
		return nil, modified, err
	}
	scoped := *cfg
	applyFastReviewScope(&scoped)
	return &scoped, modified, err
}
