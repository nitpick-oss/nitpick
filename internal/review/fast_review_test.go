package review

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	llms "github.com/nocturnium/llm-go-sdk/v6"

	"github.com/nitpick-oss/nitpick/internal/bundle"
	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/diff"
	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

type deadlineLLM struct{}

func (deadlineLLM) GenerateContent(ctx context.Context, _ []llms.Message, _ ...llms.CallOption) (*llms.Response, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (deadlineLLM) Stream(context.Context, []llms.Message, ...llms.CallOption) (<-chan llms.StreamChunk, error) {
	return nil, errors.New("stream unsupported")
}

func (deadlineLLM) Provider() llms.Provider { return "deadline" }
func (deadlineLLM) Model() string           { return "deadline" }

func TestFastReviewBoundsEachModelRequest(t *testing.T) {
	const requestLimit = 20 * time.Millisecond
	cfg := config.Defaults()
	cfg.Models.Default = config.ModelSpec{Provider: "deadline", Model: "deadline"}
	client := llm.NewClientForTest(deadlineLLM{}, cfg.Models.Default)
	engine := &Engine{Config: cfg, Roles: &llm.Roles{Review: client}, RequestTimeout: requestLimit}
	batch := bundle.Batch{Entries: []bundle.Entry{{File: file("one.go", 2, 0)}}}

	started := time.Now()
	_, err := engine.analyzeBatchWith(context.Background(), client, "review", "", batch, false)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("bounded request error = %v, want deadline exceeded", err)
	}
	if elapsed := time.Since(started); elapsed > 500*time.Millisecond {
		t.Fatalf("bounded request took %s, want it to stop promptly", elapsed)
	}
}

func TestFastReviewRequiresAnExplicitFindingsArray(t *testing.T) {
	for _, tc := range []struct {
		name, reply string
		clean       bool
	}{
		{name: "clean", reply: `{"findings":[]}`, clean: true},
		{name: "prose", reply: `No issues found.`},
		{name: "summary only", reply: `{"summary":"No issues found."}`},
		{name: "null findings", reply: `{"findings":null}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := &scriptedLLM{fallback: tc.reply}
			cfg := config.Defaults()
			cfg.Models.Default = config.ModelSpec{Provider: "openai", Model: "test", StructuredOutput: config.StructuredText}
			client := llm.NewClientForTest(model, cfg.Models.Default)
			engine := &Engine{Config: cfg, FastReview: true}
			batch := bundle.Batch{Entries: []bundle.Entry{{File: file("one.go", 2, 0)}}}
			findings, err := engine.analyzeBatchWith(context.Background(), client, "review", "", batch, false)
			if tc.clean {
				if err != nil || len(findings) != 0 || model.callCount() != 1 {
					t.Fatalf("explicit clean reply: findings=%v error=%v calls=%d", findings, err, model.callCount())
				}
			} else if err == nil {
				t.Fatalf("invalid reply %q was accepted as %v", tc.reply, findings)
			}
		})
	}
}

func TestFastReviewLimitsFindingsAndDisclosesWhatItOmitted(t *testing.T) {
	findings := make([]Finding, 0, 12)
	for i := 0; i < 12; i++ {
		findings = append(findings, Finding{Path: "one.go", Line: 2, Severity: "warning", Class: "correctness", Title: fmt.Sprintf("finding %02d", i), Rationale: "The changed value is wrong."})
	}
	findings[11].Severity = "critical"
	confidence := 0.95
	findings[10].Confidence = &confidence
	model := &scriptedLLM{fallback: mustJSON(t, Result{Findings: findings})}
	cfg := config.Defaults()
	cfg.Models.Default = config.ModelSpec{Provider: "openai", Model: "test"}
	cfg.Review.IncludeFullFiles = false
	cfg.Review.RelatedContext = false
	client := llm.NewClientForTest(model, cfg.Models.Default)
	provider := &stubProvider{diff: "diff --git a/one.go b/one.go\n--- a/one.go\n+++ b/one.go\n@@ -0,0 +1,2 @@\n+package one\n+var Value = 1\n"}
	engine := &Engine{Config: cfg, Roles: &llm.Roles{Review: client, Triage: client}, Provider: provider, FastReview: true, FastLimit: 10, SkipTriage: true}

	report, err := engine.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Findings) != 10 || report.OmittedFindings != 2 {
		t.Fatalf("findings=%d omitted=%d, want 10 and 2", len(report.Findings), report.OmittedFindings)
	}
	if report.Findings[0].Severity != "critical" {
		t.Fatal("finding cap dropped the highest-severity finding")
	}
	if report.Findings[1].Title != findings[10].Title {
		t.Fatalf("first warning = %q, want higher-confidence %q", report.Findings[1].Title, findings[10].Title)
	}
	if calls := model.callCount(); calls != 2 {
		t.Fatalf("model calls=%d, want candidate generation and verification", calls)
	}
	if provider.published == nil || !strings.Contains(provider.published.Summary, "Fast review") || !strings.Contains(provider.published.Summary, "2 lower-ranked") {
		t.Fatalf("fast-review receipt missing: %+v", provider.published)
	}
}

func TestFastReviewLimitCountsOnlyFreshFindings(t *testing.T) {
	// A bounded re-review must not spend its slots on findings an earlier run
	// already posted. Without withholding first, the standing finding below
	// consumes the single slot and the fresh finding is reported omitted.
	standing := Finding{Path: "app.go", Line: 4, Severity: "critical", Class: "correctness", Title: "standing defect", Rationale: "The changed value is wrong."}
	fresh := Finding{Path: "app.go", Line: 7, Severity: "warning", Class: "correctness", Title: "fresh defect", Rationale: "The changed value is wrong."}
	prior := &vcs.PriorReview{Head: "beef01", Comments: []vcs.PriorComment{{ID: 7, Path: standing.Path, Line: standing.Line, Class: standing.Class, Body: "standing defect", Fingerprint: Fingerprint(standing)}}}
	model := &scriptedLLM{fallback: mustJSON(t, Result{Findings: []Finding{standing, fresh}}), byPrompt: map[string]string{"Check these untrusted candidate findings": mustJSON(t, Result{Findings: []Finding{standing, fresh}})}}
	cfg := config.Defaults()
	cfg.Models.Default = config.ModelSpec{Provider: "openai", Model: "test"}
	cfg.Review.IncludeFullFiles = false
	cfg.Review.RelatedContext = false
	cfg.Review.Incremental = true
	client := llm.NewClientForTest(model, cfg.Models.Default)
	provider := &incrementalProvider{stubProvider: stubProvider{diff: engineDiff}, head: "beef02", prior: prior}
	engine := &Engine{Config: cfg, Roles: &llm.Roles{Review: client, Triage: client}, Provider: provider, FastReview: true, FastLimit: 1, SkipTriage: true}

	report, err := engine.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Findings) != 1 || report.Findings[0].Title != fresh.Title {
		t.Fatalf("published findings = %+v, want only the fresh finding", report.Findings)
	}
	if len(report.AlreadyReported) != 1 || report.AlreadyReported[0].Title != standing.Title {
		t.Fatalf("withheld findings = %+v, want the standing finding", report.AlreadyReported)
	}
	if report.OmittedFindings != 0 {
		t.Fatalf("omitted=%d, want 0: the standing finding is withheld, not omitted", report.OmittedFindings)
	}
}

func TestFastReviewMakesAFileLimitIncomplete(t *testing.T) {
	var raw strings.Builder
	for i := 0; i < 10; i++ {
		fmt.Fprintf(&raw, "diff --git a/f%02d.go b/f%02d.go\n--- a/f%02d.go\n+++ b/f%02d.go\n@@ -0,0 +1,2 @@\n+package fast\n+var V%d = %d\n", i, i, i, i, i, i)
	}
	raw.WriteString("diff --git a/internal/auth/session.go b/internal/auth/session.go\n--- a/internal/auth/session.go\n+++ b/internal/auth/session.go\n@@ -0,0 +1,3 @@\n+package auth\n+func Session(v int) int { if v > 0 { return v }; return 0 }\n+var Current = 1\n")
	model := &scriptedLLM{fallback: `{"findings":[]}`}
	cfg := config.Defaults()
	cfg.Models.Default = config.ModelSpec{Provider: "openai", Model: "test"}
	cfg.Review.MaxFiles = 10
	cfg.Review.MaxFilesPerRequest = 1
	cfg.Review.Concurrency = 10
	cfg.Review.IncludeFullFiles = false
	cfg.Review.RelatedContext = false
	client := llm.NewClientForTest(model, cfg.Models.Default)
	provider := &stubProvider{diff: raw.String()}
	engine := &Engine{Config: cfg, Roles: &llm.Roles{Review: client, Triage: client}, Provider: provider, FastReview: true, SkipTriage: true}

	report, err := engine.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if report.ReusableCoverage() {
		t.Fatal("a fast review with an omitted changed file claimed reusable coverage")
	}
	if provider.published == nil || !strings.Contains(provider.published.Summary, "Reviewed 10 of 11 files") || !strings.Contains(provider.published.Summary, "exceeded review.max_files") {
		t.Fatalf("file-limit receipt missing: %+v", provider.published)
	}
}

func TestFastReviewRanksFilesBeforeApplyingItsLimit(t *testing.T) {
	plain := file("a_plain.go", 2, 0)
	risky := file("internal/auth/session.go", 2, 2)
	files := []*diff.File{plain}
	for i := 0; i < 9; i++ {
		files = append(files, file(fmt.Sprintf("plain_%d.go", i), 2, 0))
	}
	files = append(files, risky)
	ordered := rankFiles(files)
	if got := ordered[0].Path; got != risky.Path {
		t.Fatalf("first ranked path = %q, want %q", got, risky.Path)
	}
	selected := ordered[:10]
	for _, f := range selected {
		if f.Path == risky.Path {
			return
		}
	}
	t.Fatal("risk-ranked file was cut by the binding ten-file limit")
}

func TestFastReviewSendsTheRankedFilesInThePrompt(t *testing.T) {
	// The unit test above pins rankFiles' output order. This one pins the
	// wiring: it fails if Review drops the rankFiles call or moves it after the
	// plan is built, because the binding cap would then select diff order and
	// the risky file would never reach the model.
	var raw strings.Builder
	// Eleven plain files come first in diff order, so a cap applied before
	// ranking would keep these and cut the risky file that sorts last by path.
	for i := 0; i < 11; i++ {
		fmt.Fprintf(&raw, "diff --git a/plain_%02d.go b/plain_%02d.go\n--- a/plain_%02d.go\n+++ b/plain_%02d.go\n@@ -0,0 +1,2 @@\n+package fast\n+var V%d = %d\n", i, i, i, i, i, i)
	}
	raw.WriteString("diff --git a/internal/auth/session.go b/internal/auth/session.go\n--- a/internal/auth/session.go\n+++ b/internal/auth/session.go\n@@ -0,0 +1,3 @@\n+package auth\n+func Session(v int) int { if v > 0 { return v }; return 0 }\n+var Current = 1\n")

	model := &scriptedLLM{fallback: `{"findings":[]}`}

	cfg := config.Defaults()
	cfg.Models.Default = config.ModelSpec{Provider: "openai", Model: "test"}
	cfg.Review.MaxFiles = 10
	cfg.Review.MaxFilesPerRequest = 1
	cfg.Review.Concurrency = 10
	cfg.Review.IncludeFullFiles = false
	cfg.Review.RelatedContext = false
	client := llm.NewClientForTest(model, cfg.Models.Default)
	provider := &stubProvider{diff: raw.String()}
	engine := &Engine{Config: cfg, Roles: &llm.Roles{Review: client, Triage: client}, Provider: provider, FastReview: true, FastLimit: 10, SkipTriage: true}

	report, err := engine.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if report.Plan.Files() != 10 {
		t.Fatalf("planned %d files, want the binding ten-file cap", report.Plan.Files())
	}
	var sentRisky bool
	for _, prompt := range model.prompts() {
		if strings.Contains(prompt, "internal/auth/session.go") {
			sentRisky = true
		}
	}
	if !sentRisky {
		t.Fatal("the risk-ranked file was not sent to the model; ranking did not reach the plan")
	}
	for _, prompt := range model.prompts() {
		if strings.Contains(prompt, "plain_10.go") {
			t.Fatal("a file the ranking cut was still sent to the model")
		}
	}
}

func TestFastReviewNeverProvidesReusableCoverageOrClearsThreads(t *testing.T) {
	provider := &resolvingProvider{incrementalProvider: incrementalProvider{
		stubProvider: stubProvider{diff: engineDiff},
		head:         "beef02",
		prior: &vcs.PriorReview{Head: "beef01", Comments: []vcs.PriorComment{
			{ID: 9, Path: "app.go", Line: 4, Fingerprint: "prior", Class: "correctness"},
		}},
	}}
	model := &scriptedLLM{fallback: `{"findings":[]}`}
	cfg := config.Defaults()
	cfg.Models.Default = config.ModelSpec{Provider: "openai", Model: "test"}
	cfg.Review.IncludeFullFiles = false
	cfg.Review.RelatedContext = false
	cfg.Review.Approve.Enabled = true
	client := llm.NewClientForTest(model, cfg.Models.Default)
	engine := &Engine{Config: cfg, Roles: &llm.Roles{Review: client, Triage: client}, Provider: provider, FastReview: true, SkipTriage: true}

	report, err := engine.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if report.ReusableCoverage() {
		t.Fatal("fast review must not provide an incremental baseline")
	}
	if len(provider.resolved) != 0 {
		t.Fatalf("fast review resolved standing threads: %v", provider.resolved)
	}
	if provider.published == nil || provider.published.Event != vcs.EventComment {
		t.Fatalf("fast review event = %+v, want COMMENT", provider.published)
	}
}

func TestFastReviewKeepsDuplicateDiffEntries(t *testing.T) {
	file := file("same.go", 2, 1)
	ordered := rankFiles([]*diff.File{file, file})
	if len(ordered) != 2 || ordered[0] != file || ordered[1] != file {
		t.Fatalf("ranked files = %#v, want both duplicate entries", ordered)
	}
}

func TestSkippedReviewNeverProvidesReusableCoverage(t *testing.T) {
	if (&Report{Skipped: "draft pull request"}).ReusableCoverage() {
		t.Fatal("a skipped review claimed reusable coverage")
	}
}

func TestFastReviewVerifiesCandidatesAgainstVisibleDiff(t *testing.T) {
	candidate := Finding{Path: "one.go", Line: 2, Severity: "warning", Class: "correctness", Title: "invented defect", Rationale: "An unseen caller might fail."}
	model := &scriptedLLM{fallback: mustJSON(t, Result{Findings: []Finding{candidate}}), byPrompt: map[string]string{"Check these untrusted candidate findings": "{\"findings\":[]}"}}
	cfg := config.Defaults()
	cfg.Models.Default = config.ModelSpec{Provider: "openai", Model: "test"}
	cfg.Review.IncludeFullFiles = false
	cfg.Review.RelatedContext = false
	client := llm.NewClientForTest(model, cfg.Models.Default)
	provider := &stubProvider{diff: "diff --git a/one.go b/one.go\n--- a/one.go\n+++ b/one.go\n@@ -0,0 +1,2 @@\n+package one\n+var Value = 1\n"}
	engine := &Engine{Config: cfg, Roles: &llm.Roles{Review: client, Triage: client}, Provider: provider, FastReview: true, SkipTriage: true}
	report, err := engine.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Findings) != 0 || model.callCount() != 2 || !report.PipelineComplete() {
		t.Fatalf("candidate verification: findings=%d calls=%d complete=%v", len(report.Findings), model.callCount(), report.PipelineComplete())
	}
}

func TestFastReviewRejectsMissingFindingsInVerification(t *testing.T) {
	candidate := Finding{Path: "one.go", Line: 2, Severity: "warning", Class: "correctness", Title: "invented defect", Rationale: "An unseen caller might fail."}
	model := &scriptedLLM{fallback: mustJSON(t, Result{Findings: []Finding{candidate}}), byPrompt: map[string]string{"Check these untrusted candidate findings": `{"summary":"No issues found."}`}}
	cfg := config.Defaults()
	cfg.Models.Default = config.ModelSpec{Provider: "openai", Model: "test"}
	cfg.Review.IncludeFullFiles = false
	cfg.Review.RelatedContext = false
	client := llm.NewClientForTest(model, cfg.Models.Default)
	engine := &Engine{Config: cfg, Roles: &llm.Roles{Review: client, Triage: client}, FastReview: true, SkipTriage: true}
	_, err := engine.analyzeBatchWith(t.Context(), client, "review", "", bundle.Batch{Entries: []bundle.Entry{{File: file("one.go", 2, 0)}}}, false)
	if err == nil || model.callCount() != 2 {
		t.Fatalf("invalid verification reply: error=%v calls=%d", err, model.callCount())
	}
}

func TestFastReviewReadsMoreThanTenChangedFiles(t *testing.T) {
	var raw strings.Builder
	for i := 0; i < 10; i++ {
		fmt.Fprintf(&raw, "diff --git a/f%02d.go b/f%02d.go\n--- a/f%02d.go\n+++ b/f%02d.go\n@@ -0,0 +1,2 @@\n+package fast\n+var V%d = %d\n", i, i, i, i, i, i)
	}
	raw.WriteString("diff --git a/internal/auth/session.go b/internal/auth/session.go\n--- a/internal/auth/session.go\n+++ b/internal/auth/session.go\n@@ -0,0 +1,3 @@\n+package auth\n+func Session(v int) int { if v > 0 { return v }; return 0 }\n+var Current = 1\n")
	model := &scriptedLLM{fallback: `{"findings":[]}`}
	cfg := config.Defaults()
	cfg.Models.Default = config.ModelSpec{Provider: "openai", Model: "test"}
	cfg.Review.MaxFiles = 1 << 30
	cfg.Review.MaxFilesPerRequest = 1
	cfg.Review.Concurrency = 10
	cfg.Review.IncludeFullFiles = false
	cfg.Review.RelatedContext = false
	client := llm.NewClientForTest(model, cfg.Models.Default)
	provider := &stubProvider{diff: raw.String()}
	engine := &Engine{Config: cfg, Roles: &llm.Roles{Review: client, Triage: client}, Provider: provider, FastReview: true, SkipTriage: true}

	report, err := engine.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if report.Plan.Files() != 11 || model.callCount() != 11 {
		t.Fatalf("reviewed %d files with %d calls, want 11", report.Plan.Files(), model.callCount())
	}
	if report.ReusableCoverage() {
		t.Fatal("a fast review with an omitted changed file claimed reusable coverage")
	}
	if provider.published == nil || !strings.Contains(provider.published.Summary, "Reviewed 11 files") {
		t.Fatalf("whole-change receipt missing: %+v", provider.published)
	}
}

// A full review stands in as coverage only when every skipped file was an ordinary exclusion. The
// answer comes from bundle.Skip.Ordinary, and each reason is checked here so the engine cannot keep
// a private list that drifts from it again.
func TestAFullReviewIsReusableCoverageOnlyWhenEverySkipWasOrdinary(t *testing.T) {
	reasons := []string{
		bundle.ReasonIgnored, bundle.ReasonGenerated, bundle.ReasonBinary, bundle.ReasonDeleted, bundle.ReasonNoChanges,
		bundle.ReasonFileLimit, bundle.ReasonUnavailable, bundle.ReasonTooLarge, bundle.ReasonOverBudget, bundle.ReasonNotText,
	}
	for _, reason := range reasons {
		skip := bundle.Skip{Path: "a", Reason: reason}
		report := &Report{Plan: &bundle.Plan{Skipped: []bundle.Skip{skip}}}
		if got := report.ReusableCoverage(); got != skip.Ordinary() {
			t.Errorf("a skip for %q: ReusableCoverage = %v, want %v", reason, got, skip.Ordinary())
		}
	}
	if !(&Report{Plan: &bundle.Plan{}}).ReusableCoverage() {
		t.Error("a full review with nothing skipped must be reusable coverage")
	}
}

// classifySkips words the receipt, and bundle.Skip.Ordinary decides coverage. They are separate
// questions, and the one reason they split on is ReasonNotText: a file that is not valid UTF-8 is
// routine on the receipt (nobody can act on it) but not ordinary for coverage, so a fast review
// that skipped one still errors. That was kept on purpose in #417: a file no reviewer could read is
// still a file nobody reviewed. Each row is pinned so moving a reason is a decision and not a side
// effect of editing one list.
func TestSkipReasonsAreClassifiedForTheReceiptAndForCoverageSeparately(t *testing.T) {
	for _, tc := range []struct {
		reason         string
		ordinary, hole bool
	}{
		{bundle.ReasonIgnored, true, false}, {bundle.ReasonGenerated, true, false}, {bundle.ReasonBinary, true, false},
		{bundle.ReasonDeleted, true, false}, {bundle.ReasonNoChanges, true, false},
		{bundle.ReasonFileLimit, false, true}, {bundle.ReasonUnavailable, false, true},
		{bundle.ReasonTooLarge, false, true}, {bundle.ReasonOverBudget, false, true},
		{bundle.ReasonNotText, false, false},
	} {
		skip := bundle.Skip{Path: "a", Reason: tc.reason}
		if got := skip.Ordinary(); got != tc.ordinary {
			t.Errorf("%q: Ordinary = %v, want %v", tc.reason, got, tc.ordinary)
		}
		_, unread := classifySkips(&Report{Plan: &bundle.Plan{Skipped: []bundle.Skip{skip}}})
		if (unread == 1) != tc.hole {
			t.Errorf("%q: classifySkips unread = %d, want hole %v", tc.reason, unread, tc.hole)
		}
	}
}

func TestFastReviewWithholdsLowConfidenceFindingsBeforeApplyingTheCap(t *testing.T) {
	// Mutation: drop the FastConfidenceFloor filter or apply it after FastLimit
	// and the 0.60 critical finding steals the single slot from the 0.85 warning.
	low, high := 0.60, 0.85
	findings := []Finding{
		{Path: "one.go", Line: 2, Severity: "critical", Class: "correctness", Title: "low confidence claim", Rationale: "Uncertain.", Confidence: &low},
		{Path: "one.go", Line: 2, Severity: "warning", Class: "correctness", Title: "solid warning", Rationale: "Confirmed in diff.", Confidence: &high},
		{Path: "one.go", Line: 2, Severity: "warning", Class: "correctness", Title: "unscored finding", Rationale: "No confidence field."},
	}
	model := &scriptedLLM{fallback: mustJSON(t, Result{Findings: findings})}
	cfg := config.Defaults()
	cfg.Models.Default = config.ModelSpec{Provider: "openai", Model: "test"}
	cfg.Review.IncludeFullFiles = false
	cfg.Review.RelatedContext = false
	client := llm.NewClientForTest(model, cfg.Models.Default)
	provider := &stubProvider{diff: "diff --git a/one.go b/one.go\n--- a/one.go\n+++ b/one.go\n@@ -0,0 +1,2 @@\n+package one\n+var Value = 1\n"}
	engine := &Engine{
		Config: cfg, Roles: &llm.Roles{Review: client, Triage: client}, Provider: provider,
		FastReview: true, FastLimit: 1, FastConfidenceFloor: 0.70, SkipTriage: true,
	}

	report, err := engine.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Findings) != 1 || report.Findings[0].Title != "solid warning" {
		t.Fatalf("findings = %+v, want only the 0.85 warning", report.Findings)
	}
	if report.OmittedFindings != 1 {
		t.Fatalf("omitted = %d, want 1 (the unscored finding, not the withheld one)", report.OmittedFindings)
	}
	if len(report.Overruled) != 1 || report.Overruled[0].Finding.Title != "low confidence claim" ||
		report.Overruled[0].Expert != "the fast-review filter" || !strings.Contains(report.Overruled[0].Reason, "0.60") {
		t.Fatalf("overruled = %+v, want the 0.60 finding disclosed by the fast-review filter", report.Overruled)
	}
}

func TestFastReviewReturnsEmptyWhenEveryFindingFallsBelowTheFloor(t *testing.T) {
	// Mutation: skip FastConfidenceFloor and the report publishes the low-confidence
	// finding instead of returning clean with a withheld disclosure.
	low := 0.55
	model := &scriptedLLM{fallback: mustJSON(t, Result{Findings: []Finding{
		{Path: "one.go", Line: 2, Severity: "warning", Class: "correctness", Title: "speculative claim", Rationale: "Uncertain.", Confidence: &low},
	}})}
	cfg := config.Defaults()
	cfg.Models.Default = config.ModelSpec{Provider: "openai", Model: "test"}
	cfg.Review.IncludeFullFiles = false
	cfg.Review.RelatedContext = false
	client := llm.NewClientForTest(model, cfg.Models.Default)
	provider := &stubProvider{diff: "diff --git a/one.go b/one.go\n--- a/one.go\n+++ b/one.go\n@@ -0,0 +1,2 @@\n+package one\n+var Value = 1\n"}
	engine := &Engine{
		Config: cfg, Roles: &llm.Roles{Review: client, Triage: client}, Provider: provider,
		FastReview: true, FastLimit: 10, FastConfidenceFloor: 0.70, SkipTriage: true,
	}

	report, err := engine.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Findings) != 0 || report.OmittedFindings != 0 {
		t.Fatalf("findings=%d omitted=%d, want 0 and 0", len(report.Findings), report.OmittedFindings)
	}
	if len(report.Overruled) != 1 || report.Overruled[0].Expert != "the fast-review filter" {
		t.Fatalf("overruled = %+v, want 1 withheld finding explaining the empty result", report.Overruled)
	}
}
