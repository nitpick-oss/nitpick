package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/review"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

func critiqueOf(cfg *config.Config) string {
	switch c := cfg.Review.Critique; {
	case c == nil:
		return "unset"
	case *c:
		return "on"
	}
	return "off"
}

// review runs the measured compact multi-agent scope: partitioned sweep plus
// security, five turns, reasoning off for exploration, 0.70 confidence floor,
// medium-reasoning critique, receipt summary, and whole-PR limits.
func TestReviewScopeSelectsCompactMultiAgentDefaults(t *testing.T) {
	cfg := config.Defaults()
	applyReviewScope(cfg)
	if !slices.Equal(cfg.Review.Deep.Agents, []string{config.DeepAgentGeneral, config.DeepAgentSecurity}) {
		t.Errorf("review.deep.agents = %v, want [%s %s]", cfg.Review.Deep.Agents, config.DeepAgentGeneral, config.DeepAgentSecurity)
	}
	if cfg.Review.Deep.MaxTurns != 5 {
		t.Errorf("review.deep.max_turns = %d, want 5", cfg.Review.Deep.MaxTurns)
	}
	if cfg.Review.Deep.Reasoning != config.ReasoningOff {
		t.Errorf("review.deep.reasoning = %q, want off", cfg.Review.Deep.Reasoning)
	}
	if !cfg.Review.Deep.CoverageSweep {
		t.Error("review.deep.coverage_sweep = false, want true")
	}
	if cfg.Review.Deep.ConfidenceFloor != 0.70 {
		t.Errorf("review.deep.confidence_floor = %v, want 0.70", cfg.Review.Deep.ConfidenceFloor)
	}
	if !cfg.Review.Deep.Critique {
		t.Error("review.deep.critique = false, want true")
	}
	if got := cfg.Review.EffectiveSummaryStyle(); got != config.SummaryReceipt {
		t.Errorf("summary style = %q, want %q", got, config.SummaryReceipt)
	}
	if cfg.Review.MaxFilesPerRequest != 60 || cfg.Review.TokenBudgetPerRequest != 120000 {
		t.Errorf("limits = %d files, %d tokens; want 60 and 120000",
			cfg.Review.MaxFilesPerRequest, cfg.Review.TokenBudgetPerRequest)
	}
}

// An operator who explicitly writes review.deep settings in .nitpick.yaml,
// including explicitly choosing the full deep-review defaults [general, security]
// or max_turns 10, keeps what they configured under nitpick review.
func TestReviewScopeKeepsExplicitOperatorDeepOverrides(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, ".nitpick.yaml")
	body := `models:
  default:
    provider: openai
    model: gpt-4o
review:
  deep:
    agents: [general, security]
    max_turns: 10
    reasoning: low
`
	if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NITPICK_NO_USER_CONFIG", "1")
	cfg, err := config.LoadFile(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	applyReviewScope(cfg)
	if !slices.Equal(cfg.Review.Deep.Agents, []string{config.DeepAgentGeneral, config.DeepAgentSecurity}) {
		t.Errorf("explicit review.deep.agents overwritten to %v", cfg.Review.Deep.Agents)
	}
	if cfg.Review.Deep.MaxTurns != 10 {
		t.Errorf("explicit review.deep.max_turns overwritten to %d", cfg.Review.Deep.MaxTurns)
	}
	if cfg.Review.Deep.Reasoning != config.ReasoningLow {
		t.Errorf("explicit review.deep.reasoning overwritten to %q", cfg.Review.Deep.Reasoning)
	}
}

// Custom non-default review.deep values set in memory are also preserved.
func TestReviewScopeKeepsProgrammaticDeepOverrides(t *testing.T) {
	cfg := config.Defaults()
	cfg.Review.Deep.Agents = []string{config.DeepAgentSecurity}
	cfg.Review.Deep.MaxTurns = 4
	applyReviewScope(cfg)
	if !slices.Equal(cfg.Review.Deep.Agents, []string{config.DeepAgentSecurity}) {
		t.Errorf("review.deep.agents = %v, want [security]", cfg.Review.Deep.Agents)
	}
	if cfg.Review.Deep.MaxTurns != 4 {
		t.Errorf("review.deep.max_turns = %d, want 4", cfg.Review.Deep.MaxTurns)
	}
}

// review does not vote unless the operator asks.
func TestReviewScopeDoesNotVoteUnlessTheOperatorAsks(t *testing.T) {
	cases := []struct {
		name string
		set  int
		want int
	}{
		{"unset stays one run", 0, 0},
		{"an operator's count is kept", 3, 3},
		{"one stays one", 1, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := config.Defaults()
			cfg.Review.Votes = c.set
			applyReviewScope(cfg)
			if cfg.Review.Votes != c.want {
				t.Errorf("review.votes = %d, want %d", cfg.Review.Votes, c.want)
			}
		})
	}
}

// None of the scopes set review.critique, review.votes, or whole_pull_request
// behind the operator's back.
func TestTheReviewCommandsLeaveSinglePassCritiqueAndVotesUntouched(t *testing.T) {
	scopes := map[string]func(*config.Config){
		"review":      applyReviewScope,
		"deep-review": applyDeepReviewScope,
		"fast-review": applyFastReviewScope,
		"improve":     applyImproveScope,
	}
	for name, scope := range scopes {
		cfg := config.Defaults()
		scope(cfg)
		if got := critiqueOf(cfg); got != "unset" {
			t.Errorf("%s set review.critique to %s", name, got)
		}
		if cfg.Review.Votes != 0 {
			t.Errorf("%s set review.votes to %d", name, cfg.Review.Votes)
		}
		if cfg.Review.WholePullRequest != nil {
			t.Errorf("%s set review.whole_pull_request", name)
		}
	}
}

// review reads a pull request whole unless the operator turned it off.
func TestReviewScopeReadsWholeUnlessTheOperatorTurnedItOff(t *testing.T) {
	yes, no := true, false
	builtin := config.Defaults().Review
	cases := []struct {
		name      string
		set       *bool
		wantFiles int
		wantToks  int
	}{
		{"unset reads whole", nil, builtin.Deep.MaxFilesPerRequest, builtin.Deep.TokenBudgetPerRequest},
		{"true reads whole", &yes, builtin.Deep.MaxFilesPerRequest, builtin.Deep.TokenBudgetPerRequest},
		{"false keeps the configured batches", &no, builtin.MaxFilesPerRequest, builtin.TokenBudgetPerRequest},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := config.Defaults()
			cfg.Review.WholePullRequest = c.set
			applyReviewScope(cfg)
			if cfg.Review.MaxFilesPerRequest != c.wantFiles || cfg.Review.TokenBudgetPerRequest != c.wantToks {
				t.Errorf("limits = %d files, %d tokens; want %d and %d",
					cfg.Review.MaxFilesPerRequest, cfg.Review.TokenBudgetPerRequest, c.wantFiles, c.wantToks)
			}
		})
	}
}

// A policy resolved for one pull request is built from the repository's own
// configuration, so the review scope has to be applied to it too, without
// touching the policy it was resolved from.
func TestReviewScopeSurvivesAPolicyResolvedForOnePullRequest(t *testing.T) {
	base := config.Defaults()
	base.Models.Default = config.ModelSpec{Provider: "ollama", Model: "local"}
	scoped := reviewScoped{inner: fixedPolicy{cfg: base}}
	got, _, err := scoped.ResolvePolicy(context.Background(), vcs.Ref{}, nil, []string{config.FileName})
	if err != nil {
		t.Fatal(err)
	}
	if got.Review.MaxFilesPerRequest != 60 || !slices.Equal(got.Review.Deep.Agents, []string{config.DeepAgentGeneral, config.DeepAgentSecurity}) || got.Review.Deep.MaxTurns != 5 || !got.Review.Deep.CoverageSweep || got.Review.Deep.Reasoning != config.ReasoningOff || got.Review.Deep.ConfidenceFloor != 0.70 {
		t.Errorf("resolved policy lost the review scope: %d files, agents=%v, turns=%d, sweep=%v, reasoning=%q",
			got.Review.MaxFilesPerRequest, got.Review.Deep.Agents, got.Review.Deep.MaxTurns, got.Review.Deep.CoverageSweep, got.Review.Deep.Reasoning)
	}
	if base.Review.MaxFilesPerRequest != config.Defaults().Review.MaxFilesPerRequest || len(base.Review.Deep.Agents) != 2 || base.Review.Deep.MaxTurns != config.Defaults().Review.Deep.MaxTurns || !base.Review.Deep.CoverageSweep {
		t.Error("scoping changed the policy it was resolved from")
	}
	if none, _, err := (reviewScoped{}).ResolvePolicy(context.Background(), vcs.Ref{}, nil, nil); none != nil || err != nil {
		t.Errorf("no inner resolver gave %v, %v; want nothing", none, err)
	}
}

// The command enables deep mode and wraps its policy resolver.
func TestTheReviewCommandEnablesDeepModeAndWrapsItsPolicyResolver(t *testing.T) {
	base := config.Defaults()
	base.Models.Default = config.ModelSpec{Provider: "ollama", Model: "local"}
	engine := &review.Engine{Config: config.Defaults(), Policy: fixedPolicy{cfg: base}}
	configureReview(engine)
	if !engine.Deep {
		t.Fatal("configureReview did not enable engine.Deep for ordinary review")
	}
	got, _, err := engine.Policy.ResolvePolicy(context.Background(), vcs.Ref{}, nil, []string{config.FileName})
	if err != nil {
		t.Fatal(err)
	}
	if got.Review.MaxFilesPerRequest != 60 || got.Review.Deep.MaxTurns != 5 || !slices.Equal(got.Review.Deep.Agents, []string{config.DeepAgentGeneral, config.DeepAgentSecurity}) {
		t.Errorf("resolved policy = %d files, agents=%v, turns=%d; want review scope",
			got.Review.MaxFilesPerRequest, got.Review.Deep.Agents, got.Review.Deep.MaxTurns)
	}
}

// runReview and runDeepReview select distinct tiers on the same engine, so
// their serialized policies (used by notary and incremental cache keys) never
// collide.
func TestRunReviewAndRunDeepReviewSelectDistinctTiers(t *testing.T) {
	capture := func(fn func(context.Context, []string) error) (string, *config.Config, bool) {
		t.Helper()
		var name string
		var scope func(*config.Config)
		var configure func(*review.Engine)
		saved := scopedReview
		t.Cleanup(func() { scopedReview = saved })
		scopedReview = func(_ context.Context, n string, _ []string, s func(*config.Config), c func(*review.Engine)) error {
			name, scope, configure = n, s, c
			return nil
		}
		if err := fn(context.Background(), nil); err != nil {
			t.Fatal(err)
		}
		cfg := config.Defaults()
		scope(cfg)
		engine := &review.Engine{Config: cfg, Policy: fixedPolicy{cfg: config.Defaults()}}
		configure(engine)
		return name, cfg, engine.Deep
	}

	revName, revCfg, revDeep := capture(runReview)
	deepName, deepCfg, deepDeep := capture(runDeepReview)
	if revName != "review" || !revDeep || deepName != "deep-review" || !deepDeep {
		t.Fatalf("tiers: review=(%q, deep=%v) deep-review=(%q, deep=%v)", revName, revDeep, deepName, deepDeep)
	}
	if !slices.Equal(revCfg.Review.Deep.Agents, []string{config.DeepAgentGeneral, config.DeepAgentSecurity}) || revCfg.Review.Deep.MaxTurns != 5 || !revCfg.Review.Deep.CoverageSweep || revCfg.Review.Deep.Reasoning != config.ReasoningOff || revCfg.Review.Deep.ConfidenceFloor != 0.70 {
		t.Errorf("review tier = agents=%v turns=%d sweep=%v reasoning=%q floor=%v; want [general security] 5 true off 0.70", revCfg.Review.Deep.Agents, revCfg.Review.Deep.MaxTurns, revCfg.Review.Deep.CoverageSweep, revCfg.Review.Deep.Reasoning, revCfg.Review.Deep.ConfidenceFloor)
	}
	if !slices.Equal(deepCfg.Review.Deep.Agents, []string{config.DeepAgentGeneral, config.DeepAgentSecurity}) || deepCfg.Review.Deep.MaxTurns != 10 || !deepCfg.Review.Deep.CoverageSweep {
		t.Errorf("deep-review tier = agents=%v turns=%d sweep=%v; want [general security] 10 true", deepCfg.Review.Deep.Agents, deepCfg.Review.Deep.MaxTurns, deepCfg.Review.Deep.CoverageSweep)
	}
	revBytes, err := yaml.Marshal(revCfg)
	if err != nil {
		t.Fatal(err)
	}
	deepBytes, err := yaml.Marshal(deepCfg)
	if err != nil {
		t.Fatal(err)
	}
	if string(revBytes) == string(deepBytes) {
		t.Fatal("review and deep-review serialized to identical policies; notary and progress keys would collide")
	}
}

// A limit the operator changed is theirs: a small local model's context window
// is not something the default can know, and the scope must not raise the
// budget past what they set. A limit left at the built-in value is replaced.
func TestReviewScopeKeepsALimitTheOperatorChanged(t *testing.T) {
	builtin := config.Defaults().Review
	cases := []struct {
		name      string
		files     int
		tokens    int
		wantFiles int
		wantToks  int
	}{
		{"both left alone", builtin.MaxFilesPerRequest, builtin.TokenBudgetPerRequest, 60, 120000},
		{"a smaller token budget is kept", builtin.MaxFilesPerRequest, 8000, 60, 8000},
		{"a larger token budget is kept", builtin.MaxFilesPerRequest, 500000, 60, 500000},
		{"a smaller file limit is kept", 3, builtin.TokenBudgetPerRequest, 3, 120000},
		{"both changed are both kept", 3, 8000, 3, 8000},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := config.Defaults()
			cfg.Review.MaxFilesPerRequest = c.files
			cfg.Review.TokenBudgetPerRequest = c.tokens
			applyReviewScope(cfg)
			if cfg.Review.MaxFilesPerRequest != c.wantFiles || cfg.Review.TokenBudgetPerRequest != c.wantToks {
				t.Errorf("limits = %d files, %d tokens; want %d and %d",
					cfg.Review.MaxFilesPerRequest, cfg.Review.TokenBudgetPerRequest, c.wantFiles, c.wantToks)
			}
		})
	}
}

// The engineering profile packs its design tasks by the request limits and
// validates them under the token budget, so review must leave a profile run on
// the single-pass engine with its own limits and critique.
func TestReviewScopeLeavesTheEngineeringProfileAlone(t *testing.T) {
	cfg := config.Defaults()
	cfg.Practices.Profile = "engineering"
	files, tokens := cfg.Review.MaxFilesPerRequest, cfg.Review.TokenBudgetPerRequest
	applyReviewScope(cfg)
	if cfg.Review.MaxFilesPerRequest != files || cfg.Review.TokenBudgetPerRequest != tokens {
		t.Errorf("limits became %d files, %d tokens under the engineering profile; want %d and %d",
			cfg.Review.MaxFilesPerRequest, cfg.Review.TokenBudgetPerRequest, files, tokens)
	}
	if got := critiqueOf(cfg); got != "unset" {
		t.Errorf("the critique is %s under the engineering profile, want it left unset", got)
	}
	engine := &review.Engine{Config: cfg}
	configureReview(engine)
	if engine.Deep {
		t.Error("engineering profile enabled engine.Deep, want single-pass engine")
	}
}

// -profile engineering selects the profile after the scope has run, so the
// scope is told about it first. Other commands and other profile values are not
// affected.
func TestTheProfileFlagIsSeenByTheScope(t *testing.T) {
	cases := []struct {
		command, profile string
		want             string
	}{
		{"review", "engineering", "engineering"},
		{"review", "", ""},
		{"deep-review", "engineering", ""},
		{"improve", "engineering", ""},
	}
	for _, c := range cases {
		cfg := config.Defaults()
		profileForScope(c.command, c.profile, cfg)
		if cfg.Practices.Profile != c.want {
			t.Errorf("%s -profile %q left Practices.Profile %q, want %q", c.command, c.profile, cfg.Practices.Profile, c.want)
		}
	}
	cfg := config.Defaults()
	profileForScope("review", "engineering", cfg)
	applyReviewScope(cfg)
	if cfg.Review.MaxFilesPerRequest != config.Defaults().Review.MaxFilesPerRequest {
		t.Errorf("a review run with -profile engineering still got %d files a request", cfg.Review.MaxFilesPerRequest)
	}
}

// deep-review refuses -profile engineering explicitly instead of silently
// running deep mode over an engineering assessment request.
func TestDeepReviewRejectsEngineeringProfile(t *testing.T) {
	err := runDeepReview(t.Context(), []string{"-profile", "engineering"})
	if err == nil || !strings.Contains(err.Error(), "deep-review does not support -profile engineering") {
		t.Fatalf("deep-review -profile engineering err = %v, want explicit refusal", err)
	}
}

// A policy resolved from the base revision may not carry the profile that the
// trusted CLI flag selected. Conversely, an untrusted checkout setting
// practices.profile: engineering must never suppress scoping or deep mode on a
// resolved base policy that did not select the engineering profile.
func TestResolvedPolicyEnforcesEngineeringIntegrityInAllDirections(t *testing.T) {
	basePlain := config.Defaults()
	basePlain.Models.Default = config.ModelSpec{Provider: "ollama", Model: "local"}

	baseEng := config.Defaults()
	baseEng.Models.Default = config.ModelSpec{Provider: "ollama", Model: "local"}
	baseEng.Practices.Profile = "engineering"

	t.Run("CLI -profile engineering preserves engineering even when base has none", func(t *testing.T) {
		checkout := config.Defaults()
		checkout.Practices.Profile = "engineering"
		engine := &review.Engine{
			Config: checkout,
			Policy: &engineeringReviewPolicy{source: fixedPolicy{cfg: basePlain}, loaded: checkout, explicit: true},
		}
		configureReview(engine)
		if engine.Deep {
			t.Fatal("CLI -profile engineering enabled engine.Deep")
		}
		got, _, err := engine.Policy.ResolvePolicy(context.Background(), vcs.Ref{}, nil, []string{config.FileName})
		if err != nil {
			t.Fatal(err)
		}
		if got.Review.MaxFilesPerRequest != basePlain.Review.MaxFilesPerRequest {
			t.Errorf("CLI engineering run had its base policy scoped to %d files", got.Review.MaxFilesPerRequest)
		}
		if err := engine.OnPolicy(engine, got); err != nil {
			t.Fatal(err)
		}
		if engine.Deep {
			t.Fatal("OnPolicy re-enabled Deep under CLI -profile engineering")
		}
	})

	t.Run("untrusted checkout adding practices.profile engineering cannot downgrade base review", func(t *testing.T) {
		checkout := config.Defaults()
		checkout.Practices.Profile = "engineering"
		engine := &review.Engine{
			Config: checkout,
			Policy: &engineeringReviewPolicy{source: fixedPolicy{cfg: basePlain}, loaded: checkout, explicit: false},
		}
		configureReview(engine)
		got, _, err := engine.Policy.ResolvePolicy(context.Background(), vcs.Ref{}, nil, []string{config.FileName})
		if err != nil {
			t.Fatal(err)
		}
		if got.Review.MaxFilesPerRequest != 60 || got.Review.Deep.MaxTurns != 5 || !slices.Equal(got.Review.Deep.Agents, []string{config.DeepAgentGeneral, config.DeepAgentSecurity}) {
			t.Errorf("untrusted checkout prevented scoping of plain base policy: files=%d agents=%v turns=%d",
				got.Review.MaxFilesPerRequest, got.Review.Deep.Agents, got.Review.Deep.MaxTurns)
		}
		if err := engine.OnPolicy(engine, got); err != nil {
			t.Fatal(err)
		}
		if !engine.Deep {
			t.Fatal("untrusted checkout kept engine.Deep=false after restoring plain base policy")
		}
	})

	t.Run("untrusted checkout removing practices.profile engineering cannot force deep mode on engineering base", func(t *testing.T) {
		checkout := config.Defaults()
		engine := &review.Engine{
			Config: checkout,
			Policy: &engineeringReviewPolicy{source: fixedPolicy{cfg: baseEng}, loaded: checkout, explicit: false},
		}
		configureReview(engine)
		got, _, err := engine.Policy.ResolvePolicy(context.Background(), vcs.Ref{}, nil, []string{config.FileName})
		if err != nil {
			t.Fatal(err)
		}
		if got.Review.MaxFilesPerRequest != baseEng.Review.MaxFilesPerRequest {
			t.Errorf("engineering base policy was scoped to %d files", got.Review.MaxFilesPerRequest)
		}
		if err := engine.OnPolicy(engine, got); err != nil {
			t.Fatal(err)
		}
		if engine.Deep {
			t.Fatal("OnPolicy left engine.Deep=true on an engineering base policy")
		}
	})

	t.Run("deep-review detaches practices.profile engineering so explicit deep-review works on engineering repos", func(t *testing.T) {
		selected := false
		engine := &review.Engine{
			Config: config.Defaults(),
			Policy: &engineeringReviewPolicy{
				source:   fixedPolicy{cfg: baseEng},
				loaded:   baseEng,
				selected: func() { selected = true },
			},
		}
		configureDeepReview(engine)
		got, _, err := engine.Policy.ResolvePolicy(context.Background(), vcs.Ref{}, nil, []string{config.FileName})
		if err != nil {
			t.Fatal(err)
		}
		if got.Practices.Profile != "" || selected {
			t.Fatalf("deep-review kept engineering profile=%q selected=%v", got.Practices.Profile, selected)
		}
		if err := engine.OnPolicy(engine, got); err != nil {
			t.Fatalf("deep-review OnPolicy: %v", err)
		}
		if !engine.Deep || engine.AssessPractices != nil {
			t.Fatalf("deep-review Deep=%v AssessPractices!=nil=%v", engine.Deep, engine.AssessPractices != nil)
		}
	})
}

// Existing configs that disabled review.critique: false still disable critique
// under nitpick review unless review.deep.critique was explicitly set.
func TestReviewScopeHonorsReviewCritiqueFalseUnlessDeepCritiqueIsExplicit(t *testing.T) {
	t.Setenv("NITPICK_NO_USER_CONFIG", "1")
	dir := t.TempDir()
	p1 := filepath.Join(dir, "off.yaml")
	if err := os.WriteFile(p1, []byte("models:\n  default:\n    provider: openai\n    model: gpt-4o\nreview:\n  critique: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadFile(p1)
	if err != nil {
		t.Fatal(err)
	}
	applyReviewScope(cfg)
	if cfg.Review.Deep.Critique {
		t.Error("review.critique: false was silently ignored by applyReviewScope")
	}

	p2 := filepath.Join(dir, "override.yaml")
	if err := os.WriteFile(p2, []byte("models:\n  default:\n    provider: openai\n    model: gpt-4o\nreview:\n  critique: false\n  deep:\n    critique: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg2, err := config.LoadFile(p2)
	if err != nil {
		t.Fatal(err)
	}
	applyReviewScope(cfg2)
	if !cfg2.Review.Deep.Critique {
		t.Error("explicit review.deep.critique: true was overwritten by review.critique: false")
	}
}

// Explicit review.deep batch limits override customized review batch limits,
// and explicit model reasoning/temperature carry into review.deep when not set
// there directly.
func TestReviewScopeHonorsExplicitDeepBatchLimitsAndModelTuning(t *testing.T) {
	t.Setenv("NITPICK_NO_USER_CONFIG", "1")
	dir := t.TempDir()
	p := filepath.Join(dir, "custom.yaml")
	body := `models:
  default:
    provider: openai
    model: gpt-4o
    reasoning: off
    temperature: 0.0
review:
  max_files_per_request: 10
  token_budget_per_request: 30000
  deep:
    max_files_per_request: 40
    token_budget_per_request: 90000
`
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	applyReviewScope(cfg)
	if cfg.Review.MaxFilesPerRequest != 40 || cfg.Review.TokenBudgetPerRequest != 90000 {
		t.Errorf("limits = %d files, %d tokens; want explicit review.deep 40 and 90000",
			cfg.Review.MaxFilesPerRequest, cfg.Review.TokenBudgetPerRequest)
	}
	if cfg.Review.Deep.Reasoning != config.ReasoningOff {
		t.Errorf("review.deep.reasoning = %q, want inherited off", cfg.Review.Deep.Reasoning)
	}
	if cfg.Review.Deep.Temperature != 0 {
		t.Errorf("review.deep.temperature = %v, want inherited 0", cfg.Review.Deep.Temperature)
	}
}
