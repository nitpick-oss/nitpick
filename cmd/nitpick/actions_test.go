package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/bundle"
	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/practices"
	"github.com/nitpick-oss/nitpick/internal/review"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

func TestActionsOutputsAndSummaryAreWrittenByTheCLI(t *testing.T) {
	dir := t.TempDir()
	a := actionsEnv{outputs: filepath.Join(dir, "out"), summary: filepath.Join(dir, "summary.md")}

	report := &review.Report{
		Findings: []review.Finding{
			{Path: "a.go", Line: 4, Severity: "error", Title: "Ignored error | from Get"},
			{Path: "b.go", Line: 9, Severity: "nit", Title: "Spelling"},
		},
		Counts:          review.Counts{config.SeverityError: 1, config.SeverityNit: 1},
		Plan:            &bundle.Plan{Batches: []bundle.Batch{{Entries: make([]bundle.Entry, 3)}}},
		AlreadyReported: []review.Finding{{Path: "c.go"}},
		Linters:         []review.LinterStatus{{Linter: "golangci-lint", Outcome: review.LinterRan, State: "isolated"}},
	}
	rendered := vcs.Review{Summary: "Adds a retry path."}
	a.setOutputs(resultFindings, report)
	a.writeSummary(resultFindings, report, &rendered, vcs.Ref{Owner: "o", Repo: "r", Number: 7}, "")

	out, _ := os.ReadFile(a.outputs)
	for _, want := range []string{"result=findings\n", "findings=2\n", "error=1\n", "nit=1\n", "critical=0\n", "files=3\n", "withheld=1\n", "merge_risk_score=27\n", "merge_risk_level=moderate\n"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("outputs lack %q:\n%s", want, out)
		}
	}

	summary, _ := os.ReadFile(a.summary)
	s := string(summary)
	for _, want := range []string{
		`<h3 align="center">nitpick</h3>`,
		"| Result | Files | Findings | Merge Risk | Analyzers |",
		"| 🚨 Findings | `3` | 1 error, 1 nit (+1 prior) | `27 / 100` (Moderate Risk) | `golangci-lint` |",
		"### Summary", "Adds a retry path.",
		"risk-moderate.svg", "**Merge Risk Score:** `27 / 100`", "<summary><strong>Risk Details</strong>",
		"| Error findings | `+26` |",
		"### Findings (2)",
		"| Severity | Location | Category | Finding |",
		"| 🟠 Error | [`a.go:4`](https://github.com/o/r/pull/7/files) | — | Ignored error \\| from Get |",
		"<summary><strong>Already Reported (1)</strong>",
		"| `golangci-lint` | ✅ ran | isolated |",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("summary lacks %q:\n%s", want, s)
		}
	}
	// The error row sorts above the nit row whatever order the report holds.
	if strings.Index(s, "| 🟠 Error |") > strings.Index(s, "| ⚪ Nit |") {
		t.Error("findings are not ordered most severe first")
	}
}

func TestActionsAreSilentOutsideActions(t *testing.T) {
	a := actionsEnv{}
	if a.active() {
		t.Fatal("no files, not active")
	}
	// Neither call may write anywhere or panic with nothing configured.
	a.setOutputs(resultError, nil)
	a.writeSummary(resultError, nil, nil, vcs.Ref{}, "note")
}

func TestResultForFollowsTheGate(t *testing.T) {
	report := &review.Report{Findings: []review.Finding{{Severity: "warning"}}}
	if resultFor(report, config.SeverityError) != resultClean {
		t.Error("a warning under an error gate is clean")
	}
	if resultFor(report, config.SeverityWarning) != resultFindings {
		t.Error("a warning at a warning gate trips it")
	}
	if resultFor(nil, config.SeverityNone) != resultError {
		t.Error("no report is an error")
	}
}

func TestFastReviewThatReadEveryFileCanBeClean(t *testing.T) {
	report := &review.Report{FastReview: true, Plan: &bundle.Plan{}}
	if got := resultFor(report, config.SeverityNone); got != resultClean {
		t.Fatalf("fast review result = %q, want clean after reading every changed file", got)
	}
}

func TestFastReviewIgnoresExpectedGeneratedFileSkips(t *testing.T) {
	report := &review.Report{FastReview: true, Plan: &bundle.Plan{
		Skipped: []bundle.Skip{{Path: "generated.go", Reason: bundle.ReasonGenerated}},
	}}
	if got := resultFor(report, config.SeverityNone); got != resultClean {
		t.Fatalf("fast review result = %q, want clean for an expected generated-file skip", got)
	}
}

func TestFastReviewWithSkippedFilesIsNotClean(t *testing.T) {
	report := &review.Report{
		FastReview: true,
		Plan: &bundle.Plan{
			Skipped: []bundle.Skip{{Path: "later.go", Reason: bundle.ReasonFileLimit}},
		},
	}
	if got := resultFor(report, config.SeverityNone); got != resultError {
		t.Fatalf("fast review result = %q, want error when a changed file was omitted", got)
	}
}

// The classification the issue was filed for. A report with findings below the
// gate and a stage that never ran is not clean, whatever fail-on says: the
// question fail-on answers is what to do about the code, and no part of this
// run measured the code.
func TestResultForRefusesToCallADegradedRunClean(t *testing.T) {
	degraded := &review.Report{
		Findings: []review.Finding{{Path: "a.go", Line: 1, Severity: "info", Title: "minor"}},
		Stages:   []review.StageStatus{{Stage: "triage", Reason: "rate-limited"}},
	}
	if got := resultFor(degraded, config.SeverityError); got != resultError {
		t.Errorf("resultFor on a degraded run = %q, want %q", got, resultError)
	}

	// And the control: the same findings with every stage run are clean, so
	// the branch above is answering completeness and not severity.
	clean := &review.Report{Findings: degraded.Findings}
	if got := resultFor(clean, config.SeverityError); got != resultClean {
		t.Errorf("resultFor on a complete run = %q, want %q", got, resultClean)
	}
}

// The exit contract, which is what automation reads. A degraded run exits 2
// rather than 1: exit 1 says the change has problems at or above the gate, and
// a run that never reached the gate has measured nothing to say that about.
func TestExitForSeparatesFindingsFromNotFinishing(t *testing.T) {
	for _, tc := range []struct {
		result actionResult
		want   error
	}{
		{resultClean, nil},
		{resultSkipped, nil},
		{resultFindings, errFindings},
		{resultError, errIncomplete},
	} {
		if got := exitFor(tc.result); !errors.Is(got, tc.want) {
			t.Errorf("exitFor(%q) = %v, want %v", tc.result, got, tc.want)
		}
	}

	// errors.Is(nil, nil) is true, so the table above would pass with every
	// arm returning nil. This is the assertion that makes it a test.
	if exitFor(resultError) == nil {
		t.Error("a degraded run returned no error, so the process would exit 0")
	}
}

func TestActionsExposePracticeViolationsWithoutInlineFindings(t *testing.T) {
	dir := t.TempDir()
	a := actionsEnv{outputs: filepath.Join(dir, "out"), summary: filepath.Join(dir, "summary")}
	report := &review.Report{Practices: &practices.Report{Profile: "engineering", Checks: []practices.Check{{ID: "commits", State: practices.Completed, Findings: []practices.Finding{{Title: "invalid subject", Blocking: true}}}}}}
	a.setOutputs(resultFindings, report)
	a.writeSummary(resultFindings, report, nil, vcs.Ref{}, "")
	output, err := os.ReadFile(a.outputs)
	if err != nil || !strings.Contains(string(output), "practice_findings=1\npractice_blocking=1\n") {
		t.Fatalf("practice gate invisible: %s %v", output, err)
	}
	summary, err := os.ReadFile(a.summary)
	if err != nil || !strings.Contains(string(summary), "invalid subject") || !strings.Contains(string(summary), "policy violation") {
		t.Fatalf("practice violation missing from summary: %s %v", summary, err)
	}
}

// -allow-degraded-triage exists for the run whose review finished and whose
// triage did not (#125). It must stay narrow: a second failed stage, an
// unreviewed file or an engineering report is still an error, and the gate
// still applies to the findings that were published.
func TestAllowDegradedTriageForgivesOnlyAFailedTriageOrCritique(t *testing.T) {
	finding := review.Finding{Path: "a.go", Line: 1, Severity: "info", Title: "minor"}
	triage := review.StageStatus{Stage: "triage", Reason: "rate-limited"}
	critique := review.StageStatus{Stage: "critique", Reason: "no grades"}

	for _, tc := range []struct {
		name   string
		report *review.Report
		gate   config.Severity
		want   actionResult
	}{
		{"triage alone, below the gate", &review.Report{Findings: []review.Finding{finding}, Stages: []review.StageStatus{triage}}, config.SeverityError, resultDegraded},
		{"triage alone, at the gate", &review.Report{Findings: []review.Finding{finding}, Stages: []review.StageStatus{triage}}, config.SeverityInfo, resultFindings},
		{"critique alone, below the gate", &review.Report{Findings: []review.Finding{finding}, Stages: []review.StageStatus{critique}}, config.SeverityError, resultDegraded},
		{"critique alone, at the gate", &review.Report{Findings: []review.Finding{finding}, Stages: []review.StageStatus{critique}}, config.SeverityInfo, resultFindings},
		{"critique and triage", &review.Report{Stages: []review.StageStatus{critique, triage}}, config.SeverityError, resultError},
		{"critique and a file left unreviewed", &review.Report{Incomplete: []string{"b.go"}, Stages: []review.StageStatus{critique}}, config.SeverityError, resultError},
		{"triage and another stage", &review.Report{Stages: []review.StageStatus{triage, {Stage: "style", Reason: "timeout"}}}, config.SeverityError, resultError},
		{"a stage other than triage", &review.Report{Stages: []review.StageStatus{{Stage: "analyzers", Reason: "failed"}}}, config.SeverityError, resultError},
		{"a file left unreviewed", &review.Report{Incomplete: []string{"b.go"}, Stages: []review.StageStatus{triage}}, config.SeverityError, resultError},
		{"fast review that skipped a file", &review.Report{FastReview: true, Plan: &bundle.Plan{Skipped: []bundle.Skip{{Path: "later.go", Reason: bundle.ReasonFileLimit}}}, Stages: []review.StageStatus{triage}}, config.SeverityError, resultError},
		{"no report", nil, config.SeverityError, resultError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := allowDegradedTriage(tc.report, tc.gate); got != tc.want {
				t.Errorf("allowDegradedTriage = %q, want %q", got, tc.want)
			}
		})
	}

	// The reason the new result may exit 0: the findings were published and the
	// output says triage did not run, so nothing downstream reads it as clean.
	if err := exitFor(resultDegraded); err != nil {
		t.Errorf("exitFor(degraded) = %v, want nil", err)
	}
	if resultDegraded == resultClean {
		t.Error("degraded must be a result of its own")
	}
}

func TestOnlyAFindingsResultIsSettledAndOnlyWhenNothingAtTheStopSeverityStands(t *testing.T) {
	known := &review.RoundState{Known: true, Round: 2, StopAt: config.SeverityWarning}
	onlyInfo := &review.Report{Rounds: known, Findings: []review.Finding{{Severity: "info"}}}
	withWarning := &review.Report{Rounds: known, Findings: []review.Finding{{Severity: "warning"}}}

	if got := settle(resultFindings, onlyInfo); got != resultSettled {
		t.Errorf("infos under stop-at warning = %q, want settled", got)
	}
	if got := settle(resultFindings, withWarning); got != resultFindings {
		t.Errorf("a warning under stop-at warning = %q, want findings", got)
	}
	if got := settle(resultError, onlyInfo); got != resultError {
		t.Errorf("a failed run was reclassified as %q; an error must stay an error", got)
	}
	noStop := &review.Report{Rounds: &review.RoundState{Known: true}, Findings: []review.Finding{{Severity: "info"}}}
	if got := settle(resultFindings, noStop); got != resultFindings {
		t.Errorf("no stop severity = %q, want findings", got)
	}
	if got := settle(resultFindings, &review.Report{Findings: []review.Finding{{Severity: "info"}}}); got != resultFindings {
		t.Errorf("no round state = %q, want findings", got)
	}
}

// A limited run read nothing. A workflow checking complete=true and findings=0
// must not read it as a clean review, and the summary must name what is still
// open, since it has no findings table to show it in.
func TestALimitedRunIsNotCompleteAndListsWhatStands(t *testing.T) {
	dir := t.TempDir()
	a := actionsEnv{outputs: filepath.Join(dir, "out"), summary: filepath.Join(dir, "summary")}
	st := &review.RoundState{Known: true, Limit: true, Round: 3, Max: 3,
		Unresolved: []vcs.PriorComment{{Path: "a.go", Line: 7, Severity: "warning", Class: "correctness"}}}
	report := &review.Report{Rounds: st}

	a.setOutputs(resultLimit, report)
	a.writeSummary(resultLimit, report, nil, vcs.Ref{}, roundLimitNote(st))

	out, err := os.ReadFile(a.outputs)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"result=limit\n", "complete=false\n", "round=3\n"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("outputs lack %q:\n%s", want, out)
		}
	}
	summary, err := os.ReadFile(a.summary)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(summary), "`a.go:7` (warning, correctness)") {
		t.Errorf("summary does not list the open thread:\n%s", summary)
	}
}

// A run whose triage failed and was forgiven still has a series to end: with
// stop_at above fail_on, findings between the two settle it, as they would in a
// run whose triage worked.
func TestAForgivenTriageFailureCanStillSettleTheSeries(t *testing.T) {
	triage := review.StageStatus{Stage: "triage", Reason: "rate-limited"}
	report := &review.Report{
		Findings: []review.Finding{{Path: "a.go", Line: 1, Severity: "info", Title: "minor"}},
		Stages:   []review.StageStatus{triage},
		Rounds:   &review.RoundState{Known: true, Round: 2, StopAt: config.SeverityWarning},
	}
	if got := classify(report, config.SeverityInfo, true); got != resultSettled {
		t.Errorf("classify = %q, want settled", got)
	}
	if got := classify(report, config.SeverityInfo, false); got != resultError {
		t.Errorf("without the allowance classify = %q, want error: a failed triage is never settled", got)
	}
}

// A path or a title from the change under review cannot leave its cell of the summary table.
//
// The path is bytes the author chose. A pipe ends a cell, a newline ends the row, and a tag that
// is not inside a code span is live in a comment posted under this tool's name.
func TestAHostilePathCannotSplitARowOfTheStepSummary(t *testing.T) {
	dir := t.TempDir()
	a := actionsEnv{outputs: filepath.Join(dir, "out"), summary: filepath.Join(dir, "summary")}
	report := &review.Report{Findings: []review.Finding{{
		Path: "a|b.go\n| error | x | <img src=x onerror=alert(1)> |", Line: 3, Severity: "error",
		Title: "t | <b>bold</b>\n| injected row",
	}}}
	a.writeSummary(resultFindings, report, nil, vcs.Ref{Owner: "o", Repo: "r", Number: 7}, "")

	out, err := os.ReadFile(a.summary)
	if err != nil {
		t.Fatal(err)
	}
	rows := findingsTableRows(string(out))
	if rows != 3 {
		t.Errorf("the summary findings table has %d rows, want header, rule and one finding:\n%s", rows, out)
	}
	// The path is shown, in a code span, where a tag is text. Outside the span there is none.
	row := ""
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "| 🟠 Error |") {
			row = line
		}
	}
	if !strings.Contains(row, "`a\\|b.go") || !strings.Contains(row, "<img src=x onerror=alert(1)> \\|:3`") {
		t.Errorf("the path is not whole inside one code span:\n%s", row)
	}
	if rest := row[strings.LastIndex(row, "`")+1:]; strings.Contains(rest, "<") {
		t.Errorf("a tag outside the code span is live:\n%s", row)
	}
}

// The same cell with no pull request to link to is a different branch of the code, and a path
// that splits it there splits the table just as well.
func TestAHostilePathCannotSplitAnUnlinkedRowOfTheStepSummary(t *testing.T) {
	dir := t.TempDir()
	a := actionsEnv{outputs: filepath.Join(dir, "out"), summary: filepath.Join(dir, "summary")}
	report := &review.Report{Findings: []review.Finding{{Path: "a|b.go\n| error | x | y |", Line: 3, Severity: "error", Title: "t"}}}
	a.writeSummary(resultFindings, report, nil, vcs.Ref{}, "")

	out, err := os.ReadFile(a.summary)
	if err != nil {
		t.Fatal(err)
	}
	rows := findingsTableRows(string(out))
	if rows != 3 || !strings.Contains(string(out), "`a\\|b.go") {
		t.Errorf("the unlinked row split or lost its path (%d rows):\n%s", rows, out)
	}
}

func TestActionsSummaryIntegratesStickyCommentWithoutDuplicateChrome(t *testing.T) {
	dir := t.TempDir()
	a := actionsEnv{summary: filepath.Join(dir, "summary.md")}
	cfg := config.Defaults()
	cfg.Review.MergeRisk = true

	report := &review.Report{
		Findings: []review.Finding{
			{
				Path: "auth.go", Line: 42, Severity: "error", Class: "security", Category: "auth",
				Title: "Missing CSRF check", Rationale: "POST handler accepts cross-site requests.",
			},
		},
		Counts:     review.Counts{config.SeverityError: 1},
		Plan:       &bundle.Plan{Batches: []bundle.Batch{{Entries: make([]bundle.Entry, 2)}}},
		Incomplete: []string{"slow.go"},
		Stages:     []review.StageStatus{{Stage: "triage", Reason: "timeout"}},
		Linters: []review.LinterStatus{
			{Linter: "golangci-lint", Outcome: review.LinterRan, State: "isolated"},
			{Linter: "ruff", Outcome: review.LinterSkipped, State: "no Python files"},
		},
	}
	rendered := review.Render(report, nil, cfg)
	a.writeSummary(resultFindings, report, &rendered, vcs.Ref{Owner: "acme", Repo: "api", Number: 12}, "Token is read-only; review shown below.")

	raw, err := os.ReadFile(a.summary)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	if got := strings.Count(s, `<h3 align="center">nitpick</h3>`); got != 1 {
		t.Errorf("sticky header count = %d, want 1:\n%s", got, s)
	}
	if strings.Contains(s, "## nitpick") {
		t.Errorf("legacy duplicate heading appeared alongside sticky comment:\n%s", s)
	}
	if strings.Contains(s, vcs.SummaryIndexAnchor) {
		t.Errorf("summary index anchor was left unreplaced:\n%s", s)
	}
	for _, want := range []string{
		"<strong>Job Result:</strong> 🚨 Findings",
		"> [!NOTE]",
		"Token is read-only; review shown below.",
		"### Findings (1)",
		"| 🟠 Error | [`auth.go:42`](https://github.com/acme/api/pull/12/files) | `auth` | Missing CSRF check |",
		"<summary><strong>Finding Details (1)</strong></summary>",
		"### Coverage & Pipeline Warnings",
		"| Stage | `triage` | timeout |",
		"| Unreviewed file | `slow.go` | Batch failed |",
		"<summary><strong>Analyzers (2)</strong></summary>",
		"| `golangci-lint` | ✅ ran | isolated |",
		"| `ruff` | ⏭️ skipped | no Python files |",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("sticky step summary lacks %q:\n%s", want, s)
		}
	}
	if strings.Index(s, "### Findings (1)") > strings.Index(s, vcs.SummaryFooter) {
		t.Errorf("findings section rendered after summary footer:\n%s", s)
	}
}

// findingsTableRows counts consecutive markdown table lines starting from the
// findings table header so a hostile path splitting a finding row still fails.
func findingsTableRows(summary string) int {
	inTable := false
	rows := 0
	for _, line := range strings.Split(summary, "\n") {
		if !inTable {
			if strings.HasPrefix(line, "| Severity | Location |") {
				inTable = true
				rows++
			}
			continue
		}
		if !strings.HasPrefix(line, "|") {
			break
		}
		rows++
	}
	return rows
}
