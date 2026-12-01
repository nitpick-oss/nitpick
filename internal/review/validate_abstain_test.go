package review

import (
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/config"
)

func oversized() Finding {
	return Finding{Path: "a.go", Line: 3, Class: "correctness", Title: "off by one", Severity: "error",
		TaskContext: &TaskContext{ID: "t", Text: strings.Repeat("evidence ", 60000), Lines: map[string]int{"a.go": 3}}}
}

func TestEvidenceTooLargeForTheExpertIsAnAbstentionThatKeepsTheFindingAndTheStageComplete(t *testing.T) {
	model := &scriptedLLM{fallback: `{"verdict":"refuted","reason":"it is fine"}`}
	v := newValidator(model, config.Validation{Enabled: true})
	v.PromptTokenLimit = 60000
	kept, overruled, failures := v.validateWithCoverage(t.Context(), []Finding{oversized()}, nil)
	if len(failures) != 0 {
		t.Errorf("an abstention failed the stage: %+v", failures)
	}
	if model.callCount() != 0 || len(overruled) != 0 {
		t.Errorf("an expert ran on evidence that did not fit: %d calls, overruled %+v", model.callCount(), overruled)
	}
	if len(kept) != 1 || kept[0].UnresolvedBy != "validation" || !strings.Contains(kept[0].Unresolved, "did not run") || !strings.Contains(kept[0].Unresolved, "token limit") {
		t.Errorf("the finding is not kept with the reason it was not checked: %+v", kept)
	}
}

func TestAnOutageStillFailsTheStageWhileAnAbstentionInTheSameRunDoesNot(t *testing.T) {
	model := &scriptedLLM{fallback: `not json at all`}
	v := newValidator(model, config.Validation{Enabled: true})
	v.PromptTokenLimit = 60000
	fits := Finding{Path: "b.go", Line: 1, Class: "correctness", Title: "x", Severity: "error",
		TaskContext: &TaskContext{ID: "u", Text: "short", Lines: map[string]int{"b.go": 1}}}
	kept, _, failures := v.validateWithCoverage(t.Context(), []Finding{oversized(), fits}, nil)
	if len(kept) != 2 {
		t.Fatalf("kept %d findings, want both", len(kept))
	}
	if len(failures) != 1 || !strings.Contains(failures[0].Reason, "1 findings could not be validated") || !strings.Contains(failures[0].Reason, "b.go") {
		t.Errorf("the finding whose expert call failed was not the one the stage failed for: %+v", failures)
	}
}

func TestAnUncheckedFindingsCommentCarriesTheNoteAutofixReadsItBy(t *testing.T) {
	v := newValidator(&scriptedLLM{}, config.Validation{Enabled: true})
	v.PromptTokenLimit = 60000
	kept, _, _ := v.validateWithCoverage(t.Context(), []Finding{oversized()}, nil)
	if len(kept) != 1 {
		t.Fatalf("kept %d findings", len(kept))
	}
	body := renderComment(kept[0], false, nil)
	if !strings.Contains(body, NotSettled) || !strings.Contains(body, "did not run") {
		t.Errorf("the comment of a finding no expert checked does not say so in the words autofix reads: %s", body)
	}
	if strings.Contains(renderComment(Finding{Path: "a.go", Line: 1, Severity: "error", Title: "t"}, false, nil), NotSettled) {
		t.Error("a finding with nothing unresolved carries the unsettled note")
	}
}

func TestOnlyValidationCanMarkAFindingUncheckedAndAnExpertThatLookedIsNotUnchecked(t *testing.T) {
	text := unvalidatedPrefix + ": complete design evidence exceeds expert prompt token limit"
	for name, tc := range map[string]struct {
		f    Finding
		want bool
	}{
		"validation did not run":          {Finding{Unresolved: text, UnresolvedBy: "validation"}, true},
		"another stage wrote that text":   {Finding{Unresolved: text, UnresolvedBy: "triage"}, false},
		"an expert looked and was unsure": {Finding{Unresolved: "could not tell from the code shown", UnresolvedBy: "validation"}, false},
		"nothing unresolved":              {Finding{}, false},
	} {
		if got := tc.f.Unchecked(); got != tc.want {
			t.Errorf("%s: Unchecked = %v, want %v", name, got, tc.want)
		}
	}
}
