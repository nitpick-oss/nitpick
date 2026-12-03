package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/bundle"
	"github.com/nitpick-oss/nitpick/internal/practices"
	"github.com/nitpick-oss/nitpick/internal/review"
)

func incompleteLog(t *testing.T, report *review.Report) string {
	t.Helper()
	return incompleteLogFor(t, resultError, report)
}

func incompleteLogFor(t *testing.T, result actionResult, report *review.Report) string {
	t.Helper()
	var out bytes.Buffer
	printIncomplete(&out, result, report)
	return out.String()
}

func TestAnIncompleteReviewLogNamesEachCauseOfTheExit(t *testing.T) {
	t.Run("a stage that failed", func(t *testing.T) {
		got := incompleteLog(t, &review.Report{Stages: []review.StageStatus{{Stage: "slop expert validation", Reason: "the model did not answer"}}})
		if !strings.Contains(got, "Stage did not complete: slop expert validation (the model did not answer)") {
			t.Fatalf("the failed stage was not named: %q", got)
		}
	})
	t.Run("files that were not read", func(t *testing.T) {
		got := incompleteLog(t, &review.Report{Incomplete: []string{"a.go", "b.go"}})
		if !strings.Contains(got, "Not reviewed (a batch failed): a.go, b.go") {
			t.Fatalf("the unread files were not named: %q", got)
		}
	})
	t.Run("practices evidence that is incomplete", func(t *testing.T) {
		report := &review.Report{Practices: &practices.Report{}}
		if report.Practices.ExitCode() != 2 {
			t.Fatal("setup: an empty practices report must read as incomplete evidence")
		}
		got := incompleteLog(t, report)
		if !strings.Contains(got, "Practices evidence incomplete: ") {
			t.Fatalf("the practices problem was not named: %q", got)
		}
	})
}

// Rule 10: an empty log must mean the review finished, and a review that did not finish must never
// print nothing. The second half is the one that fails if a new cause is added to PipelineComplete
// without a line here.
func TestTheIncompleteLogIsEmptyOnlyForAReviewThatFinished(t *testing.T) {
	for _, result := range []actionResult{resultClean, resultFindings, resultSettled} {
		if got := incompleteLogFor(t, result, &review.Report{}); got != "" {
			t.Fatalf("a finished review that ended as %s printed a cause: %q", result, got)
		}
	}
	// A planner exclusion is not a cause. Without the fast-review guard, a finished review whose
	// plan skipped a file for the file limit would print "Not reviewed" beside a clean result.
	notFast := &review.Report{Plan: &bundle.Plan{Skipped: []bundle.Skip{{Path: "big.go", Reason: bundle.ReasonFileLimit}}}}
	if got := incompleteLogFor(t, resultClean, notFast); got != "" {
		t.Fatalf("a finished review that was not a fast review printed a cause: %q", got)
	}
	for name, report := range map[string]*review.Report{
		"a stage":   {Stages: []review.StageStatus{{Stage: "triage", Reason: "x"}}},
		"a file":    {Incomplete: []string{"a.go"}},
		"practices": {Practices: &practices.Report{}},
		"all of it": {Incomplete: []string{"a.go"}, Stages: []review.StageStatus{{Stage: "triage", Reason: "x"}}, Practices: &practices.Report{}},
	} {
		if report.PipelineComplete() {
			t.Fatalf("%s: setup: the report must be incomplete", name)
		}
		if incompleteLog(t, report) == "" {
			t.Fatalf("%s: an incomplete review printed no cause, so the error that ends the run has nothing beside it", name)
		}
	}
}

// A run can end as an error with every stage and file intact: a fast review that left a changed file
// unread, or a failure with no cause the engine records. The log names the file in the first and
// the result in the second, because an error line with nothing beside it is what #410 reports.
func TestAnErrorWithNoFailedStageStillSaysWhyInTheLog(t *testing.T) {
	t.Run("a fast review that left a changed file unread", func(t *testing.T) {
		report := &review.Report{FastReview: true, Plan: &bundle.Plan{Skipped: []bundle.Skip{
			{Path: "big.go", Reason: bundle.ReasonFileLimit},
			{Path: "gen.go", Reason: bundle.ReasonGenerated},
		}}}
		got := incompleteLogFor(t, resultError, report)
		if !strings.Contains(got, "Not reviewed (exceeded review.max_files): big.go") {
			t.Fatalf("the skipped file was not named: %q", got)
		}
		if strings.Contains(got, "gen.go") {
			t.Fatalf("an ordinary exclusion was reported as a cause: %q", got)
		}
	})
	t.Run("an error with no cause recorded", func(t *testing.T) {
		got := incompleteLogFor(t, resultError, &review.Report{})
		if !strings.Contains(got, "Review did not complete: the review ended as error") {
			t.Fatalf("the result was not named: %q", got)
		}
	})
	t.Run("a round limit", func(t *testing.T) {
		got := incompleteLogFor(t, resultLimit, &review.Report{})
		if !strings.Contains(got, "the review ended as limit") {
			t.Fatalf("the limit was not named: %q", got)
		}
	})
	t.Run("a stage that failed is not also reported as a bare result", func(t *testing.T) {
		got := incompleteLog(t, &review.Report{Stages: []review.StageStatus{{Stage: "triage", Reason: "timeout"}}})
		if strings.Contains(got, "Review did not complete") {
			t.Fatalf("a cause that was named was repeated as a result: %q", got)
		}
	})
}

// ordinarySkip is the line between a file the planner was right to leave out and one a reviewer
// never read. Each reason is pinned both ways, so moving one across the line fails here.
func TestOrdinarySkipNamesExactlyTheExclusionsThatLeaveNothingUnread(t *testing.T) {
	want := map[string]bool{
		bundle.ReasonIgnored: true, bundle.ReasonGenerated: true, bundle.ReasonBinary: true,
		bundle.ReasonDeleted: true, bundle.ReasonNoChanges: true,
		bundle.ReasonFileLimit: false, bundle.ReasonUnavailable: false, bundle.ReasonTooLarge: false,
		bundle.ReasonOverBudget: false, bundle.ReasonNotText: false,
	}
	for reason, ordinary := range want {
		if got := ordinarySkip(reason); got != ordinary {
			t.Errorf("ordinarySkip(%q) = %v, want %v", reason, got, ordinary)
		}
	}
}

func TestTheJSONReportCarriesTheSkippedFilesOfAFastReviewAndNothingWhenItFinished(t *testing.T) {
	decode := func(result actionResult, report *review.Report) jsonReport {
		t.Helper()
		var buf bytes.Buffer
		if err := writeJSONReport(&buf, result, report); err != nil {
			t.Fatal(err)
		}
		var got jsonReport
		if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	skips := []bundle.Skip{{Path: "big.go", Reason: bundle.ReasonFileLimit}, {Path: "a.png", Reason: bundle.ReasonBinary}}
	got := decode(resultError, &review.Report{FastReview: true, Plan: &bundle.Plan{Skipped: skips}})
	if got.Complete || len(got.IncompleteReasons) != 1 || got.IncompleteReasons[0] != (review.IncompleteCause{Kind: "skipped", Name: "big.go", Detail: bundle.ReasonFileLimit}) {
		t.Errorf("fast review: complete=%v reasons=%+v, want one skipped entry for big.go", got.Complete, got.IncompleteReasons)
	}
	got = decode(resultClean, &review.Report{Plan: &bundle.Plan{Skipped: skips}})
	if !got.Complete || len(got.IncompleteReasons) != 0 {
		t.Errorf("finished run: complete=%v reasons=%+v, want none", got.Complete, got.IncompleteReasons)
	}
}
