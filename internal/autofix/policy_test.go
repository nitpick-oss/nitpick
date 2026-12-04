package autofix

import (
	"fmt"
	"strings"
	"testing"
)

func comment(path string, line int, sev, class string) Comment {
	return Comment{Path: path, Line: line, Fingerprint: fmt.Sprintf("fp-%s-%d", path, line), Severity: sev, Class: class, Body: "body"}
}

func TestEveryCommentThePolicyIsGivenIsEitherSelectedOrSkippedWithAReason(t *testing.T) {
	in := []Comment{
		comment("a.go", 1, "critical", "security"),
		comment("a.go", 9, "error", "bug"),
		comment("b.go", 2, "warning", "bug"),
		comment("b.go", 3, "nit", "style"),
		comment("c.go", 4, "bogus", "bug"),
		{Path: "", Line: 5, Severity: "error", Fingerprint: "fp-gone"},
		{Path: "d.go", Line: 0, Severity: "error", Fingerprint: "fp-zero"},
		comment("a.go", 1, "critical", "security"), // the same finding twice
	}
	chosen, skipped := Policy{}.Select(in)
	if len(chosen)+len(skipped) != len(in) {
		t.Fatalf("%d selected and %d skipped for %d comments: a finding vanished", len(chosen), len(skipped), len(in))
	}
	for _, s := range skipped {
		if strings.TrimSpace(s.Reason) == "" {
			t.Errorf("a skipped finding has no reason: %+v", s)
		}
	}
	if len(chosen) != 2 || chosen[0].Finding.Path != "a.go" || chosen[0].Severity != "critical" {
		t.Errorf("selected %+v, want the critical one first and then the error", chosen)
	}
}

func TestTheMinimumSeverityTheClassesAndTheCapDecideWhatIsFixed(t *testing.T) {
	in := []Comment{
		comment("a.go", 1, "error", "bug"), comment("a.go", 2, "warning", "bug"), comment("a.go", 3, "error", "security"),
		comment("a.go", 4, "critical", "bug"), comment("a.go", 5, "error", "bug"), comment("a.go", 6, "error", "bug"),
	}
	chosen, _ := Policy{MinSeverity: "warning"}.Select(in)
	if len(chosen) != 5 {
		t.Errorf("warning and above: %d selected, want 5", len(chosen))
	}
	chosen, skipped := Policy{Classes: []string{"Security"}}.Select(in)
	if len(chosen) != 1 || chosen[0].Class != "security" {
		t.Errorf("security only: %+v", chosen)
	}
	if !anyReason(skipped, `class "bug"`) {
		t.Errorf("the skipped bugs do not say why: %+v", skipped)
	}
	chosen, skipped = Policy{MaxFindings: 2}.Select(in)
	if len(chosen) != 2 || chosen[0].Severity != "critical" {
		t.Errorf("a cap of two: %+v, want the critical one and then an error", chosen)
	}
	if !anyReason(skipped, "over the cap of 2") {
		t.Errorf("the findings over the cap do not say so: %+v", skipped)
	}
	if chosen, _ := (Policy{}).Select(in); len(chosen) != 5 {
		t.Errorf("the default cap of five selected %d of five errors and a critical", len(chosen))
	}
}

func anyReason(skips []Skip, sub string) bool {
	for _, s := range skips {
		if strings.Contains(s.Reason, sub) {
			return true
		}
	}
	return false
}

func TestASeverityThatCannotBeReadIsNeverFixed(t *testing.T) {
	chosen, skipped := Policy{MinSeverity: "nit"}.Select([]Comment{comment("a.go", 1, "", "bug"), comment("a.go", 2, "catastrophic", "bug")})
	if len(chosen) != 0 || len(skipped) != 2 || !anyReason(skipped, "severity is unknown") {
		t.Errorf("an unknown severity was selected even with the floor at nit: %+v %+v", chosen, skipped)
	}
}

func TestAPolicyThatNamesNoSuchSeverityOrAbsurdLimitsIsRefused(t *testing.T) {
	for name, p := range map[string]Policy{
		"a bad severity":    {MinSeverity: "severe"},
		"negative findings": {MaxFindings: -1},
		"negative attempts": {MaxAttempts: -1},
		"too many attempts": {MaxAttempts: 6},
	} {
		if err := p.Validate(); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if err := (Policy{MinSeverity: "Warning", MaxAttempts: 5}).Validate(); err != nil {
		t.Errorf("a good policy was refused: %v", err)
	}
}

func TestChecksAreRequiredForAnAutomaticFixUnlessTheOperatorSaysOtherwise(t *testing.T) {
	if !(Policy{}).ChecksRequired() {
		t.Error("an unset policy does not require checks")
	}
	off := false
	if (Policy{RequireChecks: &off}).ChecksRequired() {
		t.Error("require_checks: false still requires them")
	}
}

func TestAPartialConfirmationIsFixedOnlyWhereTheRepositoryAllowsItAndADoubtNever(t *testing.T) {
	partial := Comment{Path: "p.go", Line: 1, Fingerprint: "part", Severity: "error", Class: "correctness", Partial: true}
	doubt := Comment{Path: "d.go", Line: 2, Fingerprint: "doubt", Severity: "error", Class: "correctness", Unsettled: true}
	both := Comment{Path: "b.go", Line: 3, Fingerprint: "both", Severity: "error", Class: "correctness", Unsettled: true, Partial: true}

	chosen, skipped := (Policy{}).Select([]Comment{partial, doubt})
	if len(chosen) != 0 || len(skipped) != 2 {
		t.Fatalf("with fix_partial off chosen=%+v skipped=%+v, want nothing chosen", chosen, skipped)
	}
	for _, s := range skipped {
		if s.Path == "p.go" && !strings.Contains(s.Reason, "fix_partial") {
			t.Errorf("the reason for leaving a partial confirmation does not name the key that would allow it: %q", s.Reason)
		}
	}

	chosen, skipped = (Policy{FixPartial: true}).Select([]Comment{partial, doubt, both})
	if len(chosen) != 1 || chosen[0].Finding.Path != "p.go" || !chosen[0].Partial {
		t.Fatalf("with fix_partial on chosen=%+v, want only the partial confirmation, marked partial", chosen)
	}
	if len(skipped) != 2 {
		t.Errorf("skipped=%+v, want the doubt and the comment that is both left alone", skipped)
	}
	for _, s := range skipped {
		if !strings.Contains(s.Reason, "not settled") {
			t.Errorf("a comment a check could not decide about was left for another reason: %q", s.Reason)
		}
	}
}

func TestAFindingNoExpertSettledIsNotSelectedAndSaysWhy(t *testing.T) {
	settled := Comment{Path: "a.go", Line: 3, Fingerprint: "ok", Severity: "error", Class: "correctness"}
	unsettled := Comment{Path: "b.go", Line: 4, Fingerprint: "doubt", Severity: "error", Class: "correctness", Unsettled: true}
	chosen, skipped := (Policy{}).Select([]Comment{unsettled, settled})
	if len(chosen) != 1 || chosen[0].Finding.Path != "a.go" {
		t.Fatalf("chosen = %+v, want only the settled finding", chosen)
	}
	if len(skipped) != 1 || skipped[0].Path != "b.go" || !strings.Contains(skipped[0].Reason, "not settled") {
		t.Errorf("skipped = %+v, want the unsettled one with its reason", skipped)
	}
}
