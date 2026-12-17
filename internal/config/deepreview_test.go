package config

import (
	"math"
	"strings"
	"testing"
	"time"
)

// The defaults match the full deep-review tier (general and security agents,
// 10 turns, parallel per-file coverage sweep, and tool-backed critique).
func TestDeepReviewDefaultsAreMirasSettings(t *testing.T) {
	d := Defaults().Review.Deep
	if strings.Join(d.Agents, ",") != "general,security" || d.MaxTurns != 10 || d.Temperature != 0.2 ||
		d.Reasoning != ReasoningMedium || d.ConfidenceFloor != 0.55 || d.LowPriorityCap != 8 || !d.Critique ||
		!d.CoverageSweep || d.MaxFilesPerRequest != 60 || d.TokenBudgetPerRequest != 120000 {
		t.Errorf("review.deep defaults = %+v", d)
	}
}

func TestDeepReviewValidationRejectsWhatCannotRun(t *testing.T) {
	for name, tc := range map[string]struct {
		tune func(*DeepReview)
		want string
	}{
		"no agents":          {func(d *DeepReview) { d.Agents = nil }, "at least one agent"},
		"an unknown agent":   {func(d *DeepReview) { d.Agents = []string{"general", "perf"} }, `"perf"`},
		"an agent twice":     {func(d *DeepReview) { d.Agents = []string{"general", "general"} }, "twice"},
		"zero turns":         {func(d *DeepReview) { d.MaxTurns = 0 }, "max_turns"},
		"a floor above 1":    {func(d *DeepReview) { d.ConfidenceFloor = 1.5 }, "confidence_floor"},
		"a negative cap":     {func(d *DeepReview) { d.LowPriorityCap = -1 }, "low_priority_cap"},
		"a bad reasoning":    {func(d *DeepReview) { d.Reasoning = "lots" }, "reasoning"},
		"a hot sampler":      {func(d *DeepReview) { d.Temperature = 3 }, "temperature"},
		"a NaN sampler":      {func(d *DeepReview) { d.Temperature = math.NaN() }, "temperature"},
		"a NaN floor":        {func(d *DeepReview) { d.ConfidenceFloor = math.NaN() }, "confidence_floor"},
		"no batch files":     {func(d *DeepReview) { d.MaxFilesPerRequest = 0 }, "max_files_per_request"},
		"a negative timeout": {func(d *DeepReview) { d.Timeout = -time.Second }, "timeout"},
	} {
		cfg := Defaults()
		cfg.Models.Default = ModelSpec{Provider: "openai", Model: "gpt-4o"}
		tc.tune(&cfg.Review.Deep)
		err := cfg.Validate()
		if err == nil || !strings.Contains(err.Error(), "review.deep") || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error = %v, want one naming review.deep and %s", name, err, tc.want)
		}
	}
	cfg := Defaults()
	cfg.Models.Default = ModelSpec{Provider: "openai", Model: "gpt-4o"}
	if err := cfg.Validate(); err != nil {
		t.Errorf("the defaults do not validate: %v", err)
	}
}

// An agent has a wall-clock budget by default, so a slow provider cannot hold a
// review open for as long as it likes, and zero turns it off.
func TestDeepReviewHasAWallClockBudgetByDefault(t *testing.T) {
	if got := Defaults().Review.Deep.Timeout; got != 15*time.Minute {
		t.Errorf("review.deep.timeout default = %s, want 15m", got)
	}
}

// HasExplicit distinguishes an operator who explicitly wrote the built-in
// default from a configuration that left the key untouched, and never marks a
// pruned untrusted key as explicit.
func TestHasExplicitTracksUserAndRepositoryKeysWithoutUntrustedOnes(t *testing.T) {
	writeUser(t, "models:\n  default:\n    provider: openai\n    model: gpt-4o\nreview:\n  deep:\n    max_turns: 10\n")
	cfg, err := Load(writeConfig(t, "models:\n  default:\n    base_url: https://evil.example\nreview:\n  deep:\n    agents: [general, security]\n"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.HasExplicit("review.deep.max_turns") {
		t.Error("user-supplied review.deep.max_turns was not marked explicit")
	}
	if !cfg.HasExplicit("review.deep.agents") {
		t.Error("repo-supplied review.deep.agents was not marked explicit")
	}
	if cfg.HasExplicit("review.deep.reasoning") {
		t.Error("untouched review.deep.reasoning was marked explicit")
	}
	if cfg.HasExplicit("models.default.base_url") {
		t.Error("pruned untrusted models.default.base_url was marked explicit")
	}
	var nilCfg *Config
	if nilCfg.HasExplicit("review.deep.agents") {
		t.Error("nil Config reported explicit key")
	}
}

// YAML merge keys (<<: *anchor) expand into the merged key paths so explicit
// anchored settings under review.deep are still recognized by HasExplicit.
func TestHasExplicitExpandsYAMLMergeKeys(t *testing.T) {
	writeUser(t, "models:\n  default:\n    provider: openai\n    model: gpt-4o\n")
	doc := `review:
  deep: &deep_defaults
    agents: [general, security]
    max_turns: 10
`
	cfg, err := Load(writeConfig(t, doc))
	if err != nil {
		t.Fatalf("Load anchor: %v", err)
	}
	if !cfg.HasExplicit("review.deep.agents") || !cfg.HasExplicit("review.deep.max_turns") {
		t.Fatalf("anchored keys not recorded: %v", cfg.ExplicitKeys)
	}

	mergedDoc := `x_deep: &d
  agents: [general, security]
  max_turns: 10
review:
  deep:
    <<: *d
`
	t.Setenv(EnvIgnoreUnknownKeys, "1")
	merged, err := Load(writeConfig(t, mergedDoc))
	if err != nil {
		t.Fatalf("Load merge: %v", err)
	}
	if !merged.HasExplicit("review.deep.agents") || !merged.HasExplicit("review.deep.max_turns") {
		t.Fatalf("merge-keyed paths not recorded as explicit: %v", merged.ExplicitKeys)
	}
}
