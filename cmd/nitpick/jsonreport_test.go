package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/bundle"
	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/execution"
	"github.com/nitpick-oss/nitpick/internal/review"
)

func TestFastReviewJSONReportsTheLimitAndOmissionCount(t *testing.T) {
	for _, omitted := range []int{0, 2} {
		report := &review.Report{FastReview: true, FastLimit: 10, OmittedFindings: omitted}
		var out bytes.Buffer
		if err := writeJSONReport(&out, resultClean, report); err != nil {
			t.Fatal(err)
		}
		var got struct {
			Complete bool `json:"complete"`
			Limit    *int `json:"fast_limit"`
			Omitted  *int `json:"omitted_findings"`
		}
		if err := json.Unmarshal(out.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if !got.Complete || got.Limit == nil || *got.Limit != 10 || got.Omitted == nil || *got.Omitted != omitted {
			t.Fatalf("omitted=%d: missing or incorrect cap receipt: %s", omitted, out.String())
		}
	}
}

func TestJSONRetainsUnavailableAndSuccessfulExecutionReceipts(t *testing.T) {
	for _, status := range []execution.Status{execution.Passed, execution.Unavailable} {
		report := &review.Report{Execution: review.ExecutionSummary{State: "recorded", Receipts: []review.ExecutionReceipt{{FindingSHA256: strings.Repeat("a", 64), Kind: "go_build_failure", Status: status, Result: &execution.Result{Status: status, SnapshotSHA256: "source-hash", PolicySHA256: "policy-hash", OutputSHA256: "output-hash", Runtime: "runc"}}}}}
		var out bytes.Buffer
		if err := writeJSONReport(&out, resultClean, report); err != nil {
			t.Fatal(err)
		}
		var receipt jsonReport
		if err := json.Unmarshal(out.Bytes(), &receipt); err != nil {
			t.Fatal(err)
		}
		if len(receipt.Execution.Receipts) != 1 || receipt.Execution.Receipts[0].Status != status || receipt.Execution.Receipts[0].Result.PolicySHA256 != "policy-hash" {
			t.Fatalf("execution receipt was dropped: %s", out.String())
		}
	}
}

// A run with nothing to report and a run that did not finish must not print the
// same thing, so the report always carries result and complete, and an empty
// findings list prints as [] rather than null.
func TestTheJSONReportSaysWhetherTheRunFinishedAndCarriesConfidence(t *testing.T) {
	var buf bytes.Buffer
	if err := writeJSONReport(&buf, resultClean, &review.Report{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), `"findings": []`) || !strings.Contains(buf.String(), `"complete": true`) {
		t.Errorf("empty clean report:\n%s", buf.String())
	}

	buf.Reset()
	c := 0.8
	report := &review.Report{
		Stages:   []review.StageStatus{{Stage: "triage", Reason: "timeout"}},
		Findings: []review.Finding{{Path: "a.go", Line: 3, Severity: "warning", Class: "correctness", Title: "t", Rationale: "r", Confidence: &c, Citation: "x := y"}},
	}
	if err := writeJSONReport(&buf, resultError, report); err != nil {
		t.Fatal(err)
	}
	var got jsonReport
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("not json: %v\n%s", err, buf.String())
	}
	if got.Complete || got.Result != "error" || len(got.FailedStages) != 1 {
		t.Errorf("report = %+v, want an incomplete error run naming its failed stage", got)
	}
	if len(got.Findings) != 1 || got.Findings[0].Confidence == nil || *got.Findings[0].Confidence != 0.8 || got.Findings[0].Citation != "x := y" {
		t.Errorf("findings = %+v, want the confidence and citation carried", got.Findings)
	}
}

// A finding held back after the reviewer reported it is listed with what held
// it back and why, and a run that withheld nothing prints an empty list, so the
// two cannot be confused.
func TestTheJSONReportListsWithheldFindingsWithTheirStageAndReason(t *testing.T) {
	var buf bytes.Buffer
	if err := writeJSONReport(&buf, resultClean, &review.Report{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), `"withheld": []`) {
		t.Errorf("a report that withheld nothing:\n%s", buf.String())
	}

	buf.Reset()
	c := 0.6
	report := &review.Report{Overruled: []review.Overruled{{
		Finding: review.Finding{Path: "a.go", Line: 3, Severity: "warning", Class: "correctness", Title: "t", Rationale: "r", Confidence: &c},
		Expert:  "the deep-review filter",
		Reason:  "its confidence of 0.60 is below the floor of 0.70",
	}}}
	if err := writeJSONReport(&buf, resultClean, report); err != nil {
		t.Fatal(err)
	}
	var got jsonReport
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("not json: %v\n%s", err, buf.String())
	}
	if len(got.Withheld) != 1 || got.Withheld[0].Title != "t" || got.Withheld[0].WithheldBy != "the deep-review filter" ||
		!strings.Contains(got.Withheld[0].Reason, "0.60") || len(got.Findings) != 0 {
		t.Errorf("withheld = %+v, findings = %+v; want the one withheld finding with its stage and reason", got.Withheld, got.Findings)
	}
}

// A finding an expert re-rated below the gate and one it refuted are told apart:
// the first carries the level it was moved to and the entry the expert cited, and
// the second carries neither.
func TestTheJSONReportTellsARefutationFromARerating(t *testing.T) {
	f := review.Finding{Path: "a.go", Line: 3, Severity: "warning", Class: "correctness", Title: "t", Rationale: "r"}
	report := &review.Report{Overruled: []review.Overruled{
		{Finding: f, Expert: "sql expert", Reason: "the query is parameterised", Cited: "entry-7"},
		{Finding: f, Expert: "style expert", Reason: "real, but minor", Revised: config.SeverityNit, Cited: "entry-9"},
	}}
	var buf bytes.Buffer
	if err := writeJSONReport(&buf, resultClean, report); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Withheld []map[string]any `json:"withheld"`
	}
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("not json: %v\n%s", err, buf.String())
	}
	if len(got.Withheld) != 2 {
		t.Fatalf("withheld = %v, want both", got.Withheld)
	}
	if _, has := got.Withheld[0]["revised"]; has || got.Withheld[0]["cited"] != "entry-7" {
		t.Errorf("a refutation = %v, want a citation and no revised level", got.Withheld[0])
	}
	if got.Withheld[1]["revised"] != "nit" || got.Withheld[1]["cited"] != "entry-9" {
		t.Errorf("a re-rating = %v, want the level it was moved to and its citation", got.Withheld[1])
	}
}

func TestAnUnknownOutputFormatIsRefused(t *testing.T) {
	err := runReview(context.Background(), []string{"-repo", t.TempDir(), "-format", "xml"})
	if err == nil || !strings.Contains(err.Error(), "invalid -format") {
		t.Errorf("err = %v, want -format xml refused", err)
	}
}

func uncheckedAndUndecided() []review.Finding {
	return []review.Finding{
		{Path: "a.go", Line: 1, Severity: "error", Class: "correctness", Title: "no expert ran",
			Unresolved: "expert validation did not run: complete design evidence exceeds expert prompt token limit", UnresolvedBy: "validation"},
		{Path: "b.go", Line: 2, Severity: "error", Class: "correctness", Title: "expert undecided",
			Unresolved: "the expert could not tell from the code shown", UnresolvedBy: "validation"},
		{Path: "c.go", Line: 3, Severity: "error", Class: "correctness", Title: "checked"},
	}
}

func TestTheJSONReportSaysWhichFindingsNoExpertCheckedSoCompleteIsNotReadAsChecked(t *testing.T) {
	var buf bytes.Buffer
	if err := writeJSONReport(&buf, resultFindings, &review.Report{Findings: uncheckedAndUndecided()}); err != nil {
		t.Fatal(err)
	}
	var got jsonReport
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !got.Complete || len(got.Findings) != 3 {
		t.Fatalf("report = complete %v, %d findings: %s", got.Complete, len(got.Findings), buf.String())
	}
	f := got.Findings
	if !f[0].Unchecked || !strings.Contains(f[0].Unresolved, "did not run") {
		t.Errorf("the finding no expert ran on is not marked: %+v", f[0])
	}
	if f[1].Unchecked || f[1].Unresolved == "" {
		t.Errorf("an expert that looked and could not decide is not an unchecked finding, but it is unresolved: %+v", f[1])
	}
	if f[2].Unchecked || f[2].Unresolved != "" {
		t.Errorf("a checked finding carries doubt: %+v", f[2])
	}
}

func TestTheReviewToolSaysWhichFindingsNoExpertChecked(t *testing.T) {
	out := reviewOut(&review.Report{Findings: uncheckedAndUndecided(), Plan: &bundle.Plan{}}, config.SeverityError)
	if len(out.Findings) != 3 || !out.Findings[0].Unchecked || out.Findings[1].Unchecked || out.Findings[2].Unchecked {
		t.Errorf("findings = %+v, want only the first unchecked", out.Findings)
	}
	if !strings.Contains(out.Findings[0].Unresolved, "did not run") || out.Findings[1].Unresolved == "" {
		t.Errorf("the reasons were lost: %+v", out.Findings)
	}
}

func TestTheReportsSayWhichFindingsAnExpertConfirmedOnPartOfTheEvidence(t *testing.T) {
	partial := review.Finding{Path: "a.go", Line: 1, Severity: "error", Class: "correctness", Title: "partial", PartialView: "2 file(s) left out for length"}
	whole := review.Finding{Path: "b.go", Line: 2, Severity: "error", Class: "correctness", Title: "whole"}
	var buf bytes.Buffer
	if err := writeJSONReport(&buf, resultFindings, &review.Report{Findings: []review.Finding{partial, whole}}); err != nil {
		t.Fatal(err)
	}
	var got jsonReport
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Findings) != 2 || !strings.Contains(got.Findings[0].PartialView, "2 file") || got.Findings[1].PartialView != "" {
		t.Errorf("the JSON report does not say which finding rests on part of the evidence: %s", buf.String())
	}
	out := reviewOut(&review.Report{Findings: []review.Finding{partial, whole}, Plan: &bundle.Plan{}}, config.SeverityError)
	if len(out.Findings) != 2 || !strings.Contains(out.Findings[0].PartialView, "2 file") || out.Findings[1].PartialView != "" {
		t.Errorf("the review tool does not say which finding rests on part of the evidence: %+v", out.Findings)
	}
}

// A report that is not complete says why, and one that is complete lists nothing. A run that
// ended as an error with every stage and file intact has no cause in the report, so it gets a
// "result" entry rather than an empty list beside complete false.
func TestTheJSONReportListsWhyARunWasIncompleteAndNothingWhenItFinished(t *testing.T) {
	decode := func(result actionResult, report *review.Report) jsonReport {
		t.Helper()
		var buf bytes.Buffer
		if err := writeJSONReport(&buf, result, report); err != nil {
			t.Fatal(err)
		}
		var got jsonReport
		if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
			t.Fatalf("not json: %v\n%s", err, buf.String())
		}
		if !strings.Contains(buf.String(), `"incomplete_reasons": [`) {
			t.Errorf("incomplete_reasons must always be present:\n%s", buf.String())
		}
		return got
	}

	t.Run("each cause is listed", func(t *testing.T) {
		got := decode(resultError, &review.Report{
			Incomplete: []string{"a.go"},
			Stages:     []review.StageStatus{{Stage: "triage", Reason: "timeout"}},
		})
		want := []review.IncompleteCause{{Kind: "unread", Name: "a.go"}, {Kind: "stage", Name: "triage", Detail: "timeout"}}
		if len(got.IncompleteReasons) != len(want) || got.IncompleteReasons[0] != want[0] || got.IncompleteReasons[1] != want[1] {
			t.Errorf("reasons = %+v, want %+v", got.IncompleteReasons, want)
		}
	})
	t.Run("an error with no failed stage still has a reason", func(t *testing.T) {
		got := decode(resultError, &review.Report{})
		if got.Complete || len(got.IncompleteReasons) != 1 || got.IncompleteReasons[0].Kind != "result" {
			t.Errorf("got complete=%v reasons=%+v, want one result entry", got.Complete, got.IncompleteReasons)
		}
	})
	t.Run("a nil report still has a reason", func(t *testing.T) {
		got := decode(resultError, nil)
		if got.Complete || len(got.IncompleteReasons) != 1 {
			t.Errorf("got complete=%v reasons=%+v, want one entry", got.Complete, got.IncompleteReasons)
		}
	})
	t.Run("a finished run lists nothing", func(t *testing.T) {
		got := decode(resultClean, &review.Report{})
		if !got.Complete || len(got.IncompleteReasons) != 0 {
			t.Errorf("got complete=%v reasons=%+v, want none", got.Complete, got.IncompleteReasons)
		}
	})
}

func TestJSONReportRedactsFindingsAndIncompleteDiagnostics(t *testing.T) {
	token := "ghp_" + strings.Repeat("Q", 36)
	f := review.Finding{
		Path: "a.go", Line: 2, Severity: "warning", Class: "security",
		Title: "title " + token, Rationale: "rationale " + token,
		Suggestion: "suggestion " + token, Citation: "citation " + token,
		Unresolved: "unresolved " + token, PartialView: "partial view " + token,
	}
	report := &review.Report{
		Findings:  []review.Finding{f},
		Overruled: []review.Overruled{{Finding: f, Expert: "expert", Reason: "withheld " + token}},
		Stages:    []review.StageStatus{{Stage: "stage " + token, Reason: "timeout " + token}},
	}
	var buf bytes.Buffer
	if err := writeJSONReport(&buf, resultError, report); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), token) {
		t.Error("a synthetic secret survived JSON rendering")
	}
	for _, text := range []string{"title", "rationale", "suggestion", "citation", "unresolved", "partial view", "withheld", "stage", "timeout"} {
		if !strings.Contains(buf.String(), text+" REDACTED") {
			t.Errorf("JSON dropped the redacted %s text", text)
		}
	}
	if report.Findings[0].Title != f.Title || report.Overruled[0].Finding.Title != f.Title || report.Stages[0].Reason != "timeout "+token {
		t.Error("rendering changed the engine report")
	}
}
