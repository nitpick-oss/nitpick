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
	if !strings.Contains(with.Body, "| Severity | Finding | Location |") {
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

func offDiffEntries(n int) []IndexEntry {
	var out []IndexEntry
	for i := range n {
		out = append(out, IndexEntry{Path: "c.go", Line: i + 1, Title: strings.Repeat("a long title ", 6), Severity: "warning"})
	}
	return out
}

// A summary near its limit loses the list and keeps one line saying how many findings are outside
// the diff, at every size where a line fits. The sweep is what shows both branches are reached.
func TestASummaryTooFullForTheOffDiffListStillSaysHowManyAreOutsideTheDiff(t *testing.T) {
	comments := []Comment{
		{Path: "a.go", Line: 1, Side: SideRight, Severity: "error", Title: "Nil write", Body: "x"},
		{Path: "b.go", Line: 2, Side: SideRight, Severity: "nit", Title: "Spelling", Body: "x"},
	}
	for name, group := range map[string]bool{"flat": false, "grouped": true} {
		var listed, countOnly int
		// To 58400: the summary carries about 420 bytes of its own, and the count line needs about 55
		// of the 1000 under the limit; past that nothing fits and the index is left out whole.
		for size := 56000; size <= 58400; size += 40 {
			got, _ := publishCapturing(t, Review{
				Summary: strings.Repeat("x", size), Comments: comments, GroupIndex: group, OffDiff: offDiffEntries(12),
			})
			switch {
			case strings.Contains(got.Body, "<b>Outside the diff (12)</b>"):
				listed++
			case strings.Contains(got.Body, "**Outside the diff (12)**, not listed here."):
				countOnly++
			default:
				t.Fatalf("%s, summary of %d bytes: the off-diff findings are not counted anywhere (body %d bytes)", name, size, len(got.Body))
			}
		}
		if listed == 0 || countOnly == 0 {
			t.Errorf("%s: the sweep reached the list %d times and the count line %d times, want both", name, listed, countOnly)
		}
	}
}

func TestInlineAndOffDiffFindingsAreCountedSeparatelyAndTheInlineHeadingSaysSo(t *testing.T) {
	comments := []Comment{
		{Path: "a.go", Line: 1, Side: SideRight, Severity: "error", Title: "Nil write", Body: "x"},
		{Path: "b.go", Line: 2, Side: SideRight, Severity: "nit", Title: "Spelling", Body: "x"},
	}
	off := []IndexEntry{{Path: "c.go", Line: 7, Title: "Elsewhere", Severity: "warning"}}

	grouped, _ := publishCapturing(t, Review{Summary: "s", Comments: comments, GroupIndex: true, OffDiff: off})
	flat, _ := publishCapturing(t, Review{Summary: "s", Comments: comments, OffDiff: off})
	for name, body := range map[string]string{"grouped": grouped.Body, "flat": flat.Body} {
		for _, want := range []string{"Inline findings (2)", "Outside the diff (1)", "`c.go:7`"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: missing %q:\n%s", name, want, body)
			}
		}
	}
	for _, want := range []string{"<b>Error</b> · 1", "<b>Nit</b> · 1"} {
		if !strings.Contains(grouped.Body, want) {
			t.Errorf("the grouped counts lost %q:\n%s", want, grouped.Body)
		}
	}

	plain, _ := publishCapturing(t, Review{Summary: "s", Comments: comments})
	if strings.Contains(plain.Body, "Inline findings") || !strings.Contains(plain.Body, "Findings (2)") {
		t.Errorf("the default heading changed:\n%s", plain.Body)
	}
}

// The count line is reserved before the inline index is sized, so there is no summary size at
// which the index is shown and the off-diff count is not. The window is about the width of the
// count line, so the sweep goes a byte at a time across it.
func TestTheInlineIndexIsNeverShownWithoutTheOffDiffCountBesideIt(t *testing.T) {
	comments := []Comment{
		{Path: "a.go", Line: 1, Side: SideRight, Severity: "error", Title: "Nil write", Body: "x"},
		{Path: "b.go", Line: 2, Side: SideRight, Severity: "nit", Title: "Spelling", Body: "x"},
	}
	for name, group := range map[string]bool{"flat": false, "grouped": true} {
		var withIndex, withoutIndex int
		for size := 58450; size <= 58950; size++ {
			got, _ := publishCapturing(t, Review{
				Summary: strings.Repeat("x", size), Comments: comments, GroupIndex: group, OffDiff: offDiffEntries(12),
			})
			hasIndex := strings.Contains(got.Body, "Inline findings (")
			hasCount := strings.Contains(got.Body, "Outside the diff (12)")
			if hasIndex {
				withIndex++
			} else {
				withoutIndex++
			}
			if hasIndex && !hasCount {
				t.Fatalf("%s, summary of %d bytes: the inline index is shown and the off-diff count is not", name, size)
			}
		}
		// The sweep has to see the index both shown and dropped, or the invariant was never tested
		// at the edge. The flat table is dropped whole when it does not fit. The grouped index
		// shrinks to a line of counts first and is dropped only when under leftOutNoteBytes of
		// room is left, which this range reaches near its top.
		if withIndex == 0 || withoutIndex == 0 {
			t.Errorf("%s: the sweep saw the index %d times and its absence %d times, want both", name, withIndex, withoutIndex)
		}
	}
}
