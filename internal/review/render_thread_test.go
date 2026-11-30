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
