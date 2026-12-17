package review

import (
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/bundle"
	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/diff"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

func planOfFiles(n int) *bundle.Plan {
	var entries []bundle.Entry
	for i := 0; i < n; i++ {
		entries = append(entries, bundle.Entry{File: &diff.File{Path: "f.go"}})
	}
	return &bundle.Plan{Batches: []bundle.Batch{{Entries: entries}}}
}

// The receipt states what ran, and every number in it is counted rather than
// written, so there is nothing in it a model could have invented.
func TestTheReceiptCountsWhatTheRunDid(t *testing.T) {
	report := &Report{
		Files:    diff.Files{{Path: "a.go"}, {Path: "b.go"}, {Path: "c.go"}},
		Plan:     planOfFiles(2),
		Findings: []Finding{{Severity: "error"}, {Severity: "nit"}},
		Linters: []LinterStatus{
			{Linter: "ruff", Outcome: LinterRan},
			{Linter: "golangci-lint", Outcome: LinterRan},
			{Linter: "semgrep", Outcome: LinterSkipped},
		},
		Incomplete: []string{"c.go"},
	}
	report.Counts = counts(report.Findings)

	got := receipt(report)
	for _, want := range []string{"Reviewed 2 of 3 files", "found 2 issues", "1 file could not be reviewed"} {
		if !strings.Contains(got, want) {
			t.Errorf("receipt is missing %q:\n%s", want, got)
		}
	}
	if !strings.Contains(got, "Checked with golangci-lint, ruff.") {
		t.Errorf("analyzers wrong or unsorted:\n%s", got)
	}
	if strings.Contains(got, "semgrep") {
		t.Errorf("an analyzer that did not run was listed:\n%s", got)
	}
}

// A complete review with zero findings uses clear, natural pass wording, while
// partial or failed reviews never claim that files passed.
func TestCleanAndPartialReceiptsDistinguishPassedFromIncomplete(t *testing.T) {
	one := &Report{Files: diff.Files{{Path: "a.go"}}, Plan: planOfFiles(1)}
	if got := receipt(one); got != "1 file passed review.\n" {
		t.Errorf("one-file clean receipt = %q", got)
	}

	two := &Report{
		Files:   diff.Files{{Path: "a.go"}, {Path: "b.go"}},
		Plan:    planOfFiles(2),
		Linters: []LinterStatus{{Linter: "golangci-lint", Outcome: LinterRan}},
	}
	if got := receipt(two); got != "All 2 files passed review. Checked with golangci-lint.\n" {
		t.Errorf("two-file clean receipt = %q", got)
	}

	partial := &Report{
		Files:      diff.Files{{Path: "a.go"}, {Path: "b.go"}},
		Plan:       planOfFiles(1),
		Incomplete: []string{"b.go"},
	}
	if got := receipt(partial); strings.Contains(got, "passed review") || !strings.Contains(got, "Reviewed 1 of 2 files") {
		t.Errorf("partial receipt must not claim pass:\n%s", got)
	}

	failedStage := &Report{
		Files:  diff.Files{{Path: "a.go"}, {Path: "b.go"}},
		Plan:   planOfFiles(2),
		Stages: []StageStatus{{Stage: "triage", Reason: "rate-limited"}},
	}
	if got := receipt(failedStage); strings.Contains(got, "passed review") || !strings.Contains(got, "incomplete") {
		t.Errorf("failed-stage receipt must not claim pass:\n%s", got)
	}

	fast := &Report{
		Files:      diff.Files{{Path: "a.go"}, {Path: "b.go"}},
		Plan:       planOfFiles(2),
		FastReview: true,
	}
	if got := receipt(fast); strings.Contains(got, "passed review") || !strings.Contains(got, "fast pass") {
		t.Errorf("fast-review receipt must not claim full pass:\n%s", got)
	}
}

func TestVerdictLeadsStaticAnalyzerDetailsInSummary(t *testing.T) {
	report := &Report{
		Files:   diff.Files{{Path: "a.go"}, {Path: "b.go"}},
		Plan:    planOfFiles(2),
		Linters: []LinterStatus{{Linter: "golangci-lint", Outcome: LinterRan, State: "isolated"}},
	}
	summary := Render(report, report.Files, config.Defaults()).Summary
	verdictIdx := strings.Index(summary, "All 2 files passed review.")
	linterIdx := strings.Index(summary, "Static analyzers: 1 ran")
	if verdictIdx < 0 || linterIdx < 0 || verdictIdx > linterIdx {
		t.Errorf("want verdict (%d) before static analyzer details (%d):\n%s", verdictIdx, linterIdx, summary)
	}
	if !strings.Contains(summary, "| Status | Files | Findings | Analyzers |") {
		t.Errorf("summary lacks at-a-glance scorecard:\n%s", summary)
	}
}

func TestSummaryHeroRendersStatusSVGsOnlyWithoutMergeRiskCard(t *testing.T) {
	clean := &Report{Files: diff.Files{{Path: "a.go"}}, Plan: planOfFiles(1)}
	cfg := config.Defaults()
	cfg.Review.Images = true
	cfg.Review.ImagesURL = "https://example.test/v1"

	got := Render(clean, clean.Files, cfg).Summary
	if !strings.Contains(got, "https://example.test/v1/clean.svg") {
		t.Errorf("clean summary with images on lacks clean.svg:\n%s", got)
	}

	cfg.Review.MergeRisk = true
	withRisk := Render(clean, clean.Files, cfg).Summary
	if strings.Contains(withRisk, "clean.svg") {
		t.Errorf("merge-risk summary must not duplicate clean.svg beside risk card:\n%s", withRisk)
	}
	if !strings.Contains(withRisk, "risk-low.svg") {
		t.Errorf("merge-risk summary lacks risk-low.svg:\n%s", withRisk)
	}

	cfg.Review.MergeRisk = false
	incomplete := &Report{Files: diff.Files{{Path: "a.go"}}, Plan: planOfFiles(0), Incomplete: []string{"a.go"}}
	gotInc := Render(incomplete, incomplete.Files, cfg).Summary
	if !strings.Contains(gotInc, "https://example.test/v1/incomplete.svg") {
		t.Errorf("incomplete summary with images on lacks incomplete.svg:\n%s", gotInc)
	}
}

func TestSummaryPlacesIndexAnchorAboveDividerAndCollapsedDetails(t *testing.T) {
	report := &Report{
		Files:    diff.Files{{Path: "a.go"}, {Path: "b.go"}},
		Plan:     planOfFiles(2),
		Findings: []Finding{{Path: "a.go", Line: 4, Severity: "error", Title: "Nil deref"}},
		Linters:  []LinterStatus{{Linter: "golangci-lint", Outcome: LinterRan, State: "isolated"}},
		Overruled: []Overruled{{
			Finding: Finding{Path: "b.go", Line: 2, Title: "Speculative"},
			Expert:  deepCritiqueExpert,
			Reason:  "unsupported",
		}},
	}
	report.Counts = counts(report.Findings)

	cfg := config.Defaults()
	cfg.Review.MergeRisk = true
	summary := Render(report, report.Files, cfg).Summary

	heroIdx := strings.Index(summary, "Found 1 issue across 2 files.")
	riskHeroIdx := strings.Index(summary, "**Merge Risk Score:**")
	anchorIdx := strings.Index(summary, vcs.SummaryIndexAnchor)
	dividerIdx := strings.Index(summary, "\n---\n")
	riskDetailsIdx := strings.Index(summary, "<strong>Risk Details</strong>")
	linterIdx := strings.Index(summary, "Static analyzers: 1 ran")
	withheldIdx := strings.Index(summary, "Findings withheld")

	order := []struct {
		name string
		pos  int
	}{
		{"hero", heroIdx},
		{"risk hero", riskHeroIdx},
		{"findings anchor", anchorIdx},
		{"divider", dividerIdx},
		{"risk details", riskDetailsIdx},
		{"static analyzers", linterIdx},
		{"withheld findings", withheldIdx},
	}
	for i := 1; i < len(order); i++ {
		if order[i-1].pos < 0 || order[i].pos < 0 || order[i-1].pos >= order[i].pos {
			t.Fatalf("unexpected section order %+v in:\n%s", order, summary)
		}
	}
}

// Two runs over the same report print the same receipt, since nothing in it
// comes from a model.
func TestTheReceiptIsDeterministic(t *testing.T) {
	report := &Report{
		Files: diff.Files{{Path: "a.go"}}, Plan: planOfFiles(1),
		Linters: []LinterStatus{{Linter: "ruff", Outcome: LinterRan}, {Linter: "actionlint", Outcome: LinterRan}},
	}
	first, second := receipt(report), receipt(report)
	if first != second {
		t.Errorf("two renderings of one report differ:\n%s\n%s", first, second)
	}
	if !strings.Contains(first, "actionlint, ruff") {
		t.Errorf("analyzers are not in name order: %q", first)
	}
}

// The style switch decides which one is published, and the receipt is the
// default.
func TestTheStyleSwitchChoosesTheWalkthrough(t *testing.T) {
	report := &Report{
		Files: diff.Files{{Path: "a.go"}}, Plan: planOfFiles(1),
		Summary: "This change refactors the retry helper.",
	}

	cfg := config.Defaults()
	if got := walkthrough(report, cfg); !strings.Contains(got, "1 file passed review.") {
		t.Errorf("the default is not the receipt:\n%s", got)
	}
	if got := walkthrough(report, cfg); strings.Contains(got, "refactors the retry helper") {
		t.Errorf("the generated prose was published under the receipt style:\n%s", got)
	}

	cfg.Review.SummaryStyle = config.SummaryProse
	if got := walkthrough(report, cfg); !strings.Contains(got, "refactors the retry helper") {
		t.Errorf("prose style did not publish the generated summary:\n%s", got)
	}
}

// A change with nothing in it produces no receipt rather than "Read 0 files".
func TestAnEmptyChangeProducesNoReceipt(t *testing.T) {
	if got := receipt(&Report{}); got != "" {
		t.Errorf("receipt = %q, want empty", got)
	}
	if got := receipt(nil); got != "" {
		t.Errorf("receipt(nil) = %q", got)
	}
}

// A failed stage is not a file, and the count of files a reader is given must
// not include one.
func TestAFailedStageIsNotCountedAsAFile(t *testing.T) {
	report := &Report{
		Files:  diff.Files{{Path: "a.go"}, {Path: "b.go"}},
		Plan:   planOfFiles(2),
		Stages: []StageStatus{{Stage: "style", Reason: "rate-limited"}},
	}

	got := receipt(report)
	if strings.Contains(got, "could not be reviewed") {
		t.Errorf("a stage was counted as a file:\n%s", got)
	}
	if !strings.Contains(stageNotice(report), "style pass failed") {
		t.Errorf("a failed style pass went unreported:\n%s", got)
	}

	report.Incomplete = []string{"b.go"}
	got = receipt(report)
	if !strings.Contains(got, "1 file could not be reviewed") {
		t.Errorf("want one file counted, not two:\n%s", got)
	}
	if !strings.Contains(stageNotice(report), "style pass failed") {
		t.Errorf("both facts must appear:\n%s", got)
	}
}

// Triage is the stage the issue was filed for: a review whose findings were
// published without ever being deduplicated, ranked or summarized, and said so
// nowhere.
func TestAFailedTriageSaysWhatWasLost(t *testing.T) {
	report := &Report{
		Files:  diff.Files{{Path: "a.go"}},
		Plan:   planOfFiles(1),
		Stages: []StageStatus{{Stage: "triage", Reason: "rate-limited"}},
	}

	got := stageNotice(report)
	for _, want := range []string{"Triage failed", "rate-limited", "deduplicated"} {
		if !strings.Contains(got, want) {
			t.Errorf("the notice does not say %q:\n%s", want, got)
		}
	}
	if strings.Contains(receipt(report), "could not be reviewed") {
		t.Errorf("triage failing is not a file failing:\n%s", receipt(report))
	}
}

// A deletion and a fetch failure are both absent from the numerator and are
// not the same news, so the receipt reports them apart.
func TestTheReceiptSeparatesRoutineSkipsFromHoles(t *testing.T) {
	plan := planOfFiles(2)
	plan.Skipped = []bundle.Skip{
		{Path: "gone.go", Reason: bundle.ReasonDeleted},
		{Path: "doc.md", Reason: bundle.ReasonNoChanges},
		{Path: "big.go", Reason: bundle.ReasonTooLarge + " (300 KB)"},
	}
	report := &Report{
		Files: diff.Files{{Path: "a.go"}, {Path: "b.go"}, {Path: "gone.go"}, {Path: "doc.md"}, {Path: "big.go"}},
		Plan:  plan,
	}

	got := receipt(report)
	if !strings.Contains(got, "2 files had nothing to review") {
		t.Errorf("routine skips miscounted:\n%s", got)
	}
	if !strings.Contains(got, "1 file could not be read") {
		t.Errorf("a size limit was counted as routine, despite its suffix:\n%s", got)
	}
}

// With nothing skipped the receipt says nothing about skips.
func TestTheReceiptIsQuietWhenNothingWasSkipped(t *testing.T) {
	report := &Report{Files: diff.Files{{Path: "a.go"}}, Plan: planOfFiles(1)}
	got := receipt(report)
	for _, forbidden := range []string{"nothing to review", "could not be read"} {
		if strings.Contains(got, forbidden) {
			t.Errorf("receipt mentions %q with no skips:\n%s", forbidden, got)
		}
	}
}

// One renderer, said once, and said whether or not the walkthrough runs.
//
// review.summary chooses whether a model's prose is published. A reader who
// turned it off has not asked to stop being told that the findings in front of
// them were never ranked, which is the same rule budgetNote is held to.
func TestADegradedRunSaysItOnceUnderEverySummarySetting(t *testing.T) {
	report := &Report{
		Files:  diff.Files{{Path: "a.go"}},
		Plan:   planOfFiles(1),
		Stages: []StageStatus{{Stage: "triage", Reason: "rate-limited"}},
	}

	for _, summary := range []bool{true, false} {
		cfg := config.Defaults()
		cfg.Review.Summary = summary

		got := Render(report, report.Files, cfg).Summary
		if n := strings.Count(got, "Triage failed"); n != 1 {
			t.Errorf("summary=%t: the stage sentence appears %d times, want 1:\n%s",
				summary, n, got)
		}
	}
}
