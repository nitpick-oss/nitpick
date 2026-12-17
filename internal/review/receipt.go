package review

import (
	"fmt"
	"html"
	"sort"
	"strings"

	"github.com/nitpick-oss/nitpick/internal/bundle"
	"github.com/nitpick-oss/nitpick/internal/config"
)

// Receipt is the walkthrough written from facts instead of generated.
//
// The generated one is asked for "a short walkthrough of the change" and the
// triage model has never seen the change, so what it writes is a description of
// the findings presented as a description of the code. Measured, most of the
// content words in it do not appear in the diff it describes.
//
// This says less and cannot be wrong. Every number here is counted from the
// report the run already produced: no model is asked, so there is nothing to
// hallucinate and nothing to guard.
//
// It deliberately does not restate the coverage notices. Those are rendered
// separately and carry the detail: which files were skipped, which analyzers
// did not run, which batches failed. The receipt is the top line a reader sees
// before deciding whether to open any of it.
func receipt(report *Report) string {
	if report == nil {
		return ""
	}

	var parts []string

	reviewed, changed := reviewedCounts(report)
	if changed == 0 {
		return ""
	}

	routine, unread := classifySkips(report)
	incomplete := len(report.Incomplete)
	partial := unread > 0 || incomplete > 0 || len(report.Stages) > 0 || (reviewed < changed && routine == 0)
	foldedRoutine := false

	switch n := len(report.Findings); {
	case n > 0:
		if reviewed == changed {
			parts = append(parts, fmt.Sprintf("Reviewed %s — found %s (%s).", plural(reviewed, "file"), plural(n, "issue"), report.Counts))
		} else {
			parts = append(parts, fmt.Sprintf("Reviewed %d of %s — found %s (%s).", reviewed, plural(changed, "file"), plural(n, "issue"), report.Counts))
		}
	case reviewed == 0:
		parts = append(parts, fmt.Sprintf("0 of %s reviewed.", plural(changed, "file")))
	case !partial && report.FastReview:
		parts = append(parts, fmt.Sprintf("Reviewed %s — no issues found in the fast pass.", plural(reviewed, "file")))
	case !partial && reviewed == changed && reviewed == 1:
		parts = append(parts, "1 file passed review.")
	case !partial && reviewed == changed:
		parts = append(parts, fmt.Sprintf("All %d files passed review.", reviewed))
	case !partial:
		parts = append(parts, fmt.Sprintf("%s passed review (%s skipped with nothing to review).", plural(reviewed, "file"), plural(routine, "file")))
		foldedRoutine = true
	case reviewed == changed:
		parts = append(parts, fmt.Sprintf("Reviewed %s — no issues found, though the review was incomplete.", plural(reviewed, "file")))
	default:
		parts = append(parts, fmt.Sprintf("Reviewed %d of %s — no issues found in what was reviewed.", reviewed, plural(changed, "file")))
	}

	if !foldedRoutine && (routine > 0 || unread > 0) {
		var notes []string
		if routine > 0 {
			notes = append(notes, fmt.Sprintf("%s had nothing to review", plural(routine, "file")))
		}
		if unread > 0 {
			notes = append(notes, fmt.Sprintf("%s could not be read", plural(unread, "file")))
		}
		parts = append(parts, capitalize(strings.Join(notes, ", "))+".")
	}

	if analyzers := ranAnalyzers(report); len(analyzers) > 0 {
		parts = append(parts, fmt.Sprintf("Checked with %s.", strings.Join(analyzers, ", ")))
	}

	// Files only. A failed stage is reported by stageNotice, which renders
	// whether or not the walkthrough does, and saying it in both put the
	// sentence on the page twice.
	if incomplete > 0 {
		parts = append(parts, fmt.Sprintf("%s could not be reviewed.", plural(incomplete, "file")))
	}

	return strings.Join(parts, " ") + "\n"
}

// summaryHero renders the centered verdict headline, optional clean/incomplete
// badge image, and compact at-a-glance scorecard table for receipt summaries.
// Counts and analyzer names live once in the scorecard table rather than being
// repeated in the headline above it.
func summaryHero(report *Report, cfg *config.Config) string {
	reviewed, changed := reviewedCounts(report)
	if changed == 0 {
		return ""
	}
	emoji := cfg == nil || cfg.Persona.EmojiEnabled()
	imagesBase := ""
	mergeRisk := false
	if cfg != nil {
		mergeRisk = cfg.Review.MergeRisk && hasRiskEvidence(report)
		if cfg.Review.Images {
			imagesBase = strings.TrimRight(strings.TrimSpace(cfg.Review.EffectiveImagesURL()), "/")
		}
	}

	routine, unread := classifySkips(report)
	incomplete := len(report.Incomplete)
	partial := unread > 0 || incomplete > 0 || len(report.Stages) > 0 || (reviewed < changed && routine == 0)

	var b strings.Builder
	b.WriteString("<div align=\"center\">\n\n")

	// When images are enabled and no Merge Risk gauge card is rendered below,
	// pair clean and incomplete outcomes with their matching SVG status badges.
	if imagesBase != "" && !mergeRisk {
		switch {
		case len(report.Findings) == 0 && !partial && !report.FastReview && reviewed > 0:
			fmt.Fprintf(&b, "<img src=\"%s/clean.svg\" alt=\"Passed review\" width=\"44\">\n\n", html.EscapeString(imagesBase))
		case !report.Complete() || len(report.Stages) > 0:
			fmt.Fprintf(&b, "<img src=\"%s/incomplete.svg\" alt=\"Incomplete review\" width=\"44\">\n\n", html.EscapeString(imagesBase))
		}
	}

	headline, note := heroHeadline(report, reviewed, changed, routine, unread, incomplete, partial, emoji)
	fmt.Fprintf(&b, "**%s**\n\n", headline)
	if note != "" {
		fmt.Fprintf(&b, "%s\n\n", note)
	}

	status := scorecardStatus(report, partial, reviewed, emoji)
	filesCell := fmt.Sprintf("`%d / %d`", reviewed, changed)
	findingsCell := "None"
	if len(report.Findings) > 0 {
		findingsCell = report.Counts.String()
	}
	analyzers := ranAnalyzers(report)
	analyzersCell := "—"
	if len(analyzers) > 0 {
		quoted := make([]string, len(analyzers))
		for i, a := range analyzers {
			quoted[i] = "`" + a + "`"
		}
		analyzersCell = strings.Join(quoted, ", ")
	}

	b.WriteString("| Status | Files | Findings | Analyzers |\n")
	b.WriteString("| :---: | :---: | :---: | :---: |\n")
	fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", status, filesCell, findingsCell, analyzersCell)
	b.WriteString("\n</div>\n")
	return b.String()
}

func heroHeadline(report *Report, reviewed, changed, routine, unread, incomplete int, partial, emoji bool) (headline, note string) {
	foldedRoutine := false
	switch n := len(report.Findings); {
	case n > 0 && reviewed == changed:
		headline = fmt.Sprintf("Found %s across %s.", plural(n, "issue"), plural(reviewed, "file"))
	case n > 0:
		headline = fmt.Sprintf("Found %s in %d of %s.", plural(n, "issue"), reviewed, plural(changed, "file"))
	case reviewed == 0:
		headline = fmt.Sprintf("0 of %s reviewed.", plural(changed, "file"))
	case !partial && report.FastReview:
		headline = fmt.Sprintf("Reviewed %s — no issues found in the fast pass.", plural(reviewed, "file"))
	case !partial && reviewed == changed && reviewed == 1:
		headline = "1 file passed review."
		if emoji {
			headline = "✅ " + headline
		}
	case !partial && reviewed == changed:
		headline = fmt.Sprintf("All %d files passed review.", reviewed)
		if emoji {
			headline = "✅ " + headline
		}
	case !partial:
		headline = fmt.Sprintf("%s passed review (%s skipped with nothing to review).", plural(reviewed, "file"), plural(routine, "file"))
		if emoji {
			headline = "✅ " + headline
		}
		foldedRoutine = true
	case reviewed == changed:
		headline = fmt.Sprintf("Reviewed %s — no issues found, though the review was incomplete.", plural(reviewed, "file"))
	default:
		headline = fmt.Sprintf("Reviewed %d of %s — no issues found in what was reviewed.", reviewed, plural(changed, "file"))
	}

	var notes []string
	if !foldedRoutine {
		if routine > 0 {
			notes = append(notes, fmt.Sprintf("%s had nothing to review", plural(routine, "file")))
		}
		if unread > 0 {
			notes = append(notes, fmt.Sprintf("%s could not be read", plural(unread, "file")))
		}
	}
	if incomplete > 0 {
		notes = append(notes, fmt.Sprintf("%s could not be reviewed", plural(incomplete, "file")))
	}
	if len(notes) > 0 {
		note = capitalize(strings.Join(notes, ", ")) + "."
	}
	return headline, note
}

func reviewedCounts(report *Report) (reviewed, changed int) {
	if report == nil {
		return 0, 0
	}
	changed = len(report.Files)
	if report.Plan != nil {
		plan := *report.Plan
		if report.DesignExecution != nil {
			plan.Batches = nil
			for _, batch := range report.Plan.Batches {
				if batch.DesignAssessed(report.AssessedDesignTasks) {
					plan.Batches = append(plan.Batches, batch)
				}
			}
		}
		reviewed = plan.Files()
	}
	return reviewed, changed
}

func scorecardStatus(report *Report, partial bool, reviewed int, emoji bool) string {
	if n := len(report.Findings); n > 0 {
		highest := report.Findings[0].Sev()
		for _, f := range report.Findings[1:] {
			if f.Sev().Rank() > highest.Rank() {
				highest = f.Sev()
			}
		}
		if emoji {
			if mark, ok := severityMarks[highest]; ok {
				return fmt.Sprintf("%s %s", mark, plural(n, "issue"))
			}
		}
		return plural(n, "issue")
	}
	switch {
	case reviewed == 0 || partial:
		if emoji {
			return "⚠️ Incomplete"
		}
		return "Incomplete"
	case report.FastReview:
		if emoji {
			return "⚡ Fast pass"
		}
		return "Fast pass"
	default:
		if emoji {
			return "✅ Passed"
		}
		return "Passed"
	}
}

// ranAnalyzers names the analyzers that produced a result, in name order so two
// runs over the same change print the same line.
func ranAnalyzers(report *Report) []string {
	var out []string
	for _, s := range report.Linters {
		if s.Outcome == LinterRan {
			out = append(out, s.Linter)
		}
	}
	sort.Strings(out)
	return out
}

// plural writes "1 file" and "3 files".
func plural(n int, noun string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", noun)
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// stageSentence says what a failed stage cost the reader, in that stage's own
// terms. A stage nobody has written a sentence for still gets one, because a
// stage that fails silently is the defect this whole path exists to close.
func stageSentence(st StageStatus) string {
	switch st.Stage {
	case "triage":
		return fmt.Sprintf("Triage failed (%s), so these findings were not "+
			"deduplicated, ranked or summarized.", st.Reason)
	case "style":
		return fmt.Sprintf("The style pass failed (%s), so style findings are missing.", st.Reason)
	case "deep-review":
		return fmt.Sprintf("Some batches were reviewed in one call without tools (%s), not by the deep-review agents.", st.Reason)
	default:
		if strings.HasPrefix(st.Stage, "deep-review ") {
			return fmt.Sprintf("The %s failed (%s), so its findings from the affected batches are missing.", st.Stage, st.Reason)
		}
		return fmt.Sprintf("The %s stage failed (%s).", st.Stage, st.Reason)
	}
}

// unreadable names the skip reasons that mean the reviewer wanted the file and
// did not get it, or a limit cut it off. Everything else is routine: a
// deletion, a binary, a generated file or an
// ignored path carries nothing a comment could attach to, and reporting the
// two together makes a clean review look partial. The reasons are prefixes,
// since the planner appends a size or budget figure to several and an
// exact-match table reclassifies each of those as routine.
var unreadable = []string{
	bundle.ReasonUnavailable,
	bundle.ReasonTooLarge,
	bundle.ReasonOverBudget,
	bundle.ReasonFileLimit,
	"over the review.budget.max_spend ceiling",
}

// classifySkips splits the planner's skips into the two kinds.
func classifySkips(report *Report) (routine, unread int) {
	if report.Plan == nil || report.DesignExecution != nil {
		return 0, 0
	}
	for _, s := range report.Plan.Skipped {
		hole := false
		for _, prefix := range unreadable {
			if strings.HasPrefix(s.Reason, prefix) {
				hole = true
				break
			}
		}
		if hole {
			unread++
			continue
		}
		routine++
	}
	return routine, unread
}

// capitalize upper-cases the first letter, since these notes are sentences.
func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// Escalation records that a fallback model reviewed a batch the primary could
// not, so a reader can tell which findings came from which model.
//
// Named rather than logged alone: a weaker model's findings sitting beside a
// stronger one's with nothing to separate them is the kind of silence this
// package reports everywhere else.
type Escalation struct {
	// Files are the batch's paths, From the model that could not answer, and
	// To the one that did.
	Files    []string
	From, To string
}

// EscalationNotice says which batches a fallback model reviewed, and returns
// "" when none did.
func EscalationNotice(report *Report) string {
	if report == nil || len(report.Escalated) == 0 {
		return ""
	}

	byModel := map[string]int{}
	files := 0
	for _, e := range report.Escalated {
		byModel[e.From+" to "+e.To]++
		files += len(e.Files)
	}

	pairs := make([]string, 0, len(byModel))
	for pair, n := range byModel {
		pairs = append(pairs, fmt.Sprintf("%d batch(es) %s", n, pair))
	}
	sort.Strings(pairs)
	if rest := len(pairs) - maxNoticeItems/2; rest > 0 {
		pairs = append(pairs[:maxNoticeItems/2], moreItems(rest, "pair(s) of models"))
	}
	for i, pair := range pairs {
		pairs[i] = clipText(oneLine(pair), 2*maxNoticeText)
	}

	return fmt.Sprintf("\n%d file(s) were reviewed by a fallback model after the primary could not answer: %s.\n",
		files, strings.Join(pairs, "; "))
}
