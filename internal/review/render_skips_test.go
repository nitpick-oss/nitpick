package review

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/bundle"
	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/practices"
)

// deferredTasks builds the skips the design packer writes when review.max_design_tasks
// cuts a change: one per task, and the task's id and rank are inside the reason, so
// no two share one.
func deferredTasks(n int) []bundle.Skip {
	skips := make([]bundle.Skip, 0, n)
	for i := range n {
		skips = append(skips, bundle.Skip{Path: fmt.Sprintf("pkg/f%d.go", i),
			Reason: fmt.Sprintf("task-%d: left out by review.max_design_tasks (rank %d of %d)", i, i+101, n+100)})
	}
	return skips
}

// GitHub cuts a review body from the end, and the practices block is written last, so a
// skip list that grows with the change removes the one part that says why a check failed.
func TestThousandsOfDeferredDesignTasksDoNotPushThePracticesBlockOutOfTheBody(t *testing.T) {
	blocks := practices.Finding{Rule: "yamllint(truthy)", Target: practices.Target{Kind: practices.FileTarget, ID: "a.yml", Line: 14}, Title: "truthy value should be one of [false, true]", Blocking: true}
	report := &Report{Plan: &bundle.Plan{Batches: []bundle.Batch{{}}, Skipped: deferredTasks(3000)}, Practices: practicesReport(blocks)}

	body := renderSummary(report, config.Defaults())

	const limit = 40000 // the forge cuts at 59,000 and the markers added after rendering need room
	if len(body) > limit {
		t.Errorf("the body is %d bytes for 3,000 deferred tasks, over %d", len(body), limit)
	}
	for _, want := range []string{"Engineering practices", "yamllint(truthy)"} {
		if !strings.Contains(body, want) {
			t.Errorf("the body does not contain %q, the reason the check failed", want)
		}
	}
	if !strings.Contains(body, "2980 more file(s) under 2980 other reason(s)") {
		t.Errorf("the body does not count the tasks it stopped listing:\n%.600s", body)
	}
}

// A bound that hides entries has to say how many, or a short list reads as a complete one.
func TestAShortSkipListIsPrintedInFullWithNoCountOfMore(t *testing.T) {
	report := &Report{Plan: &bundle.Plan{Batches: []bundle.Batch{{}}, Skipped: deferredTasks(5)}}
	body := renderSummary(report, config.Defaults())
	for i := range 5 {
		if !strings.Contains(body, fmt.Sprintf("task-%d:", i)) {
			t.Errorf("task-%d is missing from a list of five", i)
		}
	}
	if strings.Contains(body, "not shown") {
		t.Errorf("a list of five reports hidden entries:\n%s", body)
	}
}

// Nothing reviewed is the case where the notice is the whole review, and it counted by reason
// with no bound of its own.
func TestANoticeThatNothingWasReviewedAlsoBoundsItsListOfReasons(t *testing.T) {
	blocks := practices.Finding{Rule: "yamllint(truthy)", Target: practices.Target{Kind: practices.FileTarget, ID: "a.yml", Line: 14}, Title: "truthy", Blocking: true}
	report := &Report{Plan: &bundle.Plan{Skipped: deferredTasks(3000)}, Practices: practicesReport(blocks)}

	body := renderSummary(report, config.Defaults())

	if !strings.Contains(body, "Nothing in this change was reviewed") {
		t.Fatal("setup: a plan with no batches did not produce the nothing-reviewed notice")
	}
	if len(body) > 40000 {
		t.Errorf("the body is %d bytes for 3,000 skipped files", len(body))
	}
	if !strings.Contains(body, "Engineering practices") {
		t.Error("the body does not contain the practices block")
	}
	// The details list under "Files not reviewed" prints the same line, so the notice is
	// read on its own or a wrong count here would hide behind the other list.
	if notice := nothingReviewedNotice(report); !strings.Contains(notice, "2980 more file(s) under 2980 other reason(s)") {
		t.Errorf("the notice does not count what it stopped listing:\n%.800s", notice)
	}
}

// A fixture with one file per reason cannot tell a count of files from a count of reasons.
func TestTheCountOfWhatIsNotShownSeparatesFilesFromReasons(t *testing.T) {
	var skips []bundle.Skip
	for r := range 25 {
		for f := range 3 {
			skips = append(skips, bundle.Skip{Path: fmt.Sprintf("r%d/f%d.go", r, f), Reason: fmt.Sprintf("reason %d", r)})
		}
	}
	const want = "and 15 more file(s) under 5 other reason(s), not shown"

	if got := groupByReason(skips, ""); !strings.Contains(got, want) {
		t.Errorf("the grouped list does not say %q:\n%s", want, got)
	}
	if got := nothingReviewedNotice(&Report{Plan: &bundle.Plan{Skipped: skips}}); !strings.Contains(got, want) {
		t.Errorf("the nothing-reviewed notice does not say %q:\n%s", want, got)
	}
}
