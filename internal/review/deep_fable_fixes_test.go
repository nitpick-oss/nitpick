package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	llms "github.com/nocturnium/llm-go-sdk/v6"

	"github.com/nitpick-oss/nitpick/internal/bundle"
	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/diff"
	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

func TestFullAndIncrementalOffBypassNarrowingEvenWithResumeEnabled(t *testing.T) {
	cases := []struct {
		name        string
		full        bool
		incremental bool
	}{
		{name: "full flag with resume", full: true, incremental: true},
		{name: "incremental off with resume", full: false, incremental: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prov := &incrementalProvider{
				stubProvider: stubProvider{diff: incrementalDiff},
				head:         "new-head",
				prior:        &vcs.PriorReview{Head: "old-head"},
				changed:      []string{"other.go"},
				ok:           true,
			}
			cfg := config.Defaults()
			cfg.Review.Incremental = tc.incremental
			client := llm.NewClientForTest(&scriptedLLM{byPrompt: map[string]string{
				"Review the following changes": mustJSON(t, Result{}),
			}}, config.ModelSpec{Provider: "test", Model: "m"})
			e := NewEngine(cfg, prov, nil, func(*config.Config) (*llm.Roles, error) {
				return &llm.Roles{Review: client, Triage: client, Validate: client}, nil
			}, nil)
			e.Resume = true
			e.Full = tc.full
			e.SkipTriage = true

			report, err := e.Review(t.Context(), vcs.Ref{})
			if err != nil {
				t.Fatal(err)
			}
			if report.Incremental != nil {
				t.Fatalf("report.Incremental = %+v, want nil (no narrowing)", report.Incremental)
			}
			if len(report.Files) != 2 {
				t.Fatalf("reviewed %d files (%v), want both files in full change", len(report.Files), report.Files.Paths())
			}
		})
	}
}

type concurrencyTrackingLLM struct {
	llms.LLM
	mu       sync.Mutex
	active   int32
	peak     int32
	hold     time.Duration
	findings []Finding
}

func (m *concurrencyTrackingLLM) Model() string           { return "test" }
func (m *concurrencyTrackingLLM) Provider() llms.Provider { return "test" }

func (m *concurrencyTrackingLLM) GenerateContent(_ context.Context, _ []llms.Message, _ ...llms.CallOption) (*llms.Response, error) {
	cur := atomic.AddInt32(&m.active, 1)
	m.mu.Lock()
	if cur > m.peak {
		m.peak = cur
	}
	m.mu.Unlock()
	time.Sleep(m.hold)
	atomic.AddInt32(&m.active, -1)

	raw, _ := json.Marshal(map[string]any{"findings": m.findings})
	return &llms.Response{
		ToolCalls: []llms.ToolCall{{
			ID:       "submit-1",
			Type:     "function",
			Function: &llms.FunctionCall{Name: submitFindings, Arguments: string(raw)},
		}},
		FinishReason: llms.FinishReasonToolCalls,
	}, nil
}

func TestDeepReviewBatchRespectsConfiguredConcurrency(t *testing.T) {
	model := &concurrencyTrackingLLM{hold: 40 * time.Millisecond}
	client := llm.NewClientForTest(model, config.ModelSpec{Provider: "test", Model: "m"})
	cfg := config.Defaults()
	cfg.Review.Concurrency = 1
	cfg.Review.Deep.Agents = []string{config.DeepAgentGeneral, config.DeepAgentSecurity}
	cfg.Review.Deep.CoverageSweep = false
	cfg.Review.Deep.Critique = false

	e := NewEngine(cfg, &stubProvider{diff: engineDiff}, nil, func(*config.Config) (*llm.Roles, error) {
		return &llm.Roles{Review: client}, nil
	}, nil)
	e.Roles = &llm.Roles{Review: client}
	e.Deep = true
	e.RepoRoot = appRepo(t)
	e.deepNotes = newDeepNotes()

	msgs := []llms.Message{
		{Role: llms.RoleSystem, Content: "system"},
		{Role: llms.RoleUser, Content: "diff"},
	}
	b := bundle.Batch{Entries: []bundle.Entry{{File: &diff.File{Path: "app.go"}}}}
	_, outcome := e.deepReviewBatch(t.Context(), client, msgs, "", b, "", "security diff", true, []string{"correctness", "security"})
	if !outcome.reviewed {
		t.Fatal("deepReviewBatch did not review the batch")
	}
	if model.peak != 1 {
		t.Fatalf("peak concurrent agent calls = %d, want 1 (review.concurrency)", model.peak)
	}
}

func TestDeepForcedSubmissionStepsUpToTurnCapAfterLengthCutoff(t *testing.T) {
	fs := confident(twoFindings(), 0.9)
	reviewer := &deepLLM{
		general: []llms.Response{
			{
				ToolCalls: []llms.ToolCall{{
					ID:       "cut-submit",
					Type:     "function",
					Function: &llms.FunctionCall{Name: submitFindings, Arguments: `{"findings":[{"path":"app.go"`},
				}},
				FinishReason: llms.FinishReasonLength,
			},
		},
		security: []llms.Response{submit(t, nil)},
		forcedReplies: []llms.Response{
			{FinishReason: llms.FinishReasonLength},
			submit(t, fs[:1]),
		},
		grades: gradeAll(t, "proven"),
	}
	e, _ := deepEngine(t, reviewer, appRepo(t))
	e.Config.Review.Deep.Agents = []string{config.DeepAgentGeneral}
	e.Config.Review.Deep.MaxTokens = 0
	e.Config.Review.Deep.MaxTurns = 4
	e.Config.Review.Deep.CoverageSweep = false

	report, err := e.Review(t.Context(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Findings) != 1 {
		t.Fatalf("findings = %d, want 1 salvaged via second forced rung", len(report.Findings))
	}
	wantCaps := []int{compactForcedOffMaxTokens, deepTurnMaxTokens}
	if len(reviewer.forcedMaxTokens) != len(wantCaps) || reviewer.forcedMaxTokens[0] != wantCaps[0] || reviewer.forcedMaxTokens[1] != wantCaps[1] {
		t.Fatalf("forced max tokens = %v, want %v", reviewer.forcedMaxTokens, wantCaps)
	}
}

func TestCrossChunkConsolidationPreservesSurvivorsWithoutReapplyingCritiqueGate(t *testing.T) {
	// Build >16 findings across 2 files so deepCritique splits into 2 chunks
	// and triggers cross-chunk consolidation on survivors from both chunks.
	var findings []Finding
	for i := 1; i <= 10; i++ {
		findings = append(findings, Finding{
			Path:       "a.go",
			Line:       i * 20,
			Class:      "correctness",
			Severity:   "error",
			Title:      fmt.Sprintf("Bug A%d", i),
			Rationale:  fmt.Sprintf("Distinct defect A%d", i),
			Confidence: floatPtr(0.9),
		})
	}
	for i := 1; i <= 10; i++ {
		findings = append(findings, Finding{
			Path:       "b.go",
			Line:       i * 20,
			Class:      "correctness",
			Severity:   "error",
			Title:      fmt.Sprintf("Bug B%d", i),
			Rationale:  fmt.Sprintf("Distinct defect B%d", i),
			Confidence: floatPtr(0.9),
		})
	}

	var calls atomic.Int32
	model := &fnLLM{fn: func(_ context.Context, msgs []llms.Message, _ ...llms.CallOption) (*llms.Response, error) {
		n := calls.Add(1)
		// First two calls are chunk critiques: accept 1 survivor from chunk 1
		// and 2 survivors from chunk 2 (one distinct, one duplicate of chunk 1).
		if n <= 2 {
			user := msgs[len(msgs)-1].Content
			var grades []critiqueGrade
			if strings.Contains(user, "Bug A1") {
				for i := 1; i <= 10; i++ {
					ev := "unsupported"
					if i == 1 {
						ev = "proven"
					}
					grades = append(grades, critiqueGrade{Number: i, Evidence: ev, Impact: "high", Reason: "chunk 1"})
				}
			} else {
				for i := 1; i <= 10; i++ {
					ev := "unsupported"
					if i <= 2 {
						ev = "proven"
					}
					grades = append(grades, critiqueGrade{Number: i, Evidence: ev, Impact: "high", Reason: "chunk 2"})
				}
			}
			raw, _ := json.Marshal(map[string]any{"grades": grades})
			return &llms.Response{
				ToolCalls: []llms.ToolCall{{
					ID:       fmt.Sprintf("g-%d", n),
					Type:     "function",
					Function: &llms.FunctionCall{Name: submitGrades, Arguments: string(raw)},
				}},
			}, nil
		}
		// Consolidation call on the 3 survivors:
		// [1] graded plausible/low (would fail full critique),
		// [2] omitted completely (would be withheld by full critique),
		// [3] marked duplicate_of 1 (should merge into [1] preserving site).
		dup := 1
		grades := []critiqueGrade{
			{Number: 1, Evidence: "plausible", Impact: "low", Reason: "already passed chunk 1"},
			{Number: 3, Evidence: "proven", Impact: "high", DuplicateOf: &dup, Reason: "same root cause in b.go"},
		}
		raw, _ := json.Marshal(map[string]any{"grades": grades})
		return &llms.Response{
			ToolCalls: []llms.ToolCall{{
				ID:       "consolidate",
				Type:     "function",
				Function: &llms.FunctionCall{Name: submitGrades, Arguments: string(raw)},
			}},
		}, nil
	}}

	cfg := config.Defaults()
	cfg.Review.Concurrency = 1
	client := llm.NewClientForTest(model, config.ModelSpec{Provider: "test", Model: "m"})
	e := NewEngine(cfg, &stubProvider{}, nil, func(*config.Config) (*llm.Roles, error) {
		return &llm.Roles{Review: client}, nil
	}, nil)
	e.Roles = &llm.Roles{Review: client}
	e.Deep = true

	kept, withheld, failed := e.deepCritique(t.Context(), findings, &bundle.Plan{})
	if failed != nil {
		t.Fatalf("unexpected critique failure: %+v", failed)
	}
	if len(kept) != 2 {
		t.Fatalf("kept = %d (%+v), want 2 (survivors [1] and [2] preserved while [3] merged)", len(kept), kept)
	}
	if !strings.Contains(kept[0].Rationale, "(also at `b.go:40`)") || len(kept[0].RelatedLocations) != 1 || kept[0].RelatedLocations[0] != "b.go:40" {
		t.Fatalf("survivor did not record cross-chunk duplicate site concisely: rationale=%q related=%v", kept[0].Rationale, kept[0].RelatedLocations)
	}
	if len(withheld) == 0 {
		t.Fatal("expected withheld entries for chunk rejects and merged duplicate")
	}
}

type failingFileProvider struct {
	stubProvider
	err error
}

func (p *failingFileProvider) Name() string { return "github" }

func (p *failingFileProvider) FileContent(context.Context, vcs.Ref, string) ([]byte, error) {
	return nil, p.err
}

func TestRepoToolsReadReportsLookupFailureDistinctlyFromMissingFile(t *testing.T) {
	transient := newRepoTools("", &failingFileProvider{err: errors.New("429 rate limited")}, vcs.Ref{Head: "abc123"})
	gotTransient := transient.read(t.Context(), "pkg/missing_or_throttled.go", 1, 20)
	if strings.HasPrefix(gotTransient, "no such file:") {
		t.Fatalf("transient provider error reported as missing file: %q", gotTransient)
	}
	if !strings.Contains(gotTransient, "lookup failed") {
		t.Fatalf("transient provider error = %q, want lookup failed notice", gotTransient)
	}

	notFound := newRepoTools("", &failingFileProvider{err: vcs.ErrNotFound}, vcs.Ref{Head: "abc123"})
	gotMissing := notFound.read(t.Context(), "pkg/really_missing.go", 1, 20)
	if !strings.HasPrefix(gotMissing, "no such file:") {
		t.Fatalf("ErrNotFound = %q, want no such file", gotMissing)
	}
}

func TestHeuristicDedupePreservesDistantAndCrossFileSites(t *testing.T) {
	sameFile := []Finding{
		{Path: "service.go", Line: 20, Class: "correctness", Severity: "error", Title: "Missing nil check on user before dereference", Rationale: "Panics when user is nil.", Confidence: floatPtr(0.9)},
		{Path: "service.go", Line: 220, Class: "correctness", Severity: "error", Title: "Missing nil check on order before dereference", Rationale: "Panics when order is nil.", Confidence: floatPtr(0.85)},
	}
	kept, _ := deepDedupeWithThresholds(sameFile, deepSameLineOverlap, deepNearTextThreshold)
	if len(kept) != 1 || !strings.Contains(kept[0].Rationale, "(also at `service.go:220`)") || len(kept[0].RelatedLocations) != 1 || kept[0].RelatedLocations[0] != "service.go:220" {
		t.Fatalf("same-file heuristic dedupe dropped distant site: kept=%+v", kept)
	}

	// Post-critique heuristic merge when the later finding outranks the earlier grade.
	crossFile := []Finding{
		{Path: "a.go", Line: 10, Class: "correctness", Severity: "error", Title: "Unchecked error returned by Close drops flush failure", Rationale: "Closing the writer without checking the error loses buffered writes.", Confidence: floatPtr(0.9)},
		{Path: "b.go", Line: 80, Class: "correctness", Severity: "error", Title: "Unchecked error returned by Close drops flush failure", Rationale: "Closing the writer without checking the error loses buffered writes.", Confidence: floatPtr(0.88)},
	}
	grades := []critiqueGrade{
		{Number: 0, Evidence: "proven", Impact: "medium", Reason: "confirmed"},
		{Number: 1, Evidence: "proven", Impact: "high", Reason: "confirmed high impact"},
	}
	postKept, _, _ := applyNormalizedGradesFor(crossFile, grades, false)
	if len(postKept) != 1 || !strings.Contains(postKept[0].Rationale, "(also at `a.go:10`)") || len(postKept[0].RelatedLocations) != 1 || postKept[0].RelatedLocations[0] != "a.go:10" {
		t.Fatalf("post-critique heuristic merge dropped replaced site: kept=%+v", postKept)
	}
}

func TestIsDeepMultiAgentReflectsActualCompletedAgents(t *testing.T) {
	model := &concurrencyTrackingLLM{}
	client := llm.NewClientForTest(model, config.ModelSpec{Provider: "test", Model: "m"})
	cfg := config.Defaults()
	cfg.Review.Deep.Agents = []string{config.DeepAgentGeneral, config.DeepAgentSecurity}
	cfg.Review.Deep.CoverageSweep = false
	cfg.Review.Deep.Critique = false

	e := NewEngine(cfg, &stubProvider{diff: engineDiff}, nil, func(*config.Config) (*llm.Roles, error) {
		return &llm.Roles{Review: client}, nil
	}, nil)
	e.Roles = &llm.Roles{Review: client}
	e.Deep = true
	e.RepoRoot = appRepo(t)
	e.deepNotes = newDeepNotes()

	// Before any batch runs, falls back to configured agent count.
	if !e.isDeepMultiAgent() {
		t.Fatal("expected config fallback to report multi-agent before batches run")
	}
	msgs := []llms.Message{
		{Role: llms.RoleSystem, Content: "system"},
		{Role: llms.RoleUser, Content: "diff"},
	}
	b := bundle.Batch{Entries: []bundle.Entry{{File: &diff.File{Path: "app.go"}}}}

	// Security skipped (hasSec=false): only general runs, so solo thresholds apply.
	_, outcome := e.deepReviewBatch(t.Context(), client, msgs, "", b, "", "", false, []string{"correctness"})
	if !outcome.reviewed {
		t.Fatal("deepReviewBatch did not review solo batch")
	}
	if e.isDeepMultiAgent() {
		t.Fatal("expected solo agent threshold when only 1 agent completed")
	}

	// Security included (hasSec=true): both agents complete, so multi-agent applies.
	_, outcome = e.deepReviewBatch(t.Context(), client, msgs, "", b, "", "security diff", true, []string{"correctness", "security"})
	if !outcome.reviewed {
		t.Fatal("deepReviewBatch did not review multi-agent batch")
	}
	if !e.isDeepMultiAgent() {
		t.Fatal("expected multi-agent threshold when 2 agents completed")
	}
}

func TestDeepSelectSortsBeforeLowPriorityCapAfterInPlaceGradePromotion(t *testing.T) {
	// Two duplicates at [0] (info, conf 0.90) and [2] (nit, conf 0.80) plus
	// an unrelated info finding at [1] (info, conf 0.85).
	// If [2] (nit) outranks [0] on critique grade and replaces unique[0] in place,
	// without re-sorting before capLowPriority(1), the nit at index 0 would
	// take the single low-priority slot and drop the higher-severity info at [1].
	findings := []Finding{
		{Path: "a.go", Line: 10, Class: "style", Severity: "info", Title: "Redundant mutex lock around immutable field", Rationale: "Immutable field needs no lock.", Confidence: floatPtr(0.90)},
		{Path: "other.go", Line: 50, Class: "style", Severity: "info", Title: "Missing timeout on outbound HTTP client", Rationale: "Default client has no timeout.", Confidence: floatPtr(0.85)},
		{Path: "a.go", Line: 11, Class: "style", Severity: "nit", Title: "Redundant mutex lock around immutable field", Rationale: "Immutable field needs no lock when reading.", Confidence: floatPtr(0.80)},
	}
	model := &fnLLM{fn: func(_ context.Context, _ []llms.Message, _ ...llms.CallOption) (*llms.Response, error) {
		grades := []critiqueGrade{
			{Number: 1, Evidence: "proven", Impact: "medium", Reason: "ok"},
			{Number: 2, Evidence: "proven", Impact: "medium", Reason: "ok"},
			{Number: 3, Evidence: "proven", Impact: "high", Reason: "stronger explanation"},
		}
		raw, _ := json.Marshal(map[string]any{"grades": grades})
		return &llms.Response{
			ToolCalls: []llms.ToolCall{{
				ID:       "g1",
				Type:     "function",
				Function: &llms.FunctionCall{Name: submitGrades, Arguments: string(raw)},
			}},
		}, nil
	}}
	cfg := config.Defaults()
	cfg.Review.Deep.Agents = []string{config.DeepAgentGeneral}
	cfg.Review.Deep.CoverageSweep = false
	cfg.Review.Deep.LowPriorityCap = 1
	client := llm.NewClientForTest(model, config.ModelSpec{Provider: "test", Model: "m"})
	e := NewEngine(cfg, &stubProvider{}, nil, func(*config.Config) (*llm.Roles, error) {
		return &llm.Roles{Review: client}, nil
	}, nil)
	e.Roles = &llm.Roles{Review: client}
	e.Deep = true

	kept, _, stages := e.deepSelect(t.Context(), findings, &bundle.Plan{})
	if len(stages) != 0 {
		t.Fatalf("unexpected stage failures: %+v", stages)
	}
	if len(kept) != 1 || kept[0].Path != "other.go" {
		t.Fatalf("kept = %+v, want higher-severity info finding in other.go rather than nit", kept)
	}
}

func TestNormalizeModelGradesClearsZeroDuplicateSentinelInZeroBasedReply(t *testing.T) {
	// Schema instructs: "omit or set to 0 when distinct". When a 0-based reply
	// sets duplicate_of: 0 on grade 0 as well as grade 1, 0 is the "distinct"
	// sentinel and must not merge finding 1 into finding 0.
	sentinel := normalizeModelGrades([]critiqueGrade{
		{Number: 0, Evidence: "proven", Impact: "high", DuplicateOf: ptrInt(0), Reason: "distinct bug A"},
		{Number: 1, Evidence: "proven", Impact: "high", DuplicateOf: ptrInt(0), Reason: "distinct bug B"},
	}, 2)
	if sentinel[0].DuplicateOf != nil || sentinel[1].DuplicateOf != nil {
		t.Fatalf("zero sentinel was not cleared: %+v", sentinel)
	}

	// Legitimate 0-based duplicate pointing to finding 0 (where grade 0 omits
	// duplicate_of) remains intact.
	realDup := normalizeModelGrades([]critiqueGrade{
		{Number: 0, Evidence: "proven", Impact: "high", Reason: "bug A"},
		{Number: 1, Evidence: "proven", Impact: "high", DuplicateOf: ptrInt(0), Reason: "same as 0"},
	}, 2)
	if realDup[1].DuplicateOf == nil || *realDup[1].DuplicateOf != 0 {
		t.Fatalf("legitimate 0-based duplicate_of=0 was lost: %+v", realDup)
	}
}

type fnLLM struct {
	llms.LLM
	fn func(context.Context, []llms.Message, ...llms.CallOption) (*llms.Response, error)
}

func (f *fnLLM) Model() string           { return "test" }
func (f *fnLLM) Provider() llms.Provider { return "test" }

func (f *fnLLM) GenerateContent(ctx context.Context, msgs []llms.Message, opts ...llms.CallOption) (*llms.Response, error) {
	return f.fn(ctx, msgs, opts...)
}

func floatPtr(v float64) *float64 { return &v }
func ptrInt(v int) *int           { return &v }
