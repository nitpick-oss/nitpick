package review

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/telemetry"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

func tracedReview(t *testing.T, rec *telemetry.Recorder, provider vcs.Provider) (*Report, error) {
	t.Helper()
	finding := Finding{Path: "app.go", Line: 4, Severity: "error", Category: "correctness",
		Title: "Ignored error from http.Get", Rationale: "resp may be nil, so the deferred Close panics."}
	model := &scriptedLLM{byPrompt: map[string]string{
		"triaging findings":            mustJSON(t, TriageResult{Summary: "s", Verdicts: verdictsFor([]Finding{finding})}),
		"Review the following changes": mustJSON(t, Result{Findings: []Finding{finding}}),
	}}
	engine := newEngine(t, model, provider, nil)
	engine.Tracer = rec
	engine.Roles.UseTracer(rec)
	return engine.Review(context.Background(), vcs.Ref{Owner: "o", Repo: "r"})
}

func names(spans []telemetry.Recorded, kind telemetry.Kind) []string {
	var out []string
	for _, s := range spans {
		if s.Kind == kind {
			out = append(out, s.Name)
		}
	}
	return out
}

func TestAReviewIsOneRunWithItsStagesAndTheirModelCallsNestedUnderThem(t *testing.T) {
	rec := telemetry.NewRecorder(false)
	report, err := tracedReview(t, rec, &stubProvider{diff: engineDiff})
	if err != nil {
		t.Fatal(err)
	}
	spans := rec.Spans()

	var roots []int
	for i, s := range spans {
		if s.Parent == -1 {
			roots = append(roots, i)
		}
		if !s.Ended {
			t.Errorf("span %q was never ended", s.Name)
		}
	}
	if len(roots) != 1 || spans[roots[0]].Name != "review" {
		t.Fatalf("roots = %v in %v, want exactly one review run", roots, names(spans, telemetry.KindRun))
	}
	run := spans[roots[0]]
	if run.Attrs["nitpick.repository"] != "o/r" || run.Attrs["nitpick.findings"] != len(report.Findings) {
		t.Errorf("run attrs = %v", run.Attrs)
	}

	stages := names(spans, telemetry.KindStage)
	for _, want := range []string{"stage.generation", "stage.triage", "stage.validation"} {
		if !slices.Contains(stages, want) {
			t.Errorf("stages = %v, missing %s", stages, want)
		}
	}
	// A model call belongs to the stage that made it. A flat list of
	// generations under the run would pass a count check and tell a reader
	// nothing about where the money went.
	nested := map[string]bool{}
	for _, s := range spans {
		if s.Kind != telemetry.KindGeneration {
			continue
		}
		if s.Parent < 0 || spans[s.Parent].Kind != telemetry.KindStage {
			t.Errorf("generation %q is under %v, want a stage", s.Name, spans[s.Parent].Name)
			continue
		}
		nested[spans[s.Parent].Name] = true
	}
	if !nested["stage.generation"] || !nested["stage.triage"] {
		t.Errorf("model calls were not nested under generation and triage: %v", nested)
	}
}

func TestAReviewThatFailsEarlyStillClosesItsRunSpanWithTheError(t *testing.T) {
	rec := telemetry.NewRecorder(false)
	_, err := tracedReview(t, rec, &stubProvider{diff: engineDiff, err: errors.New("forge refused")})
	if err == nil {
		t.Fatal("expected the publish failure to surface")
	}
	spans := rec.Spans()
	if len(spans) == 0 || spans[0].Name != "review" {
		t.Fatalf("spans = %+v", spans)
	}
	if !spans[0].Ended || spans[0].Err == nil {
		t.Fatalf("run span = %+v, want ended with the error", spans[0])
	}
}

func TestAnEngineWithNoTracerReviewsExactlyAsBefore(t *testing.T) {
	finding := Finding{Path: "app.go", Line: 4, Severity: "error", Category: "correctness", Title: "Ignored error from http.Get"}
	model := &scriptedLLM{byPrompt: map[string]string{
		"triaging findings":            mustJSON(t, TriageResult{Summary: "s", Verdicts: verdictsFor([]Finding{finding})}),
		"Review the following changes": mustJSON(t, Result{Findings: []Finding{finding}}),
	}}
	engine := newEngine(t, model, &stubProvider{diff: engineDiff}, nil)
	if engine.Tracer != nil {
		t.Fatal("the helper sets a tracer; this test would prove nothing")
	}
	report, err := engine.Review(context.Background(), vcs.Ref{})
	if err != nil || len(report.Findings) != 1 {
		t.Fatalf("report=%+v err=%v", report, err)
	}
}

func TestTracedContentCarriesNoSecretsEvenWhenTheDiffDoes(t *testing.T) {
	rec := telemetry.NewRecorder(true)
	provider := &stubProvider{diff: strings.Replace(engineDiff, `"http://x"`, `"AKIAIOSFODNN7EXAMPLE"`, 1)}
	if _, err := tracedReview(t, rec, provider); err != nil {
		t.Fatal(err)
	}
	var sawPrompt bool
	for _, s := range rec.Spans() {
		if s.Kind != telemetry.KindGeneration {
			continue
		}
		sawPrompt = sawPrompt || strings.Contains(s.Input, "http.Get")
		if strings.Contains(s.Input, "AKIAIOSFODNN7EXAMPLE") || strings.Contains(s.Output, "AKIAIOSFODNN7EXAMPLE") {
			t.Fatalf("a secret from the diff reached a span: %q", s.Name)
		}
	}
	if !sawPrompt {
		t.Fatal("no generation carried the prompt, so the secret check above proved nothing")
	}
}

func TestRunAttributesNameTheChangeWithoutCarryingItsContent(t *testing.T) {
	got := map[string]any{}
	for _, a := range runAttrs(vcs.Ref{Owner: "o", Repo: "r", Number: 7, Base: "secret-branch-name"}) {
		got[a.Key] = a.Value
	}
	if got["nitpick.repository"] != "o/r" || got["nitpick.pull_request"] != 7 {
		t.Fatalf("attrs = %v", got)
	}
	for k, v := range got {
		if s, ok := v.(string); ok && strings.Contains(s, "secret-branch-name") {
			t.Fatalf("%s carries a revision name: %q", k, s)
		}
	}
	if local := runAttrs(vcs.Ref{}); len(local) != 1 {
		t.Fatalf("a local review named a repository it does not have: %v", local)
	}
}

func scoreValues(attrs []telemetry.Attr) map[string]int {
	out := map[string]int{}
	for _, a := range attrs {
		if n, ok := a.Value.(int); ok {
			out[a.Key] = n
		}
	}
	return out
}

func TestTheRunReportsItsCountsAsInvestigationScores(t *testing.T) {
	r := &Report{
		Findings: []Finding{{Severity: "error"}, {Severity: "error"}, {Severity: "warning"}, {Severity: "nit"}},
		Stages:   make([]StageStatus, 2),
	}
	got := scoreValues(scoreAttrs(r))
	want := map[string]int{
		"investigation.score.findings":      4,
		"investigation.score.errors":        2,
		"investigation.score.stages_failed": 2,
	}
	if len(got) != len(want) {
		t.Fatalf("scores = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %d, want %d", k, got[k], v)
		}
	}
	if got := scoreValues(scoreAttrs(&Report{})); got["investigation.score.findings"] != 0 || len(got) != 3 {
		t.Errorf("an empty report must still report zeros, not nothing: %v", got)
	}
}

func TestTheRunSpanCarriesTheScoreAttributes(t *testing.T) {
	rec := telemetry.NewRecorder(false)
	report, err := tracedReview(t, rec, &stubProvider{diff: engineDiff})
	if err != nil {
		t.Fatal(err)
	}
	var run telemetry.Recorded
	for _, s := range rec.Spans() {
		if s.Parent == -1 {
			run = s
		}
	}
	if run.Attrs["investigation.score.findings"] != len(report.Findings) || run.Attrs["investigation.score.errors"] == nil || run.Attrs["investigation.score.stages_failed"] != len(report.Stages) {
		t.Fatalf("run attrs = %v", run.Attrs)
	}
}
