package review

import (
	"context"
	"encoding/json"
	"testing"

	llms "github.com/nocturnium/llm-go-sdk/v6"

	"github.com/nitpick-oss/nitpick/internal/bundle"
	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/diff"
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

// Three runs that disagree publish nothing. A resume that hands every run the
// same saved answer turns one run's finding into a unanimous vote.
func TestAResumedVoteReplaysEachRunsOwnAnswer(t *testing.T) {
	fs := append(twoFindings(), reported("app.go", 7, "Success returned regardless of response status"))
	model := &roundsLLM{answers: []string{
		mustJSON(t, Result{Findings: fs[:1]}), mustJSON(t, Result{Findings: fs[1:2]}), mustJSON(t, Result{Findings: fs[2:]}),
	}}
	provider := &incrementalProvider{stubProvider: stubProvider{diff: engineDiff}, head: "abcdef"}
	e := resumeEngine(t, &scriptedLLM{}, provider)
	e.Roles.Review = llm.NewClientForTest(model, e.Config.Models.Default)
	e.Config.Review.Votes = 3
	e.SkipTriage = true
	first, err := e.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Findings) != 0 || model.calls != 3 {
		t.Fatalf("first run: %d findings from %d calls, want no majority from 3", len(first.Findings), model.calls)
	}
	provider.prior = &vcs.PriorReview{Progress: provider.published.Progress}
	second, err := e.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if model.calls != 3 || second.ReusedRequests != 3 {
		t.Fatalf("resume made %d new calls and reused %d answers, want 0 and 3", model.calls-3, second.ReusedRequests)
	}
	if len(second.Findings) != 0 {
		t.Errorf("resume published %v, which only one run reported", titles(second))
	}
}

func TestAnAnswerMadeWithReasoningOffIsNotReusedForAReasoningRequest(t *testing.T) {
	model := &scriptedLLM{fallback: `{"findings":[]}`}
	e := newEngine(t, model, &stubProvider{}, nil)
	e.progress = &reviewProgress{current: map[string]json.RawMessage{}}
	b := bundle.Batch{Entries: []bundle.Entry{{File: &diff.File{Path: "a.go", Kind: diff.ChangeModified}}}}
	for i, step := range []struct {
		noReasoning bool
		calls       int
	}{{true, 1}, {true, 1}, {false, 2}, {false, 2}} {
		if _, err := e.analyzeBatchWithOptions(context.Background(), e.Roles.Review, "base", "", b, false, step.noReasoning); err != nil {
			t.Fatal(err)
		}
		if model.callCount() != step.calls {
			t.Errorf("step %d (reasoning off %t): %d calls, want %d", i, step.noReasoning, model.callCount(), step.calls)
		}
		e.progress.prior = e.progress.current
	}
}
