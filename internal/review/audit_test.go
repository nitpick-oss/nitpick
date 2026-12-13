package review

import (
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/vcs"
)

func TestDeepCritiqueHandlesOneBasedGradesAndCaseInsensitiveEvidence(t *testing.T) {
	c := 0.85
	findings := []Finding{
		{Path: "a.go", Line: 10, Severity: "warning", Title: "first bug", Confidence: &c},
		{Path: "b.go", Line: 20, Severity: "error", Title: "second bug", Confidence: &c},
	}
	// 1-based numbering with mixed-case evidence must map cleanly to findings 0 and 1.
	grades := []critiqueGrade{
		{Number: 1, Evidence: "Proven", Reason: "confirmed"},
		{Number: 2, Evidence: "PLAUSIBLE", Reason: "likely"},
	}
	kept, withheld, st := applyGrades(findings, grades)
	if st != nil || len(withheld) != 0 || len(kept) != 2 {
		t.Fatalf("1-based grades: kept=%d withheld=%d status=%v, want 2/0/nil", len(kept), len(withheld), st)
	}
	if !hasUsableGrades(grades, len(findings)) {
		t.Error("1-based grades were rejected by hasUsableGrades")
	}
	if hasUsableGrades([]critiqueGrade{{Number: 99, Evidence: "proven"}}, len(findings)) {
		t.Error("out-of-range grades were treated as usable")
	}
}

func TestParseSubmissionRejectsEmptyNullOrWrongKeyPayloads(t *testing.T) {
	for _, raw := range []string{`{}`, `null`, `{"issues":[{"title":"x"}]}`, `[]`} {
		if _, err := parseSubmission(raw); err == nil {
			t.Errorf("parseSubmission(%s) returned nil error; want error", raw)
		}
	}
	if r, err := parseSubmission(`{"findings":[]}`); err != nil || len(r.Findings) != 0 {
		t.Errorf("parseSubmission valid empty findings = (%+v, %v)", r, err)
	}
}

func TestAbsorbPreservesHigherConfidenceCitationAndSuggestion(t *testing.T) {
	low, high := 0.60, 0.92
	survivor := Finding{Path: "a.go", Line: 5, Title: "nil deref", Confidence: &low}
	merged := Finding{
		Path: "a.go", Line: 5, Title: "nil deref",
		Confidence: &high, Citation: "a.go:5", Suggestion: "if x != nil {}",
	}
	absorb(&survivor, merged)
	if survivor.Confidence == nil || *survivor.Confidence != high {
		t.Errorf("confidence = %v, want %v", survivor.Confidence, high)
	}
	if survivor.Citation != "a.go:5" || survivor.Suggestion != "if x != nil {}" {
		t.Errorf("citation/suggestion lost: %q / %q", survivor.Citation, survivor.Suggestion)
	}
}

func TestNewRepoToolsDisablesSearchWhenPinnedHeadIsAbsentFromCheckout(t *testing.T) {
	root, _ := historicalLookupTree(t)
	tools := newRepoTools(root, nil, vcs.Ref{Head: strings.Repeat("0", 40)})
	if tools.canSearch() {
		t.Error("canSearch() = true when pinned revision is absent from .git")
	}
}
