package review

import (
	"context"
	"testing"

	llms "github.com/nocturnium/llm-go-sdk/v6"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

// The forge applies a suggestion at the comment's own line, so a patch written
// for the merged finding's line would overwrite the survivor's.
func TestATriageMergeDoesNotMoveAPatchOntoTheSurvivorsLine(t *testing.T) {
	fs := twoFindings()
	fs[1].Suggestion = "\tdefer func() { _ = resp.Body.Close() }()"
	model := &scriptedLLM{byPrompt: map[string]string{
		"Review the following changes": mustJSON(t, Result{Findings: fs}),
		"triaging findings": mustJSON(t, TriageResult{Summary: "s", Verdicts: verdictsFor(fs[:1]),
			Dropped: []Drop{{Number: 2, DuplicateOf: 1, Reason: "same cause"}}}),
	}}
	report, err := newEngine(t, model, &stubProvider{diff: engineDiff}, nil).Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Findings) != 1 || len(report.Overruled) != 1 || report.Findings[0].Line != 4 {
		t.Fatalf("merge did not happen: findings %+v, withheld %+v", report.Findings, report.Overruled)
	}
	if got := report.Findings[0].Suggestion; got != "" {
		t.Errorf("the comment on line 4 offers the patch written for line 5: %q", got)
	}
}

func TestAnAbsorbedPatchKeepsTheRangeItReplaces(t *testing.T) {
	survivor := Finding{Path: "a.go", Line: 5, FixEndLine: 9}
	absorb(&survivor, Finding{Path: "a.go", Line: 5, Suggestion: "one\ntwo", FixEndLine: 7})
	if survivor.Suggestion != "one\ntwo" || survivor.FixEndLine != 7 {
		t.Errorf("suggestion %q replaces through line %d, want the merged patch through 7", survivor.Suggestion, survivor.FixEndLine)
	}
	survivor = Finding{Path: "a.go", Line: 5}
	absorb(&survivor, Finding{Path: "b.go", Line: 5, Suggestion: "one"})
	if survivor.Suggestion != "" {
		t.Errorf("a patch for b.go was attached to a.go: %q", survivor.Suggestion)
	}
}

func TestAnEnsembleRefusedForASpendCapReportsTheRefusal(t *testing.T) {
	model := &scriptedLLM{err: &llms.APIError{StatusCode: 402, Type: "insufficient_quota", Code: "budget_exceeded", Message: "day cap spent"}}
	e := newEngine(t, model, &stubProvider{diff: engineDiff}, func(c *config.Config) {
		c.Models.Ensemble = []config.ModelSpec{{Model: "second"}}
	})
	e.Roles.Build = func(spec config.ModelSpec) (*llm.Client, error) { return llm.NewClientForTest(model, spec), nil }
	_, err := e.Review(context.Background(), vcs.Ref{})
	if model.callCount() < 2 {
		t.Fatalf("%d calls; the ensemble did not run", model.callCount())
	}
	if refusal, ok := llm.AsBudgetRefusal(err); !ok || refusal.Message != "day cap spent" {
		t.Errorf("err = %v, want the spend-cap refusal", err)
	}
}
