package review

import (
	"fmt"
	"html"
	"sort"
	"strings"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/diff"
	"github.com/nitpick-oss/nitpick/internal/md"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

// RiskLevel classifies the assessed merge risk of a reviewed pull request.
type RiskLevel string

const (
	// RiskLow means no major defects were found and review coverage completed.
	RiskLow RiskLevel = "low"
	// RiskModerate means warnings or moderate blast radius warrant careful review.
	RiskModerate RiskLevel = "moderate"
	// RiskHigh means serious defects or policy blockers should be resolved before merge.
	RiskHigh RiskLevel = "high"
	// RiskCritical means critical defects, severe security risks, or compounded blockers are present.
	RiskCritical RiskLevel = "critical"
	// RiskIncomplete means the review could not complete full coverage, so risk cannot be cleared.
	RiskIncomplete RiskLevel = "incomplete"
)

// Label returns the human-readable title for the risk level.
func (l RiskLevel) Label() string {
	switch l {
	case RiskLow:
		return "Low Risk"
	case RiskModerate:
		return "Moderate Risk"
	case RiskHigh:
		return "High Risk"
	case RiskCritical:
		return "Critical Risk"
	default:
		return "Incomplete Coverage"
	}
}

// RiskFactor explains one concrete contributor to a pull request's merge risk score.
type RiskFactor struct {
	Category string `json:"category"`
	Points   int    `json:"points"`
	Detail   string `json:"detail"`
}

// MergeRisk is the deterministic merge risk assessment computed from a finished
// review report. Every point is attributable to a named factor so readers can
// inspect why a pull request carries its score.
type MergeRisk struct {
	Score      int          `json:"score"`
	Level      RiskLevel    `json:"level"`
	Summary    string       `json:"summary"`
	Factors    []RiskFactor `json:"factors"`
	TopDrivers []Finding    `json:"top_drivers,omitempty"`
	Complete   bool         `json:"complete"`
}

// riskGraphicFiles maps each RiskLevel to its published SVG graphic name in svgset.
var riskGraphicFiles = map[RiskLevel]string{
	RiskLow:        "risk-low",
	RiskModerate:   "risk-moderate",
	RiskHigh:       "risk-high",
	RiskCritical:   "risk-critical",
	RiskIncomplete: "risk-incomplete",
}

// RiskGraphicName returns the svgset asset name for level.
func RiskGraphicName(level RiskLevel) string {
	if name, ok := riskGraphicFiles[level]; ok {
		return name
	}
	return riskGraphicFiles[RiskIncomplete]
}

// hasRiskEvidence reports whether report carries actual review results rather
// than being an empty placeholder report.
func hasRiskEvidence(report *Report) bool {
	if report == nil {
		return false
	}
	return report.Plan != nil || len(report.Findings) > 0 || len(report.Incomplete) > 0 ||
		len(report.Stages) > 0 || report.Practices != nil || strings.TrimSpace(report.Summary) != ""
}

// AssessMergeRisk computes a transparent 0-100 merge risk score and breakdown
// from report. An incomplete review never receives a Low Risk verdict: missing
// coverage adds an explicit penalty and marks the verdict incomplete unless
// confirmed findings already put the score in the critical band.
func AssessMergeRisk(report *Report) MergeRisk {
	if report == nil {
		return MergeRisk{
			Score:    100,
			Level:    RiskIncomplete,
			Summary:  "Incomplete coverage (100/100): no review report was produced, so merge risk cannot be cleared.",
			Factors:  []RiskFactor{{Category: "Review coverage", Points: 100, Detail: "Review did not produce a report"}},
			Complete: false,
		}
	}

	var factors []RiskFactor
	score := 0
	add := func(category string, points int, detail string) {
		if points <= 0 {
			return
		}
		score += points
		factors = append(factors, RiskFactor{Category: category, Points: points, Detail: detail})
	}

	// 1. Severity impact with diminishing increments per band.
	counts := report.Counts
	if len(counts) == 0 && len(report.Findings) > 0 {
		counts = Counts{}
		for _, f := range report.Findings {
			counts[f.Sev()]++
		}
	}
	if n := counts[config.SeverityCritical]; n > 0 {
		pts := min(45+(n-1)*20, 85)
		add("Critical findings", pts, plural(n, "critical finding"))
	}
	if n := counts[config.SeverityError]; n > 0 {
		pts := min(26+(n-1)*12, 65)
		add("Error findings", pts, plural(n, "error finding"))
	}
	if n := counts[config.SeverityWarning]; n > 0 {
		pts := min(10+(n-1)*5, 35)
		add("Warning findings", pts, plural(n, "warning finding"))
	}
	if n := counts[config.SeverityInfo]; n > 0 {
		pts := min(n*2, 8)
		add("Info findings", pts, plural(n, "info finding"))
	}
	if n := counts[config.SeverityNit]; n > 0 {
		pts := min(n, 4)
		add("Nit findings", pts, plural(n, "nit finding"))
	}

	// 2. High-impact domain amplification for warning-and-above findings.
	var secN, concN, resN int
	for _, f := range report.Findings {
		if !f.Sev().AtLeast(config.SeverityWarning) {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(f.Class)) {
		case "security":
			secN++
		case "concurrency":
			concN++
		case "resource":
			resN++
		}
	}
	if secN > 0 {
		add("Security impact", min(12+(secN-1)*6, 20), fmt.Sprintf("%s at warning or above", plural(secN, "security finding")))
	}
	if concN > 0 {
		add("Concurrency impact", min(8+(concN-1)*4, 14), fmt.Sprintf("%s at warning or above", plural(concN, "concurrency finding")))
	}
	if resN > 0 {
		add("Resource / leak impact", min(5+(resN-1)*3, 10), fmt.Sprintf("%s at warning or above", plural(resN, "resource finding")))
	}

	practiceBlocking := 0
	if report.Practices != nil {
		for _, check := range report.Practices.Checks {
			for _, pf := range check.Findings {
				if pf.Blocking && pf.Exception == "" && pf.Uncertainty == "" {
					practiceBlocking++
				}
			}
		}
	}
	if practiceBlocking > 0 {
		add("Policy blockers", min(practiceBlocking*25, 50), plural(practiceBlocking, "blocking engineering policy violation"))
	}

	// 4. Change surface / blast radius (bounded so clean large PRs stay Low).
	filesReviewed, changedLines := reportSurface(report)
	surfacePts := 0
	switch {
	case filesReviewed >= 26:
		surfacePts += 9
	case filesReviewed >= 13:
		surfacePts += 6
	case filesReviewed >= 5:
		surfacePts += 3
	}
	if changedLines >= 500 {
		surfacePts += 3
	}
	if surfacePts > 0 {
		detail := plural(filesReviewed, "changed file")
		if changedLines > 0 {
			detail = fmt.Sprintf("%s across %d changed lines", detail, changedLines)
		}
		add("Change surface", surfacePts, detail)
	}

	// 5. Coverage completeness guard (Rule 10: never present an incomplete review as Low Risk).
	complete := report.PipelineComplete()
	if !complete {
		var gaps []string
		if n := len(report.Incomplete); n > 0 {
			gaps = append(gaps, fmt.Sprintf("%s could not be reviewed", plural(n, "file")))
		}
		if n := len(report.Stages); n > 0 {
			names := make([]string, 0, n)
			for _, st := range report.Stages {
				names = append(names, st.Stage)
			}
			gaps = append(gaps, "incomplete stage(s): "+strings.Join(names, ", "))
		}
		if len(gaps) == 0 {
			gaps = append(gaps, "engineering policy evidence incomplete")
		}
		penalty := 35
		if score+penalty < 50 {
			penalty = 50 - score
		}
		add("Review coverage gap", penalty, strings.Join(gaps, "; "))
	}

	if score > 100 {
		score = 100
	}

	sort.SliceStable(factors, func(i, j int) bool {
		return factors[i].Points > factors[j].Points
	})
	if len(factors) == 0 {
		detail := "No defects reported"
		if filesReviewed > 0 {
			detail = fmt.Sprintf("No defects reported across %s", plural(filesReviewed, "file"))
		}
		factors = append(factors, RiskFactor{Category: "Clean review", Points: 0, Detail: detail})
	}

	level := riskLevelFor(score, complete)
	drivers := topRiskDrivers(report.Findings, 5)
	summary := formatRiskSummary(score, level, filesReviewed, factors, complete)

	return MergeRisk{
		Score:      score,
		Level:      level,
		Summary:    summary,
		Factors:    factors,
		TopDrivers: drivers,
		Complete:   complete,
	}
}

func riskLevelFor(score int, complete bool) RiskLevel {
	if !complete && score < 75 {
		return RiskIncomplete
	}
	switch {
	case score >= 75:
		return RiskCritical
	case score >= 50:
		return RiskHigh
	case score >= 25:
		return RiskModerate
	default:
		return RiskLow
	}
}

func reportSurface(report *Report) (files int, changedLines int) {
	if report == nil {
		return 0, 0
	}
	if report.Plan != nil {
		files = report.Plan.Files()
		for _, batch := range report.Plan.Batches {
			for _, entry := range batch.Entries {
				changedLines += entryChangedLines(entry)
			}
		}
	}
	if changedLines == 0 && len(report.Files) > 0 {
		for _, f := range report.Files {
			if f == nil {
				continue
			}
			for _, h := range f.Hunks {
				for _, l := range h.Lines {
					if l.Kind == diff.LineAdded || l.Kind == diff.LineRemoved {
						changedLines++
					}
				}
			}
		}
		if files == 0 {
			files = len(report.Files)
		}
	}
	return files, changedLines
}

func topRiskDrivers(findings []Finding, limit int) []Finding {
	if len(findings) == 0 || limit <= 0 {
		return nil
	}
	ranked := append([]Finding(nil), findings...)
	sort.SliceStable(ranked, func(i, j int) bool {
		if ri, rj := ranked[i].Sev().Rank(), ranked[j].Sev().Rank(); ri != rj {
			return ri > rj
		}
		if wi, wj := riskClassWeight(ranked[i].Class), riskClassWeight(ranked[j].Class); wi != wj {
			return wi > wj
		}
		return confidenceOf(ranked[i]) > confidenceOf(ranked[j])
	})
	if len(ranked) > limit {
		ranked = ranked[:limit]
	}
	return ranked
}

func riskClassWeight(class string) int {
	switch strings.ToLower(strings.TrimSpace(class)) {
	case "security":
		return 4
	case "concurrency":
		return 3
	case "correctness", "resource":
		return 2
	default:
		return 1
	}
}

func formatRiskSummary(score int, level RiskLevel, files int, factors []RiskFactor, complete bool) string {
	if !complete {
		return fmt.Sprintf("%s (%d/100): review coverage was incomplete, so merge risk cannot be cleared.", level.Label(), score)
	}
	if score == 0 {
		if files > 0 {
			return fmt.Sprintf("%s (0/100): clean review across %s.", level.Label(), plural(files, "file"))
		}
		return fmt.Sprintf("%s (0/100): clean review with no defects reported.", level.Label())
	}
	var highlights []string
	for _, f := range factors {
		if f.Points <= 0 {
			continue
		}
		highlights = append(highlights, f.Detail)
		if len(highlights) == 3 {
			break
		}
	}
	return fmt.Sprintf("%s (%d/100): driven by %s.", level.Label(), score, strings.Join(highlights, ", "))
}

// RenderRiskBar returns a compact 10-block visual progress bar for score (0-100).
func RenderRiskBar(score int) string {
	clamped := max(0, min(100, score))
	filled := (clamped + 5) / 10
	return strings.Repeat("█", filled) + strings.Repeat("░", 10-filled)
}

// RenderMergeRiskHero renders the centered visual Merge Risk SVG gauge,
// numeric score, progress bar, and one-line summary for the top of a review.
func RenderMergeRiskHero(risk MergeRisk, imagesBase string) string {
	var b strings.Builder

	if base := strings.TrimRight(strings.TrimSpace(imagesBase), "/"); base != "" {
		name := RiskGraphicName(risk.Level)
		alt := fmt.Sprintf("Nitpick Merge Risk: %s (%d/100)", risk.Level.Label(), risk.Score)
		fmt.Fprintf(&b, "<div align=\"center\">\n<img src=\"%s/%s.svg\" alt=\"%s\" width=\"520\">\n\n",
			html.EscapeString(base), name, html.EscapeString(alt))
	} else {
		b.WriteString("<div align=\"center\">\n\n")
	}

	fmt.Fprintf(&b, "**Merge Risk Score:** `%d / 100` (`%s`) · **%s**\n\n",
		risk.Score, RenderRiskBar(risk.Score), risk.Level.Label())
	fmt.Fprintf(&b, "%s\n\n</div>\n", md.Text(risk.Summary))
	return b.String()
}

// RenderMergeRiskDetails renders the collapsible Risk Details signal table and
// top risk drivers. When expanded is true, the disclosure opens by default.
func RenderMergeRiskDetails(risk MergeRisk, ref vcs.Ref, expanded bool) string {
	var b strings.Builder

	openAttr := ""
	if expanded {
		openAttr = " open"
	}
	fmt.Fprintf(&b, "<details%s>\n<summary><strong>Risk Details</strong> — why this pull request carries a %d/100 score</summary>\n\n",
		openAttr, risk.Score)

	b.WriteString("| Signal | Impact | Why |\n|---|---:|---|\n")
	for _, f := range risk.Factors {
		pts := "0"
		if f.Points > 0 {
			pts = fmt.Sprintf("+%d", f.Points)
		}
		fmt.Fprintf(&b, "| %s | `%s` | %s |\n", md.Literal(f.Category), pts, md.Literal(f.Detail))
	}
	fmt.Fprintf(&b, "| **Total Merge Risk** | **`%d / 100`** | **%s** |\n\n", risk.Score, risk.Level.Label())

	if len(risk.TopDrivers) > 0 {
		b.WriteString("**Top risk drivers**\n\n")
		for _, f := range risk.TopDrivers {
			loc := md.CodeCell(fmt.Sprintf("%s:%d", f.Path, f.Line))
			if ref.Owner != "" && ref.Repo != "" && ref.Number > 0 {
				loc = fmt.Sprintf("[%s](https://github.com/%s/%s/pull/%d/files)",
					loc, ref.Owner, ref.Repo, ref.Number)
			}
			classTag := ""
			if c := strings.TrimSpace(f.Class); c != "" {
				classTag = " `" + md.Flat(c) + "`"
			}
			fmt.Fprintf(&b, "- **%s**%s — %s: %s\n", f.Sev(), classTag, loc, md.Text(f.Title))
		}
		b.WriteString("\n")
	}

	b.WriteString("</details>\n")
	return b.String()
}

// RenderMergeRiskMarkdown renders the visual Merge Risk card, numeric score,
// and Risk Details breakdown in GitHub-Flavored Markdown. When imagesBase is
// non-empty, it embeds the published SVG card for risk.Level; when expanded is
// true, the Risk Details disclosure opens by default (used in Actions summaries).
func RenderMergeRiskMarkdown(risk MergeRisk, imagesBase string, ref vcs.Ref, expanded bool) string {
	return RenderMergeRiskHero(risk, imagesBase) + "\n" + RenderMergeRiskDetails(risk, ref, expanded)
}
