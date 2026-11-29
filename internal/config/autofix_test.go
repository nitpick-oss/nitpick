package config

import (
	"strings"
	"testing"
)

func autofixFor(t *testing.T, body string) (Autofix, error) {
	t.Helper()
	t.Setenv("NITPICK_NO_USER_CONFIG", "1")
	cfg, err := Load(writeConfig(t, "models:\n  default: {provider: openai, model: test}\nreview:\n  autofix:\n"+body))
	if err != nil {
		return Autofix{}, err
	}
	return cfg.Review.Autofix, nil
}

func TestAutofixIsOffByDefaultAndEveryLimitHasASafeDefault(t *testing.T) {
	t.Setenv("NITPICK_NO_USER_CONFIG", "1")
	cfg, err := Load(writeConfig(t, "models:\n  default: {provider: openai, model: test}\n"))
	if err != nil {
		t.Fatal(err)
	}
	a := cfg.Review.Autofix
	if a.Enabled || a.UseModel || a.RequireChecks != nil || a.PerPullRequest() != 3 {
		t.Errorf("defaults = %+v, want it off, no model, checks unset (required) and three per pull request", a)
	}
}

func TestAnAutofixSectionIsReadWithEveryKey(t *testing.T) {
	a, err := autofixFor(t, `    enabled: true
    min_severity: warning
    classes: [correctness, security]
    max_findings: 7
    use_model: true
    max_attempts: 3
    require_checks: false
    denied_paths: [internal/billing, "*.sql"]
    max_files: 4
    max_changed_lines: 120
    max_per_pull_request: 2
`)
	if err != nil {
		t.Fatal(err)
	}
	if !a.Enabled || a.MinSeverity != "warning" || len(a.Classes) != 2 || a.MaxFindings != 7 || !a.UseModel || a.MaxAttempts != 3 ||
		a.RequireChecks == nil || *a.RequireChecks || len(a.DeniedPaths) != 2 || a.MaxFiles != 4 || a.MaxChangedLines != 120 || a.PerPullRequest() != 2 {
		t.Errorf("autofix = %+v", a)
	}
}

func TestAnAutofixSectionThatCouldNotWorkIsRefusedAtLoadWithTheKeyNamed(t *testing.T) {
	for name, tc := range map[string]struct{ body, want string }{
		"a severity that does not exist":  {"    min_severity: severe\n", "min_severity"},
		"negative findings":               {"    max_findings: -1\n", "must not be negative"},
		"negative lines":                  {"    max_changed_lines: -5\n", "must not be negative"},
		"too many attempts":               {"    max_attempts: 9\n", "max_attempts"},
		"an empty denied path":            {"    denied_paths: [\"\"]\n", "denied_paths"},
		"agentic without the model":       {"    agentic: true\n", "use_model"},
		"too many agent rounds":           {"    use_model: true\n    agentic: true\n    agent_rounds: 9\n", "agent_rounds"},
		"too many agent turns":            {"    use_model: true\n    agentic: true\n    agent_turns: 40\n", "agent_turns"},
		"a key that is not one":           {"    enable: true\n", "enable"},
		"a class nothing is published as": {"    classes: [bug]\n", "classes"},
	} {
		_, err := autofixFor(t, tc.body)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want it to mention %q", name, err, tc.want)
		}
	}
}

func TestAKnownClassIsAcceptedInAnyCase(t *testing.T) {
	a, err := autofixFor(t, "    classes: [Security, correctness]\n")
	if err != nil {
		t.Fatalf("known classes were refused: %v", err)
	}
	if len(a.Classes) != 2 {
		t.Errorf("classes = %v", a.Classes)
	}
}

func TestTheAgentIsOffByDefaultAndReadsItsTwoKeys(t *testing.T) {
	a, err := autofixFor(t, "    use_model: true\n")
	if err != nil || a.Agentic || a.AgentTurns != 0 {
		t.Fatalf("default = %+v, %v, want the agent off", a, err)
	}
	a, err = autofixFor(t, "    use_model: true\n    agentic: true\n    agent_turns: 6\n")
	if err != nil || !a.Agentic || a.AgentTurns != 6 {
		t.Fatalf("read = %+v, %v", a, err)
	}
}

func TestTheAgentRoundsAndTestsKeysAreReadAndTestsAreOnUnlessSetOff(t *testing.T) {
	a, err := autofixFor(t, "    use_model: true\n    agentic: true\n")
	if err != nil || a.AgentRounds != 0 || !a.AddsTests() {
		t.Fatalf("default = %+v, %v, want rounds unset and tests on", a, err)
	}
	a, err = autofixFor(t, "    use_model: true\n    agentic: true\n    agent_rounds: 3\n    add_tests: false\n")
	if err != nil || a.AgentRounds != 3 || a.AddsTests() {
		t.Fatalf("read = %+v, %v", a, err)
	}
}

func TestTheReviewerAndCriticModelsFallBackToTheFixModelAndNeverToTheDefault(t *testing.T) {
	var m Models
	m.Default = ModelSpec{Provider: "openai", Model: "default-model"}
	if _, ok := m.ResolveFixReview(); ok {
		t.Fatal("a reviewer model resolved with no fix model named")
	}
	if _, ok := m.ResolveFixCritic(); ok {
		t.Fatal("a critic model resolved with no fix model named")
	}
	m.Fix = &ModelSpec{Model: "impl"}
	if s, ok := m.ResolveFixReview(); !ok || s.Model != "impl" || s.Provider != "openai" {
		t.Errorf("reviewer = %+v, %v, want the fix model on the default's provider", s, ok)
	}
	m.FixCritic = &ModelSpec{Model: "other"}
	if s, ok := m.ResolveFixCritic(); !ok || s.Model != "other" || s.Provider != "openai" {
		t.Errorf("critic = %+v, %v, want its own model", s, ok)
	}
	if s, _ := m.ResolveFixReview(); s.Model != "impl" {
		t.Errorf("naming a critic changed the reviewer to %q", s.Model)
	}
}
