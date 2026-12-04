package vcs

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

func groupedGitHub(t *testing.T) *GitHub {
	t.Helper()
	return newFakeGitHub(t, func(http.ResponseWriter, *http.Request) {})
}

// section returns the text of one severity's collapsed row, so a test can say which group a
// finding is in and not only that it is somewhere in the index.
func section(t *testing.T, index, severity string) string {
	t.Helper()
	m := regexp.MustCompile(`(?s)<details><summary><b>` + severity + `</b> · \d+</summary>.*?</details>`).FindString(index)
	if m == "" {
		t.Fatalf("no %s group in:\n%s", severity, index)
	}
	return m
}

func TestTheGroupedIndexCountsEachSeverityAndPutsEachFindingInItsOwnGroup(t *testing.T) {
	index := groupedGitHub(t).findingIndexBySeverity(testRef(), []Comment{
		{Path: "a.go", Line: 1, Side: SideRight, Severity: "nit", Title: "Spelling"},
		{Path: "b.go", Line: 2, Side: SideRight, Severity: "error", Title: "Nil write"},
		{Path: "c.go", Line: 3, Side: SideRight, Severity: "error", Title: "Lost update"},
		{Path: "d.go", Line: 4, Side: SideRight, Severity: "warning", Title: "Slow loop"},
	}, 20000)

	for _, want := range []string{"**Findings (4)**", "<b>Error</b> · 2", "<b>Warning</b> · 1", "<b>Nit</b> · 1"} {
		if !strings.Contains(index, want) {
			t.Errorf("index lacks %q:\n%s", want, index)
		}
	}
	errors, nits := section(t, index, "Error"), section(t, index, "Nit")
	if !strings.Contains(errors, "[Nil write](") || !strings.Contains(errors, "[Lost update](") || strings.Contains(errors, "Spelling") {
		t.Errorf("the error group holds the wrong findings:\n%s", errors)
	}
	if !strings.Contains(nits, "[Spelling](") || strings.Contains(nits, "Nil write") {
		t.Errorf("the nit group holds the wrong findings:\n%s", nits)
	}
	if !strings.Contains(errors, "1. [Nil write]") || !strings.Contains(errors, "2. [Lost update]") {
		t.Errorf("a group is not a numbered list in order:\n%s", errors)
	}
}

func TestTheGroupedIndexListsTheMostSevereGroupFirstAndAnUnknownSeverityLast(t *testing.T) {
	index := groupedGitHub(t).findingIndexBySeverity(testRef(), []Comment{
		{Path: "a.go", Line: 1, Severity: "nit", Title: "n"},
		{Path: "b.go", Line: 2, Severity: "odd", Title: "o"},
		{Path: "c.go", Line: 3, Severity: "critical", Title: "c"},
	}, 20000)

	c, n, o := strings.Index(index, "<b>Critical"), strings.Index(index, "<b>Nit"), strings.Index(index, "<b>Odd")
	if c < 0 || n < 0 || o < 0 || c >= n || n >= o {
		t.Errorf("groups are out of order (critical %d, nit %d, odd %d):\n%s", c, n, o, index)
	}
}

func TestTheGroupedIndexOfAReviewWithNoFindingsIsEmptyBecauseThereIsNothingToList(t *testing.T) {
	if got := groupedGitHub(t).findingIndexBySeverity(testRef(), nil, 20000); got != "" {
		t.Errorf("an empty review has an index: %q", got)
	}
}

func TestTheGroupedIndexThatDoesNotFitSaysHowManyFindingsItLeftOut(t *testing.T) {
	var comments []Comment
	for i := range 40 {
		comments = append(comments, Comment{Path: "a.go", Line: i + 1, Side: SideRight, Severity: "warning",
			Title: fmt.Sprintf("Finding number %d with a title of some length", i+1)})
	}

	index := groupedGitHub(t).findingIndexBySeverity(testRef(), comments, 1500)

	listed := strings.Count(index, "](")
	m := regexp.MustCompile(`_(\d+) finding\(s\) are in their threads`).FindStringSubmatch(index)
	if m == nil {
		t.Fatalf("no note on what was left out:\n%s", index)
	}
	var left int
	fmt.Sscan(m[1], &left)
	if listed+left != len(comments) {
		t.Errorf("listed %d and left out %d, which is not the %d findings", listed, left, len(comments))
	}
	if !strings.Contains(index, "<b>Warning</b> · 40") {
		t.Errorf("the count was cut with the list:\n%s", index)
	}
	if len(index) > 1500 {
		t.Errorf("index is %d bytes, over the room it was given", len(index))
	}
}

func TestTheSummaryKeepsTheSingleTableUnlessTheGroupedIndexIsAskedFor(t *testing.T) {
	comments := []Comment{{Path: "a.go", Line: 1, Side: SideRight, Severity: "error", Title: "Nil write", Body: "x"}}

	plain, _ := publishCapturing(t, Review{Summary: "s", Comments: comments})
	grouped, _ := publishCapturing(t, Review{Summary: "s", Comments: comments, GroupIndex: true})

	if !strings.Contains(plain.Body, "| Severity | Finding | Where |") || strings.Contains(plain.Body, "<b>Error</b> ·") {
		t.Errorf("the default summary changed:\n%s", plain.Body)
	}
	if strings.Contains(grouped.Body, "| Severity | Finding | Where |") || !strings.Contains(grouped.Body, "<b>Error</b> · 1") {
		t.Errorf("the grouped summary did not replace the table:\n%s", grouped.Body)
	}
}
