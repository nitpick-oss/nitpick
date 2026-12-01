package review

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/bundle"
	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/diff"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

func cancelled() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

// A select with two ready cases picks one at random, so a slot that is free when the context
// is already done has to be refused every time and not about half of them.
func TestASlotIsNeverGrantedToACancelledContext(t *testing.T) {
	sem := make(chan struct{}, 1)
	for i := range 2000 {
		release, err := acquire(cancelled(), sem)
		if err == nil || release != nil {
			t.Fatalf("attempt %d: a cancelled context was granted a slot", i)
		}
		if len(sem) != 0 {
			t.Fatalf("attempt %d: a refused request left the slot held", i)
		}
	}
}

func TestALiveContextGetsASlotAndGivingItBackFreesIt(t *testing.T) {
	sem := make(chan struct{}, 1)
	release, err := acquire(context.Background(), sem)
	if err != nil || release == nil || len(sem) != 1 {
		t.Fatalf("release = %v, err = %v, held = %d, want a held slot", release != nil, err, len(sem))
	}
	release()
	if len(sem) != 0 {
		t.Errorf("the slot is still held after it was given back")
	}
}

func TestAContextCancelledWhileWaitingForASlotReturnsItsError(t *testing.T) {
	sem := make(chan struct{}, 1)
	sem <- struct{}{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := acquire(ctx, sem); done <- err }()
	cancel()
	if err := <-done; err == nil {
		t.Error("a request that was waiting when its context ended was granted a slot")
	}
}

func fiftyFindings() []Finding {
	fs := make([]Finding, 50)
	for i := range fs {
		fs[i] = Finding{Path: "app.go", Line: i + 1, Class: "correctness", Title: fmt.Sprintf("t%d", i), Severity: "error"}
	}
	return fs
}

func TestVerifyDoesNotCallTheCheckerForAFindingQueuedAfterTheRunWasCancelled(t *testing.T) {
	checker := &toolLLM{}
	e, _ := verifyEngine(t, checker, config.VerifyConfirmed)
	e.Config.Review.Concurrency = 64

	kept, withheld, _, _ := e.verifyFindings(cancelled(), vcs.Ref{}, fiftyFindings(), nil)

	if checker.calls != 0 {
		t.Errorf("the checker was called %d times for a run that was over", checker.calls)
	}
	if len(kept) != 50 || len(withheld) != 0 {
		t.Errorf("kept %d withheld %d: a cancelled run must keep every finding", len(kept), len(withheld))
	}
}

func TestJevDoesNotAskTheDecisionModelForAFindingQueuedAfterTheRunWasCancelled(t *testing.T) {
	d := &fakeDecider{}
	e := jevEngine(t, &toolLLM{}, "", 0.3, d)
	e.Config.Review.Concurrency = 64

	kept, withheld, _ := e.jevFilter(cancelled(), vcs.Ref{}, nil, fiftyFindings(), nil, nil)

	if d.calls() != 0 {
		t.Errorf("the decision model was asked %d times for a run that was over", d.calls())
	}
	if len(kept) != 50 || len(withheld) != 0 {
		t.Errorf("kept %d withheld %d: a cancelled run must keep every finding", len(kept), len(withheld))
	}
}

func batchesFor(n int) *bundle.Plan {
	plan := &bundle.Plan{}
	for i := range n {
		path := fmt.Sprintf("f%d.go", i)
		plan.Batches = append(plan.Batches, bundle.Batch{Entries: []bundle.Entry{{File: &diff.File{Path: path, Kind: diff.ChangeModified}, Content: "package app\n"}}})
	}
	return plan
}

func TestReviewBatchesQueuedAfterTheRunWasCancelledNeverCallTheModelAndAreReportedUnreviewed(t *testing.T) {
	model := &scriptedLLM{fallback: `{"findings":[]}`}
	e := newEngine(t, model, &stubProvider{}, nil)

	_, missing, _, _ := e.analyze(cancelled(), &vcs.PullRequest{}, batchesFor(50), make(chan struct{}, 64))

	if model.callCount() != 0 {
		t.Errorf("the model was called %d times for a run that was over", model.callCount())
	}
	if len(missing) != 50 {
		t.Errorf("%d of 50 batches are reported unreviewed, want all of them", len(missing))
	}
}

func TestStyleBatchesQueuedAfterTheRunWasCancelledNeverCallTheModelAndTheErrorIsReturned(t *testing.T) {
	model := &scriptedLLM{fallback: `{"findings":[]}`}
	e := newEngine(t, model, &stubProvider{}, nil)

	_, err := e.analyzeStyle(cancelled(), &vcs.PullRequest{}, batchesFor(50), make(chan struct{}, 64))

	if model.callCount() != 0 {
		t.Errorf("the model was called %d times for a run that was over", model.callCount())
	}
	if err == nil {
		t.Error("a style pass that never started reports no error, so its missing findings read as none")
	}
}

// A style pass that never ran must not read as one that found nothing. A cancelled run ends
// in an error and no report at all, so there is no report in which style findings are
// missing without anyone being told.
func TestARunCancelledWhileItIsReviewingWithTheStylePassOnIsAnErrorAndNotAReport(t *testing.T) {
	f := Finding{Path: "app.go", Line: 7, Severity: "error", Class: "correctness", Title: "x"}
	ctx, cancel := context.WithCancel(context.Background())
	model := &scriptedLLM{byPrompt: map[string]string{
		"triaging findings":            mustJSON(t, TriageResult{Summary: "s", Verdicts: verdictsFor([]Finding{f})}),
		"Review the following changes": mustJSON(t, Result{Findings: []Finding{f}}),
	}}
	model.onCall = cancel
	e := newEngine(t, model, &stubProvider{diff: engineDiff}, func(c *config.Config) { c.Persona.Nitpick = config.NitpickPedantic })

	report, err := e.Review(ctx, vcs.Ref{})

	if !errors.Is(err, context.Canceled) || report != nil {
		t.Errorf("report = %v, err = %v, want no report and the cancellation", report != nil, err)
	}
}
