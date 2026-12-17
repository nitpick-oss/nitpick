package review

import (
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/diff"
)

const threadDiff = "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1,2 +1,3 @@\n one\n+two\n three\n"

func threadFixture(t *testing.T) (*Report, diff.Files, config.Config) {
	t.Helper()
	files, err := parseDiff(threadDiff)
	if err != nil {
		t.Fatal(err)
	}
	report := &Report{Findings: []Finding{{Path: "a.go", Line: 2, Severity: "warning", Title: "Two is wrong\nsecond line"}}}
	return report, files, *config.Defaults()
}

// review.thread reaches the provider. A setting that validates and then changes
// nothing is the failure this pins.
func TestTheThreadSettingReachesTheReviewItPublishes(t *testing.T) {
	report, files, cfg := threadFixture(t)

	if Render(report, files, &cfg).Sticky {
		t.Error("the default thread rendered a sticky review")
	}
	cfg.Review.Thread = config.ThreadSticky
	if !Render(report, files, &cfg).Sticky {
		t.Error("review.thread: sticky did not reach the review")
	}
	if Render(report, files, nil).Sticky {
		t.Error("a nil config rendered a sticky review")
	}
}

// The index lists a comment by its title, flattened to the one line it sits on.
func TestACommentCarriesItsTitleForTheSummaryIndex(t *testing.T) {
	report, files, cfg := threadFixture(t)

	got := Render(report, files, &cfg)
	if len(got.Comments) != 1 {
		t.Fatalf("comments = %d, want 1", len(got.Comments))
	}
	title := got.Comments[0].Title
	if !strings.Contains(title, "Two is wrong") || strings.Contains(title, "\n") {
		t.Errorf("Title = %q, want the finding's title on one line", title)
	}
}

// finding_index reaches the provider, and the default keeps the index.
func TestTheFindingIndexSettingReachesTheReviewItPublishes(t *testing.T) {
	report, files, cfg := threadFixture(t)

	if Render(report, files, &cfg).OmitIndex {
		t.Error("the default omitted the index")
	}
	off := false
	cfg.Review.FindingIndex = &off
	if !Render(report, files, &cfg).OmitIndex {
		t.Error("review.finding_index: false did not reach the review")
	}
}

// finding_index_grouped reaches the provider, and the default keeps the single table.
func TestTheGroupedFindingIndexSettingReachesTheReviewItPublishes(t *testing.T) {
	report, files, cfg := threadFixture(t)

	if Render(report, files, &cfg).GroupIndex {
		t.Error("the default grouped the index")
	}
	cfg.Review.FindingIndexGrouped = true
	if !Render(report, files, &cfg).GroupIndex {
		t.Error("review.finding_index_grouped: true did not reach the review")
	}
}

// The receipt already says how many findings of which severity. Printing the
// counts again under it said the same thing twice.
func TestTheReceiptStyleDoesNotRepeatTheCountsUnderIt(t *testing.T) {
	report, files, cfg := threadFixture(t)
	report.Files, report.Counts = files, counts(report.Findings)

	if n := strings.Count(Render(report, files, &cfg).Summary, "1 warning"); n != 1 {
		t.Errorf("the counts appear %d times, want 1:\n%s", n, Render(report, files, &cfg).Summary)
	}
	cfg.Review.SummaryStyle = config.SummaryProse
	if !strings.Contains(Render(report, files, &cfg).Summary, "**Findings:** 1 warning") {
		t.Error("the prose style lost its counts, which nothing else supplies")
	}
}

func TestASummaryOpensWithAHeadingOrTheBannerAndAnEmptyOneStaysEmpty(t *testing.T) {
	report, files, cfg := threadFixture(t)
	report.Files = files

	if got := Render(report, files, &cfg).Summary; !strings.HasPrefix(got, `<h3 align="center">nitpick</h3>`+"\n\n") {
		t.Errorf("no heading:\n%s", got)
	}
	cfg.Review.Images = true
	cfg.Review.ImagesURL = testBase
	if got := Render(report, files, &cfg).Summary; !strings.HasPrefix(got, `<div align="center"><img src="`+testBase+`/banner.svg" alt="nitpick"`) {
		t.Errorf("no banner:\n%s", got)
	}

	empty := Render(&Report{}, files, config.Defaults())
	if empty.Summary != "" {
		t.Errorf("a review with nothing to say got a summary:\n%s", empty.Summary)
	}
}

func TestEachCommentCarriesTheMarkTheTableShows(t *testing.T) {
	report, files, cfg := threadFixture(t)

	if got := Render(report, files, &cfg).Comments[0].Mark; got != "🟡 Warning" {
		t.Errorf("Mark = %q, want the emoji chip", got)
	}
	cfg.Review.Images = true
	cfg.Review.ImagesURL = testBase
	if got := Render(report, files, &cfg).Comments[0].Mark; !strings.HasPrefix(got, "<img ") {
		t.Errorf("Mark = %q, want the badge image", got)
	}
}

// The receipt sentence is centered with the header above it and the table
// below. The wrapper needs blank lines inside it, and must not be written for a
// receipt with nothing in it.
func TestTheReceiptLineIsCenteredAndAnEmptyOneWritesNoWrapper(t *testing.T) {
	report, files, cfg := threadFixture(t)
	report.Files, report.Counts = files, counts(report.Findings)

	got := Render(report, files, &cfg).Summary
	if !strings.Contains(got, "<div align=\"center\">\n\n**Found 1 issue") || !strings.Contains(got, "\n\n</div>") {
		t.Errorf("the receipt line is not centered:\n%s", got)
	}

	// Nothing to say is no summary at all. An empty wrapper would make it a
	// summary of a heading and an empty box.
	if empty := Render(&Report{}, files, &cfg).Summary; empty != "" {
		t.Errorf("an empty report produced a summary:\n%s", empty)
	}
}
