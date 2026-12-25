package review

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	llms "github.com/nocturnium/llm-go-sdk/v6"

	"github.com/nitpick-oss/nitpick/internal/bundle"
	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/diff"
	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/practices"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

func TestFastReviewVerificationDropsInventedFindingsAndPreservesConfidence(t *testing.T) {
	low := 0.55
	orig := Finding{
		Path: "one.go", Line: 2, Severity: "warning", Class: "correctness",
		Title: "real bug in value", Rationale: "Value is wrong.", Confidence: &low,
	}
	// Verifier returns the original (dropping its low confidence and raising severity)
	// plus a brand-new invented finding not in candidates.
	reencoded := orig
	reencoded.Confidence = nil
	reencoded.Severity = "critical"
	invented := Finding{
		Path: "one.go", Line: 2, Severity: "critical", Class: "security",
		Title: "totally invented SQL injection", Rationale: "Made up.",
	}
	model := &scriptedLLM{
		fallback: mustJSON(t, Result{Findings: []Finding{orig}}),
		byPrompt: map[string]string{
			"Check these untrusted candidate findings": mustJSON(t, Result{Findings: []Finding{reencoded, invented}}),
		},
	}
	cfg := config.Defaults()
	cfg.Models.Default = config.ModelSpec{Provider: "openai", Model: "test"}
	cfg.Review.IncludeFullFiles = false
	cfg.Review.RelatedContext = false
	client := llm.NewClientForTest(model, cfg.Models.Default)
	provider := &stubProvider{diff: "diff --git a/one.go b/one.go\n--- a/one.go\n+++ b/one.go\n@@ -0,0 +1,2 @@\n+package one\n+var Value = 1\n"}
	e := &Engine{
		Config: cfg, Roles: &llm.Roles{Review: client, Triage: client}, Provider: provider,
		FastReview: true, FastLimit: 10, FastConfidenceFloor: 0.70, SkipTriage: true,
	}

	report, err := e.Review(t.Context(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Findings) != 0 {
		t.Fatalf("findings = %+v, want 0 (invented dropped and original 0.55 confidence preserved and withheld)", report.Findings)
	}
	if len(report.Overruled) != 1 || report.Overruled[0].Finding.Title != orig.Title {
		t.Fatalf("overruled = %+v, want original low-confidence candidate withheld", report.Overruled)
	}
}

func TestFastReviewOnPullRequestWithholdsAlreadyReportedFindings(t *testing.T) {
	standing := Finding{
		Path: "app.go", Line: 4, Severity: "error", Class: "correctness",
		Title: "Ignored error from http.Get", Rationale: "Nil response panics.",
	}
	prior := &vcs.PriorReview{
		Head: "oldhead",
		Comments: []vcs.PriorComment{{
			ID: 1, Path: standing.Path, Line: standing.Line, Class: standing.Class,
			Fingerprint: Fingerprint(standing),
		}},
	}
	model := &scriptedLLM{
		fallback: mustJSON(t, Result{Findings: []Finding{standing}}),
		byPrompt: map[string]string{
			"Check these untrusted candidate findings": mustJSON(t, Result{Findings: []Finding{standing}}),
		},
	}
	cfg := config.Defaults()
	cfg.Models.Default = config.ModelSpec{Provider: "openai", Model: "test"}
	cfg.Review.Incremental = false
	cfg.Review.IncludeFullFiles = false
	cfg.Review.RelatedContext = false
	client := llm.NewClientForTest(model, cfg.Models.Default)
	prov := &incrementalProvider{stubProvider: stubProvider{diff: engineDiff}, head: "newhead", prior: prior}
	e := &Engine{
		Config: cfg, Roles: &llm.Roles{Review: client, Triage: client}, Provider: prov,
		FastReview: true, Resume: false, FastLimit: 10, SkipTriage: true,
	}

	report, err := e.Review(t.Context(), vcs.Ref{Number: 42})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Findings) != 0 || len(report.AlreadyReported) != 1 {
		t.Fatalf("findings=%d already_reported=%d, want 0 and 1", len(report.Findings), len(report.AlreadyReported))
	}
}

func TestTriageMoveOffDiffRevertsToReviewersValidAnchor(t *testing.T) {
	// Line 4 is changed in engineDiff; moving +8 lines to line 12 lands past the
	// diff hunk where filterAnchors would silently drop the finding.
	finding := Finding{
		Path: "app.go", Line: 4, Severity: "error", Class: "correctness",
		Title: "Ignored error", Rationale: "Resp may be nil.",
	}
	triageReply := mustJSON(t, TriageResult{
		Summary:  "Checks error handling.",
		Verdicts: []Verdict{{Number: 1, Line: 12, Severity: "error", Title: "Ignored error", Rationale: "Resp may be nil."}},
	})
	model := &scriptedLLM{byPrompt: map[string]string{
		"Review the following changes": mustJSON(t, Result{Findings: []Finding{finding}}),
		"triaging findings":            triageReply,
	}}
	cfg := config.Defaults()
	cfg.Models.Default = config.ModelSpec{Provider: "test", Model: "m"}
	client := llm.NewClientForTest(model, cfg.Models.Default)
	e := NewEngine(cfg, &stubProvider{diff: engineDiff}, nil, func(*config.Config) (*llm.Roles, error) {
		return &llm.Roles{Review: client, Triage: client}, nil
	}, nil)

	report, err := e.Review(t.Context(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Findings) != 1 || report.Findings[0].Line != 4 {
		t.Fatalf("findings = %+v, want finding preserved at original valid line 4", report.Findings)
	}
}

func TestFilterAnchorsShiftsEndLineOnSnap(t *testing.T) {
	files, err := diff.Parse([]byte(engineDiff))
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Config: config.Defaults()}
	// Line 2 snaps forward by +1 to commentable line 3, shifting EndLine 3 to 4.
	in := []Finding{{Path: "app.go", Line: 2, EndLine: 3, Title: "span"}}
	out, _ := e.filterAnchors(in, files)
	if len(out) != 1 || out[0].Line != 3 || out[0].EndLine != 4 {
		t.Fatalf("snapped = %+v, want Line=3 EndLine=4", out)
	}
}

func TestUnofficialReviewStillRunsPracticesAndModelUsage(t *testing.T) {
	cfg := config.Defaults()
	e := &Engine{
		Config:        cfg,
		Provider:      &stubProvider{diff: engineDiff},
		RequireNotary: true,
		ModelUsage:    func() []practices.ModelUsage { return []practices.ModelUsage{{Model: "test"}} },
		AssessPractices: func(context.Context, vcs.Ref, *vcs.PullRequest, *Report) *practices.Report {
			return &practices.Report{Profile: "engineering"}
		},
	}
	report := &Report{Plan: &bundle.Plan{}}
	if err := e.publish(t.Context(), vcs.Ref{}, report, nil); err != nil {
		t.Fatal(err)
	}
	if !report.Unofficial {
		t.Fatal("expected report.Unofficial to be true")
	}
	if len(report.ModelUsage) != 1 || report.ModelUsage[0].Model != "test" {
		t.Fatalf("ModelUsage = %+v, want populated before unofficial return", report.ModelUsage)
	}
	if report.Practices == nil || report.Practices.Profile != "engineering" {
		t.Fatalf("Practices = %+v, want populated before unofficial return", report.Practices)
	}
}

func TestEnsembleReviewRespectsReviewConcurrency(t *testing.T) {
	// Exercise analyze's release-and-reacquire wiring under concurrency=1 with
	// a 2-client ensemble so regressions either deadlock or exceed peak=1.
	var active, peak, calls atomic.Int32
	var mu sync.Mutex
	makeClient := func(spec config.ModelSpec) *llm.Client {
		m := &fnLLM{fn: func(_ context.Context, _ []llms.Message, _ ...llms.CallOption) (*llms.Response, error) {
			calls.Add(1)
			cur := active.Add(1)
			mu.Lock()
			if cur > peak.Load() {
				peak.Store(cur)
			}
			mu.Unlock()
			time.Sleep(30 * time.Millisecond)
			active.Add(-1)
			return &llms.Response{Content: `{"findings":[]}`}, nil
		}}
		return llm.NewClientForTest(m, spec)
	}
	cfg := config.Defaults()
	cfg.Review.Concurrency = 1
	cfg.Models.Default = config.ModelSpec{Provider: "test", Model: "m1"}
	cfg.Models.Ensemble = []config.ModelSpec{{Provider: "test", Model: "m2"}}
	primary := makeClient(cfg.Models.Default)
	roles := &llm.Roles{
		Review: primary,
		Triage: primary,
		Build: func(spec config.ModelSpec) (*llm.Client, error) {
			return makeClient(spec), nil
		},
	}
	e := NewEngine(cfg, &stubProvider{diff: engineDiff}, nil, func(*config.Config) (*llm.Roles, error) {
		return roles, nil
	}, nil)
	e.Roles = roles
	sem := make(chan struct{}, 1)
	plan := &bundle.Plan{Batches: []bundle.Batch{{Entries: []bundle.Entry{{File: file("app.go", 2, 0)}}}}}
	if _, _, _, err := e.analyze(t.Context(), &vcs.PullRequest{Title: "test"}, plan, sem); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatalf("ensemble calls = %d, want 2", calls.Load())
	}
	if peak.Load() != 1 {
		t.Fatalf("peak concurrent ensemble calls = %d, want 1", peak.Load())
	}
}

func TestApplyVerdictIgnoresUnknownSeverityAndPreservesAnalyzerRawSeverity(t *testing.T) {
	e := &Engine{Config: config.Defaults()}
	modelFinding := Finding{Path: "a.go", Line: 1, Severity: "critical"}
	e.applyVerdict(&modelFinding, Verdict{Number: 1, Severity: "P1"})
	if modelFinding.Severity != "critical" {
		t.Fatalf("unknown triage severity downgraded finding to %q, want critical", modelFinding.Severity)
	}

	analyzerFinding := Finding{Path: "a.go", Line: 1, Severity: "warning", RawSeverity: "MAJOR", FromAnalyzer: true}
	e.applyVerdict(&analyzerFinding, Verdict{Number: 1, Severity: "ERROR"})
	if analyzerFinding.RawSeverity != "MAJOR" || analyzerFinding.Severity != "error" {
		t.Fatalf("analyzer finding = (sev=%q raw=%q), want (error, MAJOR)", analyzerFinding.Severity, analyzerFinding.RawSeverity)
	}
}

func TestAcknowledgementDecisionsAcceptsFlattenedMultilineRationale(t *testing.T) {
	f := Finding{Path: "a.go", Line: 1, Severity: "nit", Rationale: "First line\nSecond line."}
	res := TriageResult{
		Acknowledgements: []Acknowledgement{{
			Number: 1,
			Reason: "intentional style choice",
			Quote:  "First line Second line.",
		}},
	}
	got := acknowledgementDecisions([]Finding{f}, res, map[int]Verdict{})
	if _, ok := got[1]; !ok {
		t.Fatal("flattened multiline rationale quote was rejected by acknowledgementDecisions")
	}
}
