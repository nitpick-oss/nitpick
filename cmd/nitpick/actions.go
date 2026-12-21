package main

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/md"
	"github.com/nitpick-oss/nitpick/internal/review"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

// GitHub Actions integration.
//
// Inside a job the run has two more places to report than a terminal: the
// step's outputs, which a later step reads, and the job summary, which a
// person reads without opening the log. Both are files named by the
// environment, and both are written by the CLI itself rather than scraped
// from its output by the Action's shell, which is how the `findings` output
// spent a release reading zero, because the line it grepped for was on
// stderr and the grep read stdout.
//
// Nothing here changes behaviour outside Actions: with neither variable set,
// every function is a no-op.

// actionResult is the value of the `result` output.
type actionResult string

const (
	resultClean    actionResult = "clean"    // no findings at or above the gate
	resultFindings actionResult = "findings" // the gate was tripped
	resultSkipped  actionResult = "skipped"  // nothing was reviewed on purpose (a draft)
	resultDegraded actionResult = "degraded" // findings published, triage did not run, and the caller allowed that
	resultError    actionResult = "error"    // the review could not run
	resultSettled  actionResult = "settled"  // findings remain, all below review.stop_at
	resultLimit    actionResult = "limit"    // review.max_rounds reached; no model was called
)

// allowDegradedTriage reclassifies the failure a caller can choose to live
// with. It applies only when triage, or the critique, is the sole stage that
// failed and no file went unreviewed: the findings are real and merely unranked
// or unfiltered, and the result says so ("degraded") instead of calling the
// run clean. Any other
// failed stage, or an engineering report that owns its own completeness, stays
// an error.
func allowDegradedTriage(report *review.Report, gate config.Severity) actionResult {
	if report == nil || report.Practices != nil || !report.Complete() {
		return resultError
	}
	// A bounded fast review that left a changed file unread is an error on its
	// own account; forgiving triage must not launder it.
	if report.FastReview && fastReviewSkippedFiles(report) {
		return resultError
	}
	if len(report.Stages) != 1 || !degradable(report.Stages[0].Stage) {
		return resultError
	}
	if report.Failed(gate) {
		return resultFindings
	}
	return resultDegraded
}

// degradable names the stages whose failure leaves real findings that are only
// less refined: triage ranks them and the critique filters them.
func degradable(stage string) bool { return stage == "triage" || stage == "critique" }

// actionsEnv reads the two files, when Actions provides them.
type actionsEnv struct {
	outputs string // $GITHUB_OUTPUT
	summary string // $GITHUB_STEP_SUMMARY
}

func actionsFromEnv() actionsEnv {
	return actionsEnv{outputs: os.Getenv("GITHUB_OUTPUT"), summary: os.Getenv("GITHUB_STEP_SUMMARY")}
}

func (a actionsEnv) active() bool { return a.outputs != "" || a.summary != "" }

// appendFile appends to one of the files, tolerating its absence: a missing
// summary file is a log line, not a failed review.
func appendFile(path, content string) {
	if path == "" || content == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		fmt.Fprintf(os.Stderr, "could not write %s: %v\n", path, err)
		return
	}
	defer func() { _ = f.Close() }()
	if _, err := f.WriteString(content); err != nil {
		// A short write leaves a truncated outputs or summary file that a
		// later step reads as missing keys; said on stderr, not swallowed.
		fmt.Fprintf(os.Stderr, "could not write %s: %v\n", path, err)
	}
}

// setOutputs records the run's outputs. Every count is written, including
// zeros, so a workflow expression never reads an unset output as empty.
func (a actionsEnv) setOutputs(result actionResult, report *review.Report) {
	if a.outputs == "" {
		return
	}
	var b strings.Builder
	fmt.Fprintf(&b, "result=%s\n", result)

	var counts review.Counts
	files, withheld := 0, 0
	if report != nil {
		counts = report.Counts
		if report.Plan != nil {
			files = report.Plan.Files()
		}
		withheld = len(report.AlreadyReported)
	}
	total := 0
	for _, s := range severityOrder {
		n := counts[s]
		total += n
		fmt.Fprintf(&b, "%s=%d\n", s, n)
	}
	fmt.Fprintf(&b, "findings=%d\n", total)
	fmt.Fprintf(&b, "files=%d\n", files)
	fmt.Fprintf(&b, "withheld=%d\n", withheld)
	practiceFindings, practiceBlocking := 0, 0
	if report != nil && report.Practices != nil {
		for _, check := range report.Practices.Checks {
			for _, finding := range check.Findings {
				practiceFindings++
				if finding.Blocking && finding.Exception == "" && finding.Uncertainty == "" {
					practiceBlocking++
				}
			}
		}
	}
	fmt.Fprintf(&b, "practice_findings=%d\npractice_blocking=%d\n", practiceFindings, practiceBlocking)

	// A workflow that only reads result= sees "error" and stops, which is the
	// point. One that wants to act on the difference between a reviewer that
	// could not start and a reviewer whose triage died gets these two: a run
	// with findings and complete=false published real findings that nothing
	// ranked. A nil report has neither, and reports itself incomplete.
	complete, stages := false, ""
	if report != nil {
		// A limited run read nothing, which is not a finished review however
		// empty its report looks.
		complete = report.PipelineComplete() && result != resultLimit && result != resultError
		stages = strings.Join(report.FailedStages(), ",")
	}
	if report != nil && report.Rounds != nil {
		fmt.Fprintf(&b, "round=%d\n", report.Rounds.Round)
	}
	if report != nil && result != resultSkipped {
		risk := review.AssessMergeRisk(report)
		fmt.Fprintf(&b, "merge_risk_score=%d\nmerge_risk_level=%s\n", risk.Score, risk.Level)
	} else {
		b.WriteString("merge_risk_score=\nmerge_risk_level=unknown\n")
	}
	fmt.Fprintf(&b, "complete=%t\n", complete)
	fmt.Fprintf(&b, "failed_stages=%s\n", stages)
	appendFile(a.outputs, b.String())
}

var severityOrder = []config.Severity{
	config.SeverityCritical, config.SeverityError, config.SeverityWarning, config.SeverityInfo, config.SeverityNit,
}

// writeSummary appends a structured review summary to the GitHub Actions job
// summary, matching the PR sticky comment's centered scorecard, Merge Risk
// card, severity-badged findings table, and collapsible sections. When the
// caller passes a rendered sticky comment, findings are spliced into its index
// anchor so nothing is duplicated and nothing dangles below the footer.
func (a actionsEnv) writeSummary(result actionResult, report *review.Report, rendered *vcs.Review, ref vcs.Ref, note string) {
	if a.summary == "" {
		return
	}
	if rendered != nil && isStickySummary(rendered.Summary) {
		appendFile(a.summary, renderStickyStepSummary(result, report, rendered.Summary, ref, note))
		return
	}
	appendFile(a.summary, renderStandaloneStepSummary(result, report, rendered, ref, note))
}

func isStickySummary(summary string) bool {
	trimmed := strings.TrimSpace(summary)
	return strings.HasPrefix(trimmed, `<h3 align="center">nitpick</h3>`) ||
		strings.Contains(trimmed, `banner.svg" alt="nitpick"`) ||
		strings.Contains(trimmed, vcs.SummaryIndexAnchor)
}

func renderStickyStepSummary(result actionResult, report *review.Report, sticky string, ref vcs.Ref, note string) string {
	body := strings.TrimSpace(sticky)
	hasFooter := strings.HasSuffix(body, vcs.SummaryFooter)
	if hasFooter {
		body = strings.TrimSpace(strings.TrimSuffix(body, vcs.SummaryFooter))
	}

	// Place the Actions job result badge and optional alert callout directly
	// beneath the sticky comment's top header.
	var top strings.Builder
	fmt.Fprintf(&top, "<div align=\"center\"><strong>Job Result:</strong> %s</div>\n\n", actionResultBadge(result))
	if note != "" {
		top.WriteString(renderActionNoteAlert(result, note))
	}
	body = insertAfterStickyHeader(body, top.String())

	if report != nil && result != resultSkipped && !strings.Contains(body, "**Merge Risk Score:**") {
		risk := review.AssessMergeRisk(report)
		riskBlock := review.RenderMergeRiskMarkdown(risk, config.Defaults().Review.EffectiveImagesURL(), ref, true)
		if strings.Contains(body, vcs.SummaryIndexAnchor) {
			body = strings.Replace(body, vcs.SummaryIndexAnchor, riskBlock+"\n"+vcs.SummaryIndexAnchor, 1)
		} else {
			body += "\n\n" + riskBlock
		}
	}

	findingsBlock := ""
	if report != nil && len(report.Findings) > 0 {
		findingsBlock = renderActionFindingsSection(report.Findings, ref)
	}
	if strings.Contains(body, vcs.SummaryIndexAnchor) {
		body = strings.Replace(body, vcs.SummaryIndexAnchor, strings.TrimSpace(findingsBlock), 1)
	} else if findingsBlock != "" {
		body += "\n\n" + strings.TrimSpace(findingsBlock)
	}

	var extra strings.Builder
	if report != nil {
		if report.Practices != nil && !strings.Contains(body, report.Practices.Text()) {
			extra.WriteString(renderActionPracticesSection(report.Practices.Text()))
		}
		if len(report.AlreadyReported) > 0 {
			extra.WriteString(renderActionAlreadyReportedSection(report.AlreadyReported, ref))
		}
		if len(report.Incomplete) > 0 || len(report.Stages) > 0 {
			extra.WriteString(renderActionCoverageSection(report.Incomplete, report.Stages))
		}
		if len(report.Linters) > 0 {
			extra.WriteString(renderActionAnalyzersSection(report.Linters))
		}
	}
	if extra.Len() > 0 {
		body += "\n\n" + strings.TrimSpace(extra.String())
	}
	if hasFooter {
		body += "\n\n" + vcs.SummaryFooter
	}
	return body + "\n"
}

func insertAfterStickyHeader(body, insert string) string {
	if strings.TrimSpace(insert) == "" {
		return body
	}
	if idx := strings.Index(body, "\n\n"); idx >= 0 {
		head := body[:idx]
		if strings.Contains(head, "nitpick") {
			return head + "\n\n" + insert + strings.TrimLeft(body[idx+2:], "\n")
		}
	}
	return insert + body
}

func renderStandaloneStepSummary(result actionResult, report *review.Report, rendered *vcs.Review, ref vcs.Ref, note string) string {
	var b strings.Builder
	b.WriteString("<h3 align=\"center\">nitpick</h3>\n\n")

	if report == nil {
		b.WriteString("<div align=\"center\">\n\n")
		b.WriteString("| Result |\n| :---: |\n")
		fmt.Fprintf(&b, "| %s |\n\n</div>\n\n", actionResultBadge(result))
		if note != "" {
			b.WriteString(renderActionNoteAlert(result, note))
		}
		return b.String()
	}

	b.WriteString(renderActionScorecard(result, report))
	if note != "" {
		b.WriteString(renderActionNoteAlert(result, note))
	}

	if result != resultSkipped && (rendered == nil || !strings.Contains(rendered.Summary, "**Merge Risk Score:**")) {
		risk := review.AssessMergeRisk(report)
		b.WriteString(review.RenderMergeRiskMarkdown(risk, config.Defaults().Review.EffectiveImagesURL(), ref, true))
		b.WriteString("\n")
	}

	if rendered != nil && strings.TrimSpace(rendered.Summary) != "" {
		b.WriteString("### Summary\n\n")
		b.WriteString(strings.TrimSpace(rendered.Summary))
		b.WriteString("\n\n")
	}

	if len(report.Findings) > 0 {
		b.WriteString(renderActionFindingsSection(report.Findings, ref))
	}

	if report.Practices != nil && (rendered == nil || !strings.Contains(rendered.Summary, report.Practices.Text())) {
		b.WriteString(renderActionPracticesSection(report.Practices.Text()))
	}

	if len(report.AlreadyReported) > 0 {
		b.WriteString(renderActionAlreadyReportedSection(report.AlreadyReported, ref))
	}

	if len(report.Incomplete) > 0 || len(report.Stages) > 0 {
		b.WriteString(renderActionCoverageSection(report.Incomplete, report.Stages))
	}

	if len(report.Linters) > 0 {
		b.WriteString(renderActionAnalyzersSection(report.Linters))
	}

	return b.String()
}

func renderActionScorecard(result actionResult, report *review.Report) string {
	reviewed := 0
	if report.Plan != nil {
		reviewed = report.Plan.Files()
	}
	changed := len(report.Files)
	filesCell := fmt.Sprintf("`%d`", reviewed)
	if changed > 0 && changed != reviewed {
		filesCell = fmt.Sprintf("`%d / %d`", reviewed, changed)
	}

	findingsCell := "None"
	if s := report.Counts.String(); s != "" {
		findingsCell = s
	}
	if n := len(report.AlreadyReported); n > 0 {
		findingsCell = fmt.Sprintf("%s (+%d prior)", findingsCell, n)
	}

	riskCell := "—"
	if result != resultSkipped {
		risk := review.AssessMergeRisk(report)
		riskCell = fmt.Sprintf("`%d / 100` (%s)", risk.Score, risk.Level.Label())
	}

	analyzersCell := "—"
	var ran []string
	for _, s := range report.Linters {
		if s.Outcome == review.LinterRan {
			ran = append(ran, md.CodeCell(s.Linter))
		}
	}
	if len(ran) > 0 {
		analyzersCell = strings.Join(ran, ", ")
	}

	var b strings.Builder
	b.WriteString("<div align=\"center\">\n\n")
	b.WriteString("| Result | Files | Findings | Merge Risk | Analyzers |\n")
	b.WriteString("| :---: | :---: | :---: | :---: | :---: |\n")
	fmt.Fprintf(&b, "| %s | %s | %s | %s | %s |\n",
		actionResultBadge(result), filesCell, findingsCell, riskCell, analyzersCell)
	b.WriteString("\n</div>\n\n")
	return b.String()
}

func actionResultBadge(result actionResult) string {
	switch result {
	case resultClean:
		return "✅ Clean"
	case resultFindings:
		return "🚨 Findings"
	case resultDegraded:
		return "⚠️ Degraded"
	case resultError:
		return "❌ Error"
	case resultSkipped:
		return "⏭️ Skipped"
	case resultSettled:
		return "✅ Settled"
	case resultLimit:
		return "⏸️ Round limit"
	default:
		return string(result)
	}
}

func actionSeverityBadge(s config.Severity) string {
	switch s {
	case config.SeverityCritical:
		return "🔴 Critical"
	case config.SeverityError:
		return "🟠 Error"
	case config.SeverityWarning:
		return "🟡 Warning"
	case config.SeverityInfo:
		return "🔵 Info"
	case config.SeverityNit:
		return "⚪ Nit"
	default:
		return string(s)
	}
}

func renderActionNoteAlert(result actionResult, note string) string {
	kind := "NOTE"
	if result == resultError || result == resultDegraded || result == resultLimit {
		kind = "WARNING"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "> [!%s]\n", kind)
	for _, line := range strings.Split(strings.TrimSpace(note), "\n") {
		if strings.TrimSpace(line) == "" {
			b.WriteString(">\n")
		} else {
			fmt.Fprintf(&b, "> %s\n", line)
		}
	}
	b.WriteString("\n")
	return b.String()
}

func renderActionLocationCell(path string, line int, ref vcs.Ref) string {
	loc := path
	if line > 0 {
		loc = fmt.Sprintf("%s:%d", path, line)
	}
	where := md.CodeCell(loc)
	if where == "" {
		return "—"
	}
	if ref.Owner != "" && ref.Number > 0 {
		return fmt.Sprintf("[%s](https://github.com/%s/%s/pull/%d/files)", where, ref.Owner, ref.Repo, ref.Number)
	}
	return where
}

func renderActionFindingsSection(in []review.Finding, ref vcs.Ref) string {
	findings := append([]review.Finding(nil), in...)
	sort.SliceStable(findings, func(i, j int) bool { return findings[i].Sev().Rank() > findings[j].Sev().Rank() })

	var b strings.Builder
	fmt.Fprintf(&b, "### Findings (%d)\n\n", len(findings))
	b.WriteString("| Severity | Location | Category | Finding |\n")
	b.WriteString("| :--- | :--- | :--- | :--- |\n")
	hasRationales := false
	for _, f := range findings {
		cat := strings.TrimSpace(f.Category)
		if cat == "" {
			cat = strings.TrimSpace(f.Class)
		}
		catCell := "—"
		if cat != "" {
			catCell = md.CodeCell(cat)
		}
		if strings.TrimSpace(f.Rationale) != "" {
			hasRationales = true
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s |\n",
			actionSeverityBadge(f.Sev()),
			renderActionLocationCell(f.Path, f.Line, ref),
			catCell,
			md.Literal(f.Title))
	}
	b.WriteString("\n")

	if hasRationales {
		fmt.Fprintf(&b, "<details>\n<summary><strong>Finding Details (%d)</strong></summary>\n\n", len(findings))
		for _, f := range findings {
			fmt.Fprintf(&b, "- **%s** · %s — **%s**",
				actionSeverityBadge(f.Sev()),
				renderActionLocationCell(f.Path, f.Line, ref),
				md.Literal(f.Title))
			if r := strings.TrimSpace(f.Rationale); r != "" {
				fmt.Fprintf(&b, "\n  %s", md.Literal(r))
			}
			b.WriteString("\n")
		}
		b.WriteString("\n</details>\n\n")
	}
	return b.String()
}

func renderActionPracticesSection(text string) string {
	var b strings.Builder
	b.WriteString("### Engineering Practices\n\n")
	b.WriteString(strings.TrimSpace(text))
	b.WriteString("\n\n")
	return b.String()
}

func renderActionAlreadyReportedSection(prior []review.Finding, ref vcs.Ref) string {
	noun := "findings"
	if len(prior) == 1 {
		noun = "finding"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "<details>\n<summary><strong>Already Reported (%d)</strong> — skipped %d %s already posted in an earlier review</summary>\n\n", len(prior), len(prior), noun)
	b.WriteString("| Severity | Location | Finding |\n")
	b.WriteString("| :--- | :--- | :--- |\n")
	for _, f := range prior {
		title := md.Literal(f.Title)
		if title == "" {
			title = "—"
		}
		sev := actionSeverityBadge(f.Sev())
		if f.Severity == "" {
			sev = "—"
		}
		fmt.Fprintf(&b, "| %s | %s | %s |\n", sev, renderActionLocationCell(f.Path, f.Line, ref), title)
	}
	b.WriteString("\n</details>\n\n")
	return b.String()
}

func renderActionCoverageSection(incomplete []string, stages []review.StageStatus) string {
	var b strings.Builder
	b.WriteString("### Coverage & Pipeline Warnings\n\n")
	b.WriteString("> [!WARNING]\n")
	b.WriteString("> Some parts of this review did not complete.\n\n")
	b.WriteString("| Type | Target | Detail |\n")
	b.WriteString("| :--- | :--- | :--- |\n")
	for _, st := range stages {
		fmt.Fprintf(&b, "| Stage | %s | %s |\n", md.CodeCell(st.Stage), md.Literal(st.Reason))
	}
	for _, path := range incomplete {
		fmt.Fprintf(&b, "| Unreviewed file | %s | Batch failed |\n", md.CodeCell(path))
	}
	b.WriteString("\n")
	return b.String()
}

func renderActionAnalyzersSection(linters []review.LinterStatus) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<details>\n<summary><strong>Analyzers (%d)</strong></summary>\n\n", len(linters))
	b.WriteString("| Analyzer | Outcome | Configuration / State |\n")
	b.WriteString("| :--- | :---: | :--- |\n")
	for _, s := range linters {
		outcome := string(s.Outcome)
		switch s.Outcome {
		case review.LinterRan:
			outcome = "✅ ran"
		case review.LinterSkipped:
			outcome = "⏭️ skipped"
		default:
			if outcome != "" {
				outcome = "⚠️ " + md.Literal(outcome)
			}
		}
		fmt.Fprintf(&b, "| %s | %s | %s |\n", md.CodeCell(s.Linter), outcome, md.Literal(s.State))
	}
	b.WriteString("\n</details>\n\n")
	return b.String()
}

// fastReviewSkippedFiles reports whether the bounded plan left a changed file
// unread. Ordinary planner exclusions cannot name reviewable change coverage.
func fastReviewSkippedFiles(report *review.Report) bool {
	if report == nil || report.Plan == nil {
		return false
	}
	for _, skip := range report.Plan.Skipped {
		if !skip.Ordinary() {
			return true
		}
	}
	return false
}

// resultFor classifies a finished review the way the Action's outputs do.
//
// Completeness is asked before severity, and it is not subject to fail-on. A
// repository that has opted out of blocking on findings has said what it wants
// done about the code, not that it would rather not hear its reviewer broke;
// answering "clean" for a run whose triage never happened is the one output
// this tool must never produce.
func resultFor(report *review.Report, gate config.Severity) actionResult {
	if report == nil {
		return resultError
	}
	if !report.PipelineComplete() {
		return resultError
	}
	// A bounded fast review is clean only when it read every changed file. It
	// is never reusable as a full-review baseline, but that must not turn a
	// complete fast pass into an Action error.
	if report.FastReview && fastReviewSkippedFiles(report) {
		return resultError
	}
	if report.Practices != nil && report.Practices.ExitCode() == 1 {
		return resultFindings
	}
	if report.Failed(gate) {
		return resultFindings
	}
	for _, findings := range [][]review.Finding{report.Findings, report.AlreadyReported} {
		for _, finding := range findings {
			if finding.Sev().AtLeast(gate) {
				return resultFindings
			}
		}
	}
	return resultClean
}

// classify gives a finished review its result: the gate's answer, a failed
// triage forgiven when the caller allowed it, and only then settled, so the
// forgiven run is judged by the stop severity like a complete one.
func classify(report *review.Report, gate config.Severity, allowDegraded bool) actionResult {
	result := resultFor(report, gate)
	if result == resultError && allowDegraded {
		result = allowDegradedTriage(report, gate)
	}
	return settle(result, report)
}

// settle turns a findings result into settled when everything left sits below
// the stop severity the engine resolved. Only findings convert: an error stays
// an error however few findings the broken run produced, and Settled itself
// refuses while a practices report has a blocking violation.
func settle(result actionResult, report *review.Report) actionResult {
	if result == resultFindings && report.Rounds != nil && report.Settled(report.Rounds.StopAt) {
		return resultSettled
	}
	return result
}
