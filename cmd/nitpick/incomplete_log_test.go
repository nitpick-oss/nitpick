package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/practices"
	"github.com/nitpick-oss/nitpick/internal/review"
)

func incompleteLog(t *testing.T, report *review.Report) string {
	t.Helper()
	var out bytes.Buffer
	printIncomplete(&out, report)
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
	if got := incompleteLog(t, &review.Report{}); got != "" {
		t.Fatalf("a finished review printed a cause: %q", got)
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
