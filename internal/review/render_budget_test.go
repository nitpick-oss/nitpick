package review

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/bundle"
	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/practices"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

func failingPractices() *practices.Report {
	return practicesReport(practices.Finding{Rule: "yamllint(truthy)", Target: practices.Target{Kind: practices.FileTarget, ID: "a.yml", Line: 14},
		Title: "truthy value should be one of [false, true]", Blocking: true})
}

func withheld(n int) []Overruled {
	out := make([]Overruled, 0, n)
	for i := range n {
		out = append(out, Overruled{Finding: Finding{Path: fmt.Sprintf("pkg/f%d.go", i), Line: i + 1, Title: strings.Repeat("claim ", 20)},
			Expert: "an expert", Reason: strings.Repeat("because ", 30)})
	}
	return out
}

// The forge cuts a summary from the end and the practices block is written last, so any
// section that grows with the change can remove the one that says why a check failed.
func TestAnyGrowingSectionLeavesThePracticesBlockInsideTheSummaryBudget(t *testing.T) {
	sections := map[string]func(*Report){
		"withheld findings": func(r *Report) { r.Overruled = withheld(3000) },
		"design evidence": func(r *Report) {
			for i := range 200 {
				r.Findings = append(r.Findings, Finding{Path: "a.go", Line: i + 1, Title: "t", Rationale: strings.Repeat("evidence ", 80), SummaryOnly: true})
			}
		},
		"claims with unsupported locations": func(r *Report) {
			for i := range 3000 {
				r.UnpublishedModelFindings = append(r.UnpublishedModelFindings, Finding{Path: "a.go", Line: i + 1, Title: "claim", Unresolved: strings.Repeat("why ", 10)})
			}
		},
	}
	for name, grow := range sections {
		report := &Report{Plan: &bundle.Plan{Batches: []bundle.Batch{{}}}, Practices: failingPractices()}
		grow(report)

		body := renderSummary(report, config.Defaults())

		if len(body) > vcs.SummaryBudget {
			t.Errorf("%s: the summary is %d bytes, over the %d the forge keeps", name, len(body), vcs.SummaryBudget)
		}
		for _, want := range []string{"Engineering practices", "yamllint(truthy)", "left out to keep the engineering practices result", "(" + name + ": "} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: the summary does not contain %q", name, want)
			}
		}
	}
}

// Whole parts are left out, so a cut never ends inside a block and swallows what follows.
func TestWhatIsLeftOutIsWholeSectionsAndTheNoteCountsThem(t *testing.T) {
	report := &Report{Plan: &bundle.Plan{Batches: []bundle.Batch{{}}}, Practices: failingPractices(), Overruled: withheld(3000)}
	body := renderSummary(report, config.Defaults())

	if strings.Count(body, "<details>") != strings.Count(body, "</details>") {
		t.Errorf("a block was cut in the middle: %d opened, %d closed", strings.Count(body, "<details>"), strings.Count(body, "</details>"))
	}
	if !strings.Contains(body, "1 section(s) of this summary were left out") {
		t.Errorf("the note does not count the one section that was left out:\n%.400s", body)
	}
}

func TestASummaryThatFitsLeavesNothingOutAndKeepsThePracticesBlockLast(t *testing.T) {
	report := &Report{Plan: &bundle.Plan{Batches: []bundle.Batch{{}}}, Practices: failingPractices(), Overruled: withheld(2)}
	body := renderSummary(report, config.Defaults())

	if strings.Contains(body, "left out to keep") {
		t.Errorf("a summary that fits reports a section left out:\n%s", body)
	}
	if w, p := strings.Index(body, "Reported by the reviewer, then withheld"), strings.Index(body, "Engineering practices"); w < 0 || p < 0 || w > p {
		t.Errorf("the withheld section is at %d and the practices block at %d, want it first", w, p)
	}
}

// There is no practices block to protect, so nothing is left out for it.
func TestNothingIsLeftOutWhenThereIsNoPracticesReportToProtect(t *testing.T) {
	report := &Report{Plan: &bundle.Plan{Batches: []bundle.Batch{{}}}, Overruled: withheld(3000)}
	body := renderSummary(report, config.Defaults())
	if strings.Contains(body, "left out to keep") || !strings.Contains(body, "pkg/f2999.go") {
		t.Errorf("sections were left out for a practices report that does not exist")
	}
}

// "This review is incomplete" is a fact a reader needs more than a list of the files, so it
// is never one of the sections that can be left out and its own list is bounded.
func TestAReviewThatLostThousandsOfFilesStillSaysItIsIncompleteAndKeepsThePracticesBlock(t *testing.T) {
	report := &Report{Plan: &bundle.Plan{Batches: []bundle.Batch{{}}}, Practices: failingPractices()}
	for i := range 3000 {
		report.Incomplete = append(report.Incomplete, fmt.Sprintf("internal/some/deeply/nested/package/path/file_%d.go", i))
	}
	body := renderSummary(report, config.Defaults())

	if len(body) > vcs.SummaryBudget {
		t.Errorf("the summary is %d bytes, over the %d the forge keeps", len(body), vcs.SummaryBudget)
	}
	for _, want := range []string{"This review is incomplete.", "3000 file(s) could not be reviewed", "Engineering practices", "2980 more"} {
		if !strings.Contains(body, want) {
			t.Errorf("the summary does not contain %q", want)
		}
	}
}

// A part the review does not depend on is left out whole; a notice that makes silence mean
// something is kept at any size.
func TestAPartThatIsNotOptionalIsKeptWhateverItsSizeAndAnOptionalOneIsNot(t *testing.T) {
	big := strings.Repeat("e", 500)
	parts := []summaryPart{{text: big}, {text: "optional", optional: true}}

	got := fitSummary(parts, "BLOCK", 100)

	if !strings.Contains(got, big) || !strings.HasSuffix(got, "BLOCK") {
		t.Errorf("an essential part or the block was lost:\n%.200s", got)
	}
	if strings.Contains(got, "optional") || !strings.Contains(got, "1 section(s) of this summary were left out") {
		t.Errorf("the optional part was kept, or its omission was not counted:\n%.300s", got)
	}
}

// The header and the footer are written around the body, so a part that would fit by itself
// has to be measured with them. Sweeping the size lands one inside their margin.
func TestNoSizeOfSectionPushesTheWholeSummaryOverTheBudget(t *testing.T) {
	for n := 300; n < 700; n++ {
		report := &Report{Plan: &bundle.Plan{Batches: []bundle.Batch{{}}}, Practices: failingPractices()}
		for i := range n {
			report.Overruled = append(report.Overruled, Overruled{Finding: Finding{Path: fmt.Sprintf("p/f%d.go", i), Line: 1, Title: "claim"}, Expert: "e", Reason: strings.Repeat("r", 60)})
		}
		if body := renderSummary(report, config.Defaults()); len(body) > vcs.SummaryBudget {
			t.Fatalf("%d withheld findings: the summary is %d bytes, over %d", n, len(body), vcs.SummaryBudget)
		}
	}
}

func TestTheRoomForTheBodyIsTheBudgetLessTheHeaderTheGapAndTheFooter(t *testing.T) {
	head := strings.Repeat("h", 40)
	if got, want := summaryRoom(head), vcs.SummaryBudget-40-2-len(vcs.SummaryFooter); got != want {
		t.Errorf("room = %d, want %d", got, want)
	}
}

// Essential parts are never left out, so they have to be counted before an optional part is
// placed. Here they leave room for the block and not for the optional part, which fits only if
// their size is ignored.
func TestEssentialBulkIsCountedBeforeAnOptionalPartIsPlaced(t *testing.T) {
	essential := summaryPart{text: strings.Repeat("e", 30000)}
	optional := summaryPart{text: strings.Repeat("o", 20000), optional: true}
	const room = 40000

	got := fitSummary([]summaryPart{essential, optional}, strings.Repeat("b", 5000), room)

	if strings.Contains(got, "ooo") {
		t.Errorf("the optional part was placed although the essential part left no room for it")
	}
	if len(got) > room {
		t.Errorf("the summary is %d bytes, over the %d it was given", len(got), room)
	}
}

// The block is what is protected, so it cannot be the one thing that is not bounded. A policy
// with a thousand violations would otherwise be cut by the forge and cost the withheld findings
// for nothing.
func TestAPracticesReportWithThousandsOfFindingsIsBoundedAndKeepsTheOtherSections(t *testing.T) {
	var findings []practices.Finding
	for i := range 1500 {
		findings = append(findings, practices.Finding{Rule: "yamllint(truthy)", Target: practices.Target{Kind: practices.FileTarget, ID: "a.yml", Line: i + 1}, Title: strings.Repeat("title ", 8), Blocking: true})
	}
	report := &Report{Plan: &bundle.Plan{Batches: []bundle.Batch{{}}}, Practices: practicesReport(findings...), Overruled: withheld(50)}

	body := renderSummary(report, config.Defaults())

	if len(body) > vcs.SummaryBudget {
		t.Errorf("the summary is %d bytes, over the %d the forge keeps", len(body), vcs.SummaryBudget)
	}
	for _, want := range []string{"Engineering practices", "yamllint(truthy)", "Reported by the reviewer, then withheld", "more line(s) of this report are not shown"} {
		if !strings.Contains(body, want) {
			t.Errorf("the summary does not contain %q", want)
		}
	}
	if strings.Contains(body, "left out to keep") {
		t.Errorf("sections were left out although the bounded block leaves room for them")
	}
}

func TestAShortPracticesReportIsShownWholeWithNoNoteOfLinesNotShown(t *testing.T) {
	report := &Report{Plan: &bundle.Plan{Batches: []bundle.Batch{{}}}, Practices: failingPractices()}
	if body := renderSummary(report, config.Defaults()); strings.Contains(body, "are not shown") {
		t.Errorf("a short report claims lines were cut:\n%s", body)
	}
}

func TestTheNoteNamesWhichKindsOfSectionWereLeftOut(t *testing.T) {
	parts := []summaryPart{
		{text: strings.Repeat("w", 600), optional: true, kind: "withheld findings"},
		{text: strings.Repeat("d", 600), optional: true, kind: "design evidence"},
		{text: strings.Repeat("e", 600), optional: true, kind: "design evidence"},
	}
	got := fitSummary(parts, "BLOCK", 100)
	if !strings.Contains(got, "3 section(s) of this summary were left out") || !strings.Contains(got, "withheld findings: 1, design evidence: 2") {
		t.Errorf("the note does not name what was left out:\n%s", got)
	}
}

func TestBoundedPracticesTextStopsAtTheLastWholeLineThatFitsAndCountsTheRest(t *testing.T) {
	text := "aaaa\nbbbb\ncccc\ndddd\n"

	got := boundPracticesText(text, 10)

	if !strings.HasPrefix(got, "aaaa\nbbbb\n") || strings.Contains(got, "cccc") {
		t.Errorf("want the first two whole lines and nothing of the third, got %q", got)
	}
	// Five bytes a line: ten fits two lines exactly, so cccc and dddd are the two not shown. The
	// empty tail after the last newline is not a line.
	if !strings.Contains(got, "... 2 more line(s)") {
		t.Errorf("the count of lines not shown is wrong: %q", got)
	}
	if got := boundPracticesText(text, 20); got != text {
		t.Errorf("text exactly at the limit was cut: %q", got)
	}
}
