package review

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/config"
)

// One expert answer in a form this tool cannot act on is not an outage. The model answered,
// so the validation stage ran; what it said carries no verdict, and the finding stands with
// the reason it was not settled. Failing the stage over it made the review exit 2 for a
// single answer (#314).
func malformedAnswers() map[string]string {
	return map[string]string{
		"a refutation with no reason":               `{"verdict":"refuted"}`,
		"a severity verdict with no level":          `{"verdict":"severity","reason":"rated too high"}`,
		"a severity verdict with no reason":         `{"verdict":"severity","revised_severity":"nit"}`,
		"a severity verdict with an invented level": `{"verdict":"severity","reason":"rated too high","revised_severity":"P3"}`,
		"an unresolved verdict with no reason":      `{"verdict":"unresolved"}`,
		"a verdict this tool does not know":         `{"verdict":"maybe","reason":"it depends"}`,
		"no verdict at all":                         `{"reason":"looks fine"}`,
	}
}

func TestAMalformedExpertAnswerKeepsTheFindingAndDoesNotFailTheStage(t *testing.T) {
	for name, response := range malformedAnswers() {
		t.Run(name, func(t *testing.T) {
			model := &scriptedLLM{fallback: response}
			v := newValidator(model, config.Validation{Enabled: true})

			kept, overruled, failures := v.validateWithCoverage(context.Background(), []Finding{claimed}, claimedCode)

			if model.callCount() != 1 {
				t.Fatalf("expert calls = %d, want 1: the rest proves nothing unless the expert answered", model.callCount())
			}
			if len(failures) != 0 {
				t.Errorf("failures = %+v: an answer that could not be used is not a stage that did not run", failures)
			}
			if len(kept) != 1 || len(overruled) != 0 {
				t.Fatalf("kept %d overruled %d, want the finding kept", len(kept), len(overruled))
			}
			if kept[0].Severity != claimed.Severity {
				t.Errorf("severity = %q, want the reviewer's %q", kept[0].Severity, claimed.Severity)
			}
		})
	}
}

// Kept is not the same as checked, and a reader has to be told the difference. Autofix reads
// this note to refuse the finding.
func TestAMalformedExpertAnswerLeavesTheFindingNotSettledAndSaysWhyItCouldNotBeUsed(t *testing.T) {
	for name, response := range malformedAnswers() {
		t.Run(name, func(t *testing.T) {
			v := newValidator(&scriptedLLM{fallback: response}, config.Validation{Enabled: true})

			kept, _, _ := v.validateWithCoverage(context.Background(), []Finding{claimed}, claimedCode)

			if !strings.Contains(kept[0].Unresolved, "answer could not be used") || kept[0].UnresolvedBy == "" {
				t.Fatalf("Unresolved = %q by %q, want the finding marked as not resolved and why", kept[0].Unresolved, kept[0].UnresolvedBy)
			}
			if strings.Contains(kept[0].Unresolved, "did not complete") {
				t.Errorf("Unresolved = %q: a malformed answer is described as an outage", kept[0].Unresolved)
			}
			if body := renderComment(kept[0], true, nil); !strings.Contains(body, NotSettled) {
				t.Errorf("the comment does not carry %q, so autofix would not refuse it:\n%s", NotSettled, body)
			}
		})
	}
}

// A real outage still fails the stage: nothing was answered, so nothing was checked.
func TestAnExpertThatCannotBeReachedStillFailsTheStage(t *testing.T) {
	v := newValidator(&scriptedLLM{err: context.DeadlineExceeded}, config.Validation{Enabled: true})

	_, _, failures := v.validateWithCoverage(context.Background(), []Finding{claimed}, claimedCode)

	if len(failures) != 1 || failures[0].Stage != "validation" {
		t.Errorf("failures = %+v, want the validation stage reported as failed", failures)
	}
}

// Nothing is silent when every answer is unusable: each finding says so on its own comment, and
// the run logs how many. A lone malformed answer is the case that failed a review (#314), so the
// stage cannot be failed by a count of them.
func TestWhenEveryAnswerIsMalformedEachFindingSaysSoAndTheRunLogsTheCount(t *testing.T) {
	two := []Finding{claimed, {Path: claimed.Path, Line: claimed.Line + 1, Severity: "error", Class: "correctness", Title: "other"}}
	var logs strings.Builder
	v := newValidator(&scriptedLLM{fallback: `{"reason":"looks fine"}`}, config.Validation{Enabled: true})
	v.Log = slog.New(slog.NewTextHandler(&logs, nil))

	kept, _, failures := v.validateWithCoverage(context.Background(), two, claimedCode)

	if len(failures) != 0 {
		t.Errorf("failures = %+v, want none", failures)
	}
	for i, f := range kept {
		if !strings.Contains(f.Unresolved, "answer could not be used") {
			t.Errorf("finding %d carries no note that its answer could not be used: %q", i, f.Unresolved)
		}
	}
	if !strings.Contains(logs.String(), "2 of 2 expert answers could not be used") {
		t.Errorf("the log does not count the unusable answers:\n%s", logs.String())
	}
}
