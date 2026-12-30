package main

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/nitpick-oss/nitpick/internal/insights"
	"github.com/nitpick-oss/nitpick/internal/review"
	"github.com/nitpick-oss/nitpick/internal/security"
)

// jsonReport is what `review -format json` prints: the result and every
// published finding, with the fields a program needs and nothing rendered.
//
// It exists so a measurement reads findings rather than parsing the review's
// markdown, which drifts with every change to how a comment is worded. Result
// and Complete are always present, so an empty findings list can be told from
// a run that published nothing because it did not finish.
type jsonReport struct {
	Result       string   `json:"result"`
	Complete     bool     `json:"complete"`
	FailedStages []string `json:"failed_stages"`
	// IncompleteReasons is why Complete is false, and is empty when it is true. A review can be
	// incomplete with no failed stage, because its result was an error or a limit, so one entry
	// of kind "result" is added then. An empty list beside Complete false would read as a cause
	// nobody recorded.
	IncompleteReasons []review.IncompleteCause `json:"incomplete_reasons"`
	Findings          []jsonFinding            `json:"findings"`
	FastLimit         *int                     `json:"fast_limit,omitempty"`
	OmittedFindings   *int                     `json:"omitted_findings,omitempty"`
	Withheld          []jsonWithheld           `json:"withheld"`
	Usage             usageJSON                `json:"usage"`
	// ElapsedMS is how long the pipeline ran, in milliseconds. It is absent when no report was
	// produced, so a review that failed before the pipeline cannot read as one that took no time.
	ElapsedMS *int64 `json:"elapsed_ms,omitempty"`
	// Scope is how many files and added lines the run read. It is absent when the run never got as
	// far as narrowing the change, and a run that read nothing prints a scope of zero.
	Scope *review.Scope `json:"scope,omitempty"`
	// CommentsPosted is how many inline comments were published to a forge.
	// Absent when the run did not publish to a forge (local or dry run).
	CommentsPosted       *int                    `json:"comments_posted,omitempty"`
	Learnings            review.LearningsStatus  `json:"learnings"`
	Execution            review.ExecutionSummary `json:"execution"`
	ReusedAnalyzerStages int                     `json:"reused_analyzer_stages,omitempty"`
	// Notary says what the notary did. Its mode is empty when none was
	// configured and when no batch ran, because a review with nothing to ask a
	// model has no record to keep. A clean replay has a mode, so it is not
	// mistaken for either.
	Notary          review.NotaryStatus       `json:"notary"`
	Unofficial      bool                      `json:"unofficial,omitempty"`
	MergeRisk       *review.MergeRisk         `json:"merge_risk,omitempty"`
	Packages        *[]insights.Package       `json:"packages,omitempty"`
	Vulnerabilities *[]insights.Vulnerability `json:"vulnerabilities,omitempty"`
	Policy          *insights.RepoPolicy      `json:"policy,omitempty"`
}

// jsonFinding is one published finding.
type jsonFinding struct {
	Path             string   `json:"path"`
	Line             int      `json:"line"`
	EndLine          int      `json:"end_line,omitempty"`
	RelatedLocations []string `json:"related_locations,omitempty"`
	Severity         string   `json:"severity"`
	Class            string   `json:"class"`
	Category         string   `json:"category,omitempty"`
	Title            string   `json:"title"`
	Rationale        string   `json:"rationale"`
	Suggestion       string   `json:"suggestion,omitempty"`
	Confidence       *float64 `json:"confidence,omitempty"`
	Citation         string   `json:"citation,omitempty"`
	Source           string   `json:"source,omitempty"`
	// Unresolved is why a check could not decide about the finding or did not run. A
	// report that is complete can still hold a finding no expert looked at, and this is
	// what tells the two apart.
	Unresolved string `json:"unresolved,omitempty"`
	// Unchecked is set when no expert was asked, because the evidence did not fit its
	// prompt. A finding an expert looked at and could not settle has Unresolved and not this.
	Unchecked bool `json:"unchecked,omitempty"`
	// PartialView is set when an expert confirmed the finding on part of the task's evidence,
	// because all of it did not fit the expert's prompt. Such a finding is not fixed automatically.
	PartialView string `json:"partial_view,omitempty"`
}

// jsonWithheld is a finding the reviewer reported and a later stage held back,
// with the stage that held it and its reason. Listed so a measurement can
// score what was drafted as well as what was posted, from the same run.
type jsonWithheld struct {
	jsonFinding
	WithheldBy string `json:"withheld_by"`
	Reason     string `json:"reason"`

	// Revised is the severity an expert moved the finding to, when that put it
	// below what is published. It is absent for a finding that was refuted or
	// held back by a filter, and it is what tells the two apart: an expert that
	// agreed the defect is real and rated it low is not one that refuted it.
	Revised string `json:"revised,omitempty"`

	// Cited is the knowledge entry the expert named as deciding its verdict.
	Cited string `json:"cited,omitempty"`
}

func toJSONFinding(f review.Finding) jsonFinding {
	unchecked := f.Unchecked()
	security.RedactFinding(&f)
	return jsonFinding{
		Path: f.Path, Line: f.Line, EndLine: f.EndLine, RelatedLocations: f.RelatedLocations,
		Severity: f.Sev().String(), Class: f.Class, Category: f.Category,
		Title: f.Title, Rationale: f.Rationale, Suggestion: f.Suggestion,
		Confidence: f.Confidence, Citation: f.Citation, Source: f.Source,
		Unresolved: f.Unresolved, Unchecked: unchecked, PartialView: f.PartialView,
	}
}

// incompleteCauses lists why a review is not complete: the engine's causes, then the files a
// fast review left unread, and when neither says anything an entry for the result itself. The
// last entry is why the list is never empty for a run that ended as an error or a limit, so the
// log and the report cannot show a failure with no cause. A run that finished returns nothing.
func incompleteCauses(result actionResult, report *review.Report) []review.IncompleteCause {
	causes := []review.IncompleteCause{}
	if report != nil {
		causes = append(causes, report.IncompleteCauses()...)
		if report.FastReview && report.Plan != nil {
			for _, skip := range report.Plan.Skipped {
				if !skip.Ordinary() {
					causes = append(causes, review.IncompleteCause{Kind: "skipped", Name: skip.Path, Detail: skip.Reason})
				}
			}
		}
	}
	if len(causes) == 0 && (result == resultError || result == resultLimit) {
		causes = append(causes, review.IncompleteCause{Kind: "result", Detail: "the review ended as " + string(result)})
	}
	for i := range causes {
		causes[i].Name = security.RedactSecrets(causes[i].Name)
		causes[i].Detail = security.RedactSecrets(causes[i].Detail)
	}
	return causes
}

func buildJSONReport(result actionResult, report *review.Report) jsonReport {
	out := jsonReport{Result: string(result), FailedStages: []string{}, IncompleteReasons: []review.IncompleteCause{}, Findings: []jsonFinding{}, Withheld: []jsonWithheld{}, Usage: usageForJSON(nil)}
	if report != nil {
		out.Usage = usageForJSON(report.ModelCalls)
		out.Scope = report.Scope
		if report.FastReview {
			out.FastLimit = &report.FastLimit
			out.OmittedFindings = &report.OmittedFindings
		}
		out.CommentsPosted = report.CommentsPosted
		// A report returned before the pipeline started has no duration, and its zero is not one.
		if report.Elapsed > 0 {
			ms := report.Elapsed.Milliseconds()
			out.ElapsedMS = &ms
		}
		out.Learnings = report.Learnings
		out.Execution = report.Execution
		out.ReusedAnalyzerStages = report.ReusedAnalyzerStages
		out.Notary = report.Notary
		out.Unofficial = report.Unofficial
		if result != resultSkipped {
			risk := review.AssessMergeRisk(report)
			for i := range risk.TopDrivers {
				security.RedactFinding(&risk.TopDrivers[i])
			}
			for i := range risk.Factors {
				risk.Factors[i].Detail = security.RedactSecrets(risk.Factors[i].Detail)
			}
			risk.Summary = security.RedactSecrets(risk.Summary)
			out.MergeRisk = &risk
		}
		out.Complete = report.PipelineComplete() && result != resultLimit && result != resultError
		for _, stage := range report.FailedStages() {
			out.FailedStages = append(out.FailedStages, security.RedactSecrets(stage))
		}
		for _, f := range report.Findings {
			out.Findings = append(out.Findings, toJSONFinding(f))
		}
		for _, o := range report.Overruled {
			out.Withheld = append(out.Withheld, jsonWithheld{
				jsonFinding: toJSONFinding(o.Finding), WithheldBy: o.Expert, Reason: security.RedactSecrets(o.Reason),
				Revised: string(o.Revised), Cited: o.Cited,
			})
		}
	}
	if !out.Complete {
		out.IncompleteReasons = incompleteCauses(result, report)
	}
	return out
}

// writeJSONReport prints a finished review as one JSON object.
func writeJSONReport(w io.Writer, result actionResult, report *review.Report) error {
	out := buildJSONReport(result, report)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(out); err != nil {
		return fmt.Errorf("write the json report: %w", err)
	}
	return nil
}
