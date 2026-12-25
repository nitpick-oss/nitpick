package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/review"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

func TestFastReviewScopeBoundsTheModelWork(t *testing.T) {
	cfg := config.Defaults()
	cfg.Practices.Profile = "engineering"
	cfg.Review.RelatedContext = true
	cfg.Review.Knowledge = true
	cfg.Review.Standards = true
	cfg.Validation.Enabled = true
	cfg.Review.Approve.Enabled = true
	cfg.Models.Routes = []config.Route{{Name: "special"}}
	cfg.Models.Ensemble = []config.ModelSpec{{Model: "second"}}
	cfg.Models.Default = config.ModelSpec{Provider: "openrouter", Model: "openai/gpt-5.6-luna", Timeout: 3 * time.Minute}
	cfg.Review.Concurrency = 7
	applyFastReviewScope(cfg)

	if cfg.Review.MaxFiles != 1<<30 || cfg.Review.MaxFilesPerRequest != fastReviewBatchFiles || cfg.Review.Concurrency != 8 {
		t.Fatalf("fast bounds = files:%d batch:%d concurrency:%d", cfg.Review.MaxFiles, cfg.Review.MaxFilesPerRequest, cfg.Review.Concurrency)
	}
	if cfg.Review.IncludeFullFiles || cfg.Review.RelatedContext || cfg.Review.RelatedContextCallers {
		t.Error("fast review must send changed diffs without repository context")
	}
	if cfg.Practices.Profile != "" || cfg.Review.Knowledge || cfg.Review.Standards || cfg.Validation.Enabled || cfg.Review.Approve.Enabled {
		t.Error("fast review retained an optional deep stage")
	}
	if cfg.Models.Default.Provider != "openrouter" || cfg.Models.Default.Model != "openai/gpt-5.6-luna" || cfg.Models.Default.Timeout != 3*time.Minute || cfg.Models.Default.MaxTokens != 16384 || cfg.Models.Default.Reasoning != config.ReasoningOff || cfg.Models.Default.StructuredOutput != config.StructuredText || len(cfg.Models.Routes) != 0 || len(cfg.Models.Ensemble) != 0 {
		t.Error("fast review did not bound every selected model request")
	}
	if cfg.Models.Review == nil || cfg.Models.Review.Provider != "openrouter" || cfg.Models.Review.Model != "openai/gpt-5.6-luna" || cfg.Models.Review.Timeout != 3*time.Minute {
		t.Error("fast review did not preserve its provider model and timeout")
	}
}

func TestFastReviewScopesSubstitutedPolicyWithoutMutation(t *testing.T) {
	base := config.Defaults()
	base.Practices.Profile = "engineering"
	base.Review.Approve.Enabled = true
	base.Models.Default = config.ModelSpec{Provider: "ollama", Model: "local"}
	scoped := fastReviewScoped{inner: fixedPolicy{cfg: base}}
	got, modified, err := scoped.ResolvePolicy(context.Background(), vcs.Ref{}, nil, []string{config.FileName})
	if err != nil || !modified {
		t.Fatalf("substitution: modified=%v err=%v", modified, err)
	}
	if got.Review.MaxFiles != 1<<30 || got.Review.Concurrency != 2 || got.Review.Approve.Enabled || got.Practices.Profile != "" {
		t.Fatalf("unscoped substituted policy: %+v", got.Review)
	}
	if !base.Review.Approve.Enabled || base.Practices.Profile != "engineering" || base.Review.MaxFiles != config.Defaults().Review.MaxFiles {
		t.Fatal("scoping mutated the accepted policy")
	}
}

func TestFastReviewSuppliesAMeasuredFallbackModel(t *testing.T) {
	const wantModel = "deepseek/deepseek-v4.1-flash-1214"
	cfg := config.Defaults()
	applyFastReviewScope(cfg)
	if cfg.Models.Default.Provider != "openrouter" || cfg.Models.Default.Model != wantModel || cfg.Models.Default.Timeout != config.Defaults().Models.Default.Timeout {
		t.Fatalf("fallback model = %s/%s timeout %s, want openrouter/%s", cfg.Models.Default.Provider, cfg.Models.Default.Model, cfg.Models.Default.Timeout, wantModel)
	}
	if cfg.Models.Review == nil || cfg.Models.Review.Provider != "openrouter" || cfg.Models.Review.Model != wantModel {
		t.Fatal("fast review did not select the fallback for the review role")
	}
}

func TestFastReviewFallbackModelStaysWithItsProvider(t *testing.T) {
	// The model fallback applies only where the provider is also falling back,
	// so a named provider keeps a model it serves (here: none, which internal/llm
	// rejects) instead of an OpenRouter slug.
	cfg := config.Defaults()
	cfg.Models.Default = config.ModelSpec{Provider: "ollama", Model: ""}
	applyFastReviewScope(cfg)
	if cfg.Models.Default.Provider != "ollama" || cfg.Models.Default.Model != "" {
		t.Fatalf("provider-only spec became %s/%s, want ollama and no model", cfg.Models.Default.Provider, cfg.Models.Default.Model)
	}
	if cfg.Models.Review == nil || cfg.Models.Review.Provider != "ollama" || cfg.Models.Review.Model != "" {
		t.Fatalf("review role = %+v, want the named provider and no model", cfg.Models.Review)
	}
}

func TestFastReviewSelectsConcurrencyForEachProvider(t *testing.T) {
	for _, tc := range []struct {
		provider string
		want     int
	}{{"openrouter", 8}, {"deepseek", 6}, {"openai", 4}, {"ollama", 2}, {"llamacpp", 2}, {"unknown", 4}, {" OpenRouter ", 8}} {
		t.Run(tc.provider, func(t *testing.T) {
			cfg := config.Defaults()
			cfg.Models.Default.Provider = tc.provider
			applyFastReviewScope(cfg)
			if cfg.Review.Concurrency != tc.want {
				t.Fatalf("concurrency=%d, want %d", cfg.Review.Concurrency, tc.want)
			}
		})
	}
}

func TestFastReviewBoundsConfiguredFallbackModel(t *testing.T) {
	cfg := config.Defaults()
	fallback := config.ModelSpec{Provider: "openrouter", Model: "fallback", Reasoning: "high", MaxTokens: 32000, StructuredOutput: config.StructuredSchema}
	cfg.Models.Default.Fallback = &fallback
	applyFastReviewScope(cfg)
	got, ok := cfg.Models.Review.ResolveFallback()
	if !ok || got.Model != fallback.Model || got.Reasoning != config.ReasoningOff || got.MaxTokens != fastReviewMaxTokens || got.StructuredOutput != config.StructuredText {
		t.Fatal("configured fallback escaped fast-review scope")
	}
	if fallback.Reasoning != "high" {
		t.Fatal("scoping mutated the input fallback")
	}
}

func TestFastReviewDisablesRepositoryAndAutomaticLearnings(t *testing.T) {
	cfg := config.Defaults()
	cfg.Review.Learnings = config.Learnings{Enabled: true, Mode: "auto"}
	applyFastReviewScope(cfg)
	if cfg.Review.Learnings.Enabled || cfg.Review.Learnings.Mode == "auto" {
		t.Fatal("fast review can still load learnings from outside the diff")
	}
}

func TestFastReviewRejectsEngineeringProfile(t *testing.T) {
	err := runFastReview(t.Context(), []string{"-profile", "engineering"})
	if err == nil || !strings.Contains(err.Error(), "does not support") {
		t.Fatalf("fast-review engineering profile error = %v", err)
	}
}

func TestFastReviewConfiguresTheMeasuredConfidenceFloor(t *testing.T) {
	// Mutation: stop setting FastConfidenceFloor in runFastReview and low-confidence
	// findings reach the report unfiltered.
	orig := scopedReview
	t.Cleanup(func() { scopedReview = orig })
	var got *review.Engine
	scopedReview = func(_ context.Context, _ string, _ []string, _ func(*config.Config), configure func(*review.Engine)) error {
		got = &review.Engine{}
		configure(got)
		return nil
	}
	if err := runFastReview(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if got == nil || got.FastConfidenceFloor != fastReviewConfidenceFloor {
		t.Fatalf("FastConfidenceFloor = %v, want %v", got, fastReviewConfidenceFloor)
	}
}

func TestFastReviewPreservesExplicitReviewRoleModel(t *testing.T) {
	cfg := config.Defaults()
	cfg.Models.Default = config.ModelSpec{}
	cfg.Models.Review = &config.ModelSpec{Provider: "ollama", Model: "qwen2.5-coder:14b"}
	applyFastReviewScope(cfg)
	if cfg.Models.Review == nil || cfg.Models.Review.Provider != "ollama" || cfg.Models.Review.Model != "qwen2.5-coder:14b" {
		t.Fatalf("models.review overwritten: %+v", cfg.Models.Review)
	}
	if cfg.Review.Concurrency != 2 {
		t.Fatalf("concurrency = %d, want 2 for ollama", cfg.Review.Concurrency)
	}
}

type unresolvedModelPolicy struct{ cfg *config.Config }

func (u unresolvedModelPolicy) ResolvePolicy(context.Context, vcs.Ref, *vcs.PullRequest, []string) (*config.Config, bool, error) {
	return nil, true, &config.UnresolvedModelError{Config: u.cfg, Err: context.DeadlineExceeded}
}

func TestFastReviewScopedUnwrapsUnresolvedModelError(t *testing.T) {
	base := config.Defaults()
	scoped := fastReviewScoped{inner: unresolvedModelPolicy{cfg: base}}
	got, modified, err := scoped.ResolvePolicy(t.Context(), vcs.Ref{}, nil, []string{config.FileName})
	if err != nil || !modified || got == nil {
		t.Fatalf("ResolvePolicy = (cfg=%v, mod=%v, err=%v), want fallback config with nil err", got, modified, err)
	}
	if got.Models.Review == nil || got.Models.Review.Model != fastReviewFallbackModel {
		t.Fatalf("fallback review model = %+v, want %q", got.Models.Review, fastReviewFallbackModel)
	}
}
