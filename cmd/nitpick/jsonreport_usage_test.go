package main

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/nitpick-oss/nitpick/internal/insights"
	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/review"
	llms "github.com/nocturnium/llm-go-sdk/v6"
)

// What the reviewer prints is what the hub reads: the report is encoded here and decoded by the
// hub's own submission type, so a key renamed on either side leaves the review without them.
func TestTheDurationAndTokensTheReviewerPrintsAreWhatTheHubKeeps(t *testing.T) {
	report := &review.Report{
		Elapsed: 4200 * time.Millisecond,
		ModelCalls: []llm.CallRecord{
			{Usage: &llms.Usage{PromptTokens: 1000, CompletionTokens: 200}},
			{Usage: &llms.Usage{PromptTokens: 300, CompletionTokens: 50}},
		},
	}
	var out bytes.Buffer
	if err := writeJSONReport(&out, resultClean, report); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]any{"repo": "acme/api", "report": json.RawMessage(out.Bytes())})
	if err != nil {
		t.Fatal(err)
	}

	var sub insights.Submission
	if err := json.Unmarshal(body, &sub); err != nil {
		t.Fatal(err)
	}
	kept := sub.Review("ci")

	if kept.DurationMS == nil || *kept.DurationMS != 4200 {
		t.Errorf("duration = %v, want 4200", kept.DurationMS)
	}
	if kept.Tokens == nil || *kept.Tokens != 1550 {
		t.Errorf("tokens = %v, want 1550", kept.Tokens)
	}
}

// A report returned before the pipeline started carries a zero that is not a duration, and a run
// with no meter carries no tokens. Neither may reach the hub as a measured zero.
func TestAReportThatNeverRanThePipelineReportsNoDurationAndNoTokens(t *testing.T) {
	var out bytes.Buffer
	if err := writeJSONReport(&out, resultError, &review.Report{}); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{"repo": "acme/api", "report": json.RawMessage(out.Bytes())})

	var sub insights.Submission
	if err := json.Unmarshal(body, &sub); err != nil {
		t.Fatal(err)
	}
	kept := sub.Review("ci")

	if kept.DurationMS != nil || kept.Tokens != nil {
		t.Errorf("duration = %v, tokens = %v, want both unset", kept.DurationMS, kept.Tokens)
	}
}

// The scope the engine measured is what the hub keeps: encoded here and decoded by the hub's own
// submission type, with a run that read nothing kept as a zero and a report without one as unset.
func TestTheScopeTheReviewerPrintsIsWhatTheHubKeeps(t *testing.T) {
	keep := func(report *review.Report) *insights.Scope {
		t.Helper()
		var out bytes.Buffer
		if err := writeJSONReport(&out, resultClean, report); err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(map[string]any{"repo": "acme/api", "report": json.RawMessage(out.Bytes())})
		var sub insights.Submission
		if err := json.Unmarshal(body, &sub); err != nil {
			t.Fatal(err)
		}
		return sub.Review("ci").Scope
	}

	if got := keep(&review.Report{Scope: &review.Scope{Files: 4, Lines: 120}}); got == nil || *got != (insights.Scope{Files: 4, Lines: 120}) {
		t.Errorf("scope = %v, want 4 files and 120 lines", got)
	}
	if got := keep(&review.Report{Scope: &review.Scope{}}); got == nil || *got != (insights.Scope{}) {
		t.Errorf("a run that read nothing = %v, want a set zero", got)
	}
	if got := keep(&review.Report{}); got != nil {
		t.Errorf("a report that never narrowed the change = %+v, want unset", *got)
	}
}

// The overlay the reviewer prints is what the hub keeps, and a run with the overlay off, which the
// reviewer still prints a block for, is kept as no overlay and not as an empty one.
func TestTheOverlayTheReviewerPrintsIsWhatTheHubKeeps(t *testing.T) {
	keep := func(report *review.Report) *insights.Learnings {
		t.Helper()
		var out bytes.Buffer
		if err := writeJSONReport(&out, resultClean, report); err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(map[string]any{"repo": "acme/api", "report": json.RawMessage(out.Bytes())})
		var sub insights.Submission
		if err := json.Unmarshal(body, &sub); err != nil {
			t.Fatal(err)
		}
		return sub.Review("ci").Learnings
	}

	got := keep(&review.Report{Learnings: review.LearningsStatus{
		State: "retrieved", Revision: "base1", Applicable: 2, Retrieved: 1, Total: 2,
		Entries: []review.LearningRef{{ID: "context", Title: "Handler context", ApprovedBy: "operator", SourceURL: "https://example.test/1"}, {ID: "second", Title: "Second"}},
	}})
	if got == nil || got.State != "retrieved" || got.Total != 2 || len(got.Entries) != 2 || got.Entries[0].ApprovedBy != "operator" || got.Entries[0].SourceURL != "https://example.test/1" {
		t.Errorf("overlay = %+v, want the run's two entries with their approver and source", got)
	}
	if off := keep(&review.Report{Learnings: review.LearningsStatus{State: "disabled"}}); off != nil {
		t.Errorf("a run with the overlay off kept %+v, want none", off)
	}
	if none := keep(&review.Report{}); none != nil {
		t.Errorf("a report with no overlay kept %+v, want none", none)
	}
}

func TestCommentsPostedTheReviewerPrintsIsWhatTheHubKeeps(t *testing.T) {
	keep := func(report *review.Report) *int {
		t.Helper()
		var out bytes.Buffer
		if err := writeJSONReport(&out, resultClean, report); err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(map[string]any{"repo": "acme/api", "report": json.RawMessage(out.Bytes())})
		var sub insights.Submission
		if err := json.Unmarshal(body, &sub); err != nil {
			t.Fatal(err)
		}
		return sub.Review("ci").CommentsPosted
	}

	three := 3
	zero := 0
	if got := keep(&review.Report{CommentsPosted: &three}); got == nil || *got != 3 {
		t.Errorf("comments_posted = %v, want 3", got)
	}
	if got := keep(&review.Report{CommentsPosted: &zero}); got == nil || *got != 0 {
		t.Errorf("comments_posted zero = %v, want 0", got)
	}
	if got := keep(&review.Report{}); got != nil {
		t.Errorf("unreported comments_posted = %v, want nil", *got)
	}
}
