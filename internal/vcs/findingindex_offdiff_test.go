package vcs

import (
	"fmt"
	"strings"
	"testing"
)

func TestTheOffDiffIndexListsEachFindingWithItsLocationAndCountsThemAll(t *testing.T) {
	out := offDiffIndex([]IndexEntry{
		{Path: "a.go", Line: 4, Title: "Spelling", Severity: "nit"},
		{Path: "b.go", Line: 9, Title: "Leak", Severity: "error", Mark: "E!"},
	})
	for _, want := range []string{
		"Outside the diff (2)",
		"1. Nit Spelling, `a.go:4`",
		"2. E! Leak, `b.go:9`",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the list is missing %q:\n%s", want, out)
		}
	}
}

func TestTheOffDiffIndexWithNothingToListIsEmptyBecauseThereIsNothingOffTheDiff(t *testing.T) {
	if out := offDiffIndex(nil); out != "" {
		t.Fatalf("an empty list rendered:\n%s", out)
	}
}

func TestTheOffDiffIndexPastTheRowCapSaysHowManyItDoesNotShowAndKeepsTheFullCount(t *testing.T) {
	var entries []IndexEntry
	for i := range maxTableRows + 5 {
		entries = append(entries, IndexEntry{Path: "a.go", Line: i + 1, Title: fmt.Sprintf("t%d", i), Severity: "nit"})
	}
	out := offDiffIndex(entries)
	if want := fmt.Sprintf("Outside the diff (%d)", maxTableRows+5); !strings.Contains(out, want) {
		t.Errorf("the heading lost the full count %q:\n%s", want, out)
	}
	if !strings.Contains(out, "_5 more not shown._") {
		t.Errorf("the cut was not counted:\n%s", out)
	}
	if n := strings.Count(out, "\n1. ") + strings.Count(out, "\n12. "); n != 2 {
		t.Errorf("the list does not run from 1 to %d:\n%s", maxTableRows, out)
	}
	if strings.Contains(out, fmt.Sprintf("\n%d. ", maxTableRows+1)) {
		t.Errorf("the list is longer than the cap:\n%s", out)
	}
}

func TestAHostileOffDiffTitleOrPathCannotLeaveItsListItem(t *testing.T) {
	out := offDiffIndex([]IndexEntry{{
		Path: "a.go`\n9. forged", Line: 1, Severity: "error",
		Title: "</details><!-- nitpick:x --> <img src=x onerror=y>\n2. injected\n# heading",
	}})
	for _, bad := range []string{"</details><!--", "<!--", "<img", "\n2. injected", "\n# heading", "\n9. forged"} {
		if strings.Contains(out, bad) {
			t.Errorf("hostile text reached the list as %q:\n%s", bad, out)
		}
	}
	if n := strings.Count(out, "</details>"); n != 1 {
		t.Errorf("%d closing tags, want the list's own one", n)
	}
}

func TestTheSummaryListsOffDiffFindingsOnlyWhenTheReviewCarriesThem(t *testing.T) {
	comments := []Comment{{Path: "a.go", Line: 1, Side: SideRight, Severity: "error", Title: "Nil write", Body: "x"}}
	off := []IndexEntry{{Path: "c.go", Line: 7, Title: "Elsewhere", Severity: "warning"}}

	plain, _ := publishCapturing(t, Review{Summary: "s", Comments: comments})
	with, _ := publishCapturing(t, Review{Summary: "s", Comments: comments, OffDiff: off})

	if strings.Contains(plain.Body, "Outside the diff") {
		t.Errorf("the default summary changed:\n%s", plain.Body)
	}
	if !strings.Contains(with.Body, "Outside the diff (1)") || !strings.Contains(with.Body, "`c.go:7`") {
		t.Errorf("the off-diff finding is not in the summary:\n%s", with.Body)
	}
	if !strings.Contains(with.Body, "| Severity | Finding | Where |") {
		t.Errorf("the inline table was lost:\n%s", with.Body)
	}
}

func TestAReviewWithOnlyOffDiffFindingsStillListsThem(t *testing.T) {
	got, _ := publishCapturing(t, Review{Summary: "s", OffDiff: []IndexEntry{{Path: "c.go", Line: 7, Title: "Elsewhere", Severity: "warning"}}})
	if !strings.Contains(got.Body, "Outside the diff (1)") {
		t.Fatalf("the only finding was not listed:\n%s", got.Body)
	}
}

func TestTurningTheIndexOffLeavesOutTheOffDiffListToo(t *testing.T) {
	got, _ := publishCapturing(t, Review{Summary: "s", OmitIndex: true, OffDiff: []IndexEntry{{Path: "c.go", Line: 7, Title: "Elsewhere"}}})
	if strings.Contains(got.Body, "Outside the diff") {
		t.Fatalf("review.finding_index: false did not turn the list off:\n%s", got.Body)
	}
}
