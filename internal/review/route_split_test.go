package review

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/bundle"
	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/diff"
	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/vcs"
	llms "github.com/nocturnium/llm-go-sdk/v6"
)

func entries(tokens ...int) bundle.Batch {
	b := bundle.Batch{}
	for i, n := range tokens {
		b.Entries = append(b.Entries, bundle.Entry{File: &diff.File{Path: string(rune('a'+i)) + ".go"}, Tokens: n})
		b.Tokens += n
	}
	return b
}

func TestHalvesCutAtTheTokenMidpointAndNeverLeaveASideEmpty(t *testing.T) {
	for name, tc := range map[string]struct {
		tokens     []int
		left, rite int
	}{
		"even":            {[]int{10, 10, 10, 10}, 2, 2},
		"one heavy first": {[]int{90, 5, 5}, 1, 2},
		"one heavy last":  {[]int{5, 5, 90}, 2, 1},
		"two":             {[]int{1, 1}, 1, 1},
		"all in one half": {[]int{100, 1}, 1, 1},
	} {
		l, r := halves(entries(tc.tokens...))
		if len(l.Entries) != tc.left || len(r.Entries) != tc.rite {
			t.Errorf("%s: split %d/%d, want %d/%d", name, len(l.Entries), len(r.Entries), tc.left, tc.rite)
		}
		if l.Tokens+r.Tokens != entries(tc.tokens...).Tokens {
			t.Errorf("%s: halves lose tokens", name)
		}
	}
	if splittable(entries(5)) {
		t.Error("a single file has nothing to halve")
	}
	design := entries(5, 5)
	design.DesignTask = "task"
	if splittable(design) {
		t.Error("a design assessment is one indivisible request")
	}
}

// tooMuchLLM cannot answer a request that names both files, as a model whose
// output cap a long batch overran cannot, and answers each file on its own.
type tooMuchLLM struct {
	mu     sync.Mutex
	whole  int
	byFile int
}

func (m *tooMuchLLM) GenerateContent(_ context.Context, msgs []llms.Message, _ ...llms.CallOption) (*llms.Response, error) {
	var b strings.Builder
	for _, msg := range msgs {
		b.WriteString(msg.Content)
	}
	text := b.String()
	m.mu.Lock()
	defer m.mu.Unlock()
	if strings.Contains(text, "triaging findings") {
		return &llms.Response{Content: `{"summary":"","verdicts":[],"dropped":[]}`}, nil
	}
	if strings.Contains(text, "a.go") && strings.Contains(text, "b.go") {
		m.whole++
		return &llms.Response{Content: "the answer ran out of room and was cut mid"}, nil
	}
	m.byFile++
	return &llms.Response{Content: `{"findings":[]}`}, nil
}

func (m *tooMuchLLM) Stream(context.Context, []llms.Message, ...llms.CallOption) (<-chan llms.StreamChunk, error) {
	return nil, nil
}
func (m *tooMuchLLM) Provider() llms.Provider { return "scripted" }
func (m *tooMuchLLM) Model() string           { return "scripted" }

const splitDiff = `diff --git a/a.go b/a.go
--- a/a.go
+++ b/a.go
@@ -0,0 +1,2 @@
+package app
+var A = 1
diff --git a/b.go b/b.go
--- a/b.go
+++ b/b.go
@@ -0,0 +1,2 @@
+package app
+var B = 1
`

func TestABatchTheModelCannotAnswerWholeIsReviewedInHalvesNotDropped(t *testing.T) {
	model := &tooMuchLLM{}
	e := newEngine(t, &scriptedLLM{}, &stubProvider{diff: splitDiff}, func(c *config.Config) {
		c.Review.TokenBudgetPerRequest = 1_000_000
	})
	e.Roles.Review = llm.NewClientForTest(model, e.Config.Models.Default)

	report, err := e.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if model.whole == 0 {
		t.Fatal("the files were never sent together, so this test did not exercise the split")
	}
	if len(report.Incomplete) != 0 {
		t.Errorf("files left unreviewed after halving: %v", report.Incomplete)
	}
	if model.byFile < 2 {
		t.Errorf("single-file requests = %d, want one per half", model.byFile)
	}
}

// hunkyFile is one file whose diff has a hunk per marker, so a model can be
// scripted to refuse any request that names more than one of them.
func hunkyFile(markers ...string) bundle.Batch {
	f := &diff.File{Path: "big.go", Kind: diff.ChangeModified}
	for i, m := range markers {
		f.Hunks = append(f.Hunks, diff.Hunk{
			NewStart: 10*i + 1, NewLines: 1,
			Lines: []diff.Line{{Kind: diff.LineAdded, NewLine: 10*i + 1, Content: "var " + m + " = 1"}},
		})
	}
	e := bundle.Entry{File: f, Tokens: 100}
	return bundle.Batch{Entries: []bundle.Entry{e}, Tokens: 100}
}

func TestALoneFileSplitsOnlyWhereItsDiffHasTwoHunks(t *testing.T) {
	if splittable(hunkyFile("A")) {
		t.Error("a one-hunk file is the smallest request there is")
	}
	if !splittable(hunkyFile("A", "B")) {
		t.Error("a two-hunk file should split between its hunks")
	}
	design := hunkyFile("A", "B")
	design.DesignTask = "task"
	if splittable(design) {
		t.Error("a design assessment stays one request however many hunks it has")
	}
	src := hunkyFile("A", "B")
	src.Entries[0].SourceOnly = true
	if splittable(src) {
		t.Error("supporting source has no diff to cut")
	}
}

func TestHalvingALoneFileKeepsEveryHunkExactlyOnce(t *testing.T) {
	for name, markers := range map[string][]string{
		"two":   {"A", "B"},
		"three": {"A", "B", "C"},
		"five":  {"A", "B", "C", "D", "E"},
	} {
		l, r := halves(hunkyFile(markers...))
		var got []string
		for _, side := range []bundle.Batch{l, r} {
			if len(side.Entries) != 1 || len(side.Entries[0].File.Hunks) == 0 {
				t.Fatalf("%s: a half is empty or lost its file: %+v", name, side)
			}
			if side.Entries[0].File.Path != "big.go" {
				t.Errorf("%s: half names %q", name, side.Entries[0].File.Path)
			}
			for _, h := range side.Entries[0].File.Hunks {
				got = append(got, strings.TrimSuffix(strings.TrimPrefix(h.Lines[0].Content, "var "), " = 1"))
			}
			if side.Tokens <= 0 || side.Tokens != side.Entries[0].Tokens {
				t.Errorf("%s: half tokens %d vs entry %d", name, side.Tokens, side.Entries[0].Tokens)
			}
		}
		if strings.Join(got, ",") != strings.Join(markers, ",") {
			t.Errorf("%s: halves hold %v, want %v in order", name, got, markers)
		}
	}
}

func TestHalvingALoneFileLeavesTheOriginalDiffUntouched(t *testing.T) {
	b := hunkyFile("A", "B", "C")
	halves(b)
	if n := len(b.Entries[0].File.Hunks); n != 3 {
		t.Errorf("halving rewrote the caller's file: %d hunks left, want 3", n)
	}
}

// refusesTwoHunks cannot answer a request that carries both A and B, and
// answers any request with one of them.
type refusesTwoHunks struct {
	mu     sync.Mutex
	whole  int
	single int
}

func (m *refusesTwoHunks) GenerateContent(_ context.Context, msgs []llms.Message, _ ...llms.CallOption) (*llms.Response, error) {
	var b strings.Builder
	for _, msg := range msgs {
		b.WriteString(msg.Content)
	}
	text := b.String()
	m.mu.Lock()
	defer m.mu.Unlock()
	if strings.Contains(text, "triaging findings") {
		return &llms.Response{Content: `{"summary":"","verdicts":[],"dropped":[]}`}, nil
	}
	if strings.Contains(text, "var A") && strings.Contains(text, "var B") {
		m.whole++
		return &llms.Response{Content: "", FinishReason: llms.FinishReasonLength}, nil
	}
	m.single++
	return &llms.Response{Content: `{"findings":[]}`}, nil
}

func (m *refusesTwoHunks) Stream(context.Context, []llms.Message, ...llms.CallOption) (<-chan llms.StreamChunk, error) {
	return nil, nil
}
func (m *refusesTwoHunks) Provider() llms.Provider { return "scripted" }
func (m *refusesTwoHunks) Model() string           { return "scripted" }

const twoHunkDiff = `diff --git a/big.go b/big.go
--- a/big.go
+++ b/big.go
@@ -1,2 +1,3 @@
 package app
+var A = 1
 var X = 0
@@ -40,2 +41,3 @@
 var Y = 0
+var B = 1
 var Z = 0
`

func TestALoneFileTheModelCannotAnswerWholeIsReviewedByHunkNotDropped(t *testing.T) {
	model := &refusesTwoHunks{}
	e := newEngine(t, &scriptedLLM{}, &stubProvider{diff: twoHunkDiff}, func(c *config.Config) {
		c.Review.TokenBudgetPerRequest = 1_000_000
	})
	e.Roles.Review = llm.NewClientForTest(model, e.Config.Models.Default)

	report, err := e.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if model.whole == 0 {
		t.Fatal("the file was never sent whole, so this test did not exercise the split")
	}
	if len(report.Incomplete) != 0 {
		t.Errorf("a file left unreviewed after halving by hunk: %v", report.Incomplete)
	}
	if model.single < 2 {
		t.Errorf("per-hunk requests = %d, want one per half", model.single)
	}
}

// A file with one hunk cannot be cut smaller. Zero findings from it would read
// as clean, so it has to be reported as not reviewed.
func TestAOneHunkFileTheModelCannotAnswerIsReportedUnreviewedNotClean(t *testing.T) {
	model := &refusesEverything{}
	e := newEngine(t, &scriptedLLM{}, &stubProvider{diff: oneHunkDiff}, func(c *config.Config) {
		c.Review.TokenBudgetPerRequest = 1_000_000
	})
	e.Roles.Review = llm.NewClientForTest(model, e.Config.Models.Default)

	report, err := e.Review(context.Background(), vcs.Ref{})
	if err == nil && len(report.Incomplete) == 0 {
		t.Fatal("an unanswerable single-hunk file produced a clean report")
	}
}

type refusesEverything struct{}

func (refusesEverything) GenerateContent(context.Context, []llms.Message, ...llms.CallOption) (*llms.Response, error) {
	return &llms.Response{Content: "", FinishReason: llms.FinishReasonLength}, nil
}
func (refusesEverything) Stream(context.Context, []llms.Message, ...llms.CallOption) (<-chan llms.StreamChunk, error) {
	return nil, nil
}
func (refusesEverything) Provider() llms.Provider { return "scripted" }
func (refusesEverything) Model() string           { return "scripted" }

const oneHunkDiff = `diff --git a/one.go b/one.go
--- a/one.go
+++ b/one.go
@@ -1,2 +1,3 @@
 package app
+var A = 1
 var X = 0
`

func TestALargeSingleHunkFileSplitsIntoValidLinePreservingHalves(t *testing.T) {
	const totalLines = 120
	lines := make([]diff.Line, totalLines)
	for i := range totalLines {
		content := fmt.Sprintf("x_%d = %d", i+1, i+1)
		if i+1 == 60 {
			content = ""
		}
		lines[i] = diff.Line{Kind: diff.LineAdded, NewLine: i + 1, Content: content}
	}
	f := &diff.File{
		Path: "scripts/large_new_file.py",
		Kind: diff.ChangeAdded,
		Hunks: []diff.Hunk{{
			OldStart: 0, OldLines: 0,
			NewStart: 1, NewLines: totalLines,
			Lines: lines,
		}},
	}
	b := bundle.Batch{Entries: []bundle.Entry{{File: f, Tokens: 5000}}, Tokens: 5000}
	if !splittable(b) {
		t.Fatal("a 120-line single-hunk added file must be splittable")
	}

	left, right := halves(b)
	lh, rh := left.Entries[0].File.Hunks[0], right.Entries[0].File.Hunks[0]
	if lh.OldStart != 0 || lh.OldLines != 0 || rh.OldStart != 0 || rh.OldLines != 0 {
		t.Errorf("added-file old header corrupted: left=(%d,%d) right=(%d,%d)",
			lh.OldStart, lh.OldLines, rh.OldStart, rh.OldLines)
	}
	if lh.NewStart != 1 || lh.NewLines != 60 || rh.NewStart != 61 || rh.NewLines != 60 {
		t.Errorf("new headers = left(%d,%d) right(%d,%d), want (1,60) and (61,60)",
			lh.NewStart, lh.NewLines, rh.NewStart, rh.NewLines)
	}
	var gotNums []int
	for _, h := range []diff.Hunk{lh, rh} {
		for _, l := range h.Lines {
			gotNums = append(gotNums, l.NewLine)
		}
	}
	if len(gotNums) != totalLines {
		t.Fatalf("combined lines = %d, want %d", len(gotNums), totalLines)
	}
	for i, n := range gotNums {
		if n != i+1 {
			t.Fatalf("line %d has NewLine=%d, want %d", i, n, i+1)
		}
	}
	if len(b.Entries[0].File.Hunks[0].Lines) != totalLines {
		t.Error("halving mutated the original hunk")
	}

	// End-to-end: a model that hits the output cap on the whole 120-line added
	// file answers both halves cleanly and leaves nothing unreviewed.
	var diffBuf strings.Builder
	diffBuf.WriteString("diff --git a/scripts/large_new_file.py b/scripts/large_new_file.py\n")
	diffBuf.WriteString("new file mode 100644\n--- /dev/null\n+++ b/scripts/large_new_file.py\n")
	fmt.Fprintf(&diffBuf, "@@ -0,0 +1,%d @@\n", totalLines)
	for i := range totalLines {
		fmt.Fprintf(&diffBuf, "+x_%d = %d\n", i+1, i+1)
	}
	model := &refusesLargeSingleHunk{}
	e := newEngine(t, &scriptedLLM{}, &stubProvider{diff: diffBuf.String()}, func(c *config.Config) {
		c.Review.TokenBudgetPerRequest = 1_000_000
	})
	e.Roles.Review = llm.NewClientForTest(model, e.Config.Models.Default)

	report, err := e.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if model.whole == 0 || model.halves < 2 || len(report.Incomplete) != 0 {
		t.Fatalf("whole=%d halves=%d incomplete=%v, want whole>0, halves>=2, incomplete=0",
			model.whole, model.halves, report.Incomplete)
	}
}

type refusesLargeSingleHunk struct {
	mu     sync.Mutex
	whole  int
	halves int
}

func (m *refusesLargeSingleHunk) GenerateContent(_ context.Context, msgs []llms.Message, _ ...llms.CallOption) (*llms.Response, error) {
	var b strings.Builder
	for _, msg := range msgs {
		b.WriteString(msg.Content)
	}
	text := b.String()
	m.mu.Lock()
	defer m.mu.Unlock()
	if strings.Contains(text, "triaging findings") {
		return &llms.Response{Content: `{"summary":"","verdicts":[],"dropped":[]}`}, nil
	}
	if strings.Contains(text, "x_1 = 1") && strings.Contains(text, "x_120 = 120") {
		m.whole++
		return &llms.Response{Content: "", FinishReason: llms.FinishReasonLength}, nil
	}
	m.halves++
	return &llms.Response{Content: `{"findings":[]}`}, nil
}

func (m *refusesLargeSingleHunk) Stream(context.Context, []llms.Message, ...llms.CallOption) (<-chan llms.StreamChunk, error) {
	return nil, nil
}
func (m *refusesLargeSingleHunk) Provider() llms.Provider { return "scripted" }
func (m *refusesLargeSingleHunk) Model() string           { return "scripted" }

func TestHalvingLargeWindowedSingleFileShrinksTokensProportionally(t *testing.T) {
	const totalLines = 4000
	var fileBody strings.Builder
	for i := 1; i <= totalLines; i++ {
		fmt.Fprintf(&fileBody, "const value_%04d = %d // padding text to make each source line realistic length\n", i, i)
	}
	hunkLines := []int{200, 600, 1000, 1400, 1800, 2200, 2600, 3000, 3400, 3800}
	var hunks []diff.Hunk
	for _, ln := range hunkLines {
		hunks = append(hunks, diff.Hunk{
			OldStart: ln, OldLines: 1, NewStart: ln, NewLines: 1,
			Lines: []diff.Line{{Kind: diff.LineAdded, NewLine: ln, Content: fmt.Sprintf("const value_%04d = %d", ln, ln)}},
		})
	}
	f := &diff.File{Path: "big.cpp", Kind: diff.ChangeModified, Hunks: hunks}
	entry := bundle.Entry{File: f, Content: fileBody.String(), Truncated: false}
	bundle.NarrowEntry(&entry, 150)
	if !entry.Truncated {
		t.Fatal("fixture must start as a windowed entry")
	}
	estimator := llms.DefaultTokenEstimator()
	entry.Tokens = estimator.EstimateTokens(bundle.Render(entry))
	parent := bundle.Batch{Entries: []bundle.Entry{entry}, Tokens: entry.Tokens}

	left, right := halves(parent)
	limit := parent.Tokens * maxSplitTokenRatioPct / 100
	if left.Tokens > limit || right.Tokens > limit {
		t.Fatalf("split did not shrink proportionally: parent=%d left=%d right=%d (limit=%d)",
			parent.Tokens, left.Tokens, right.Tokens, limit)
	}
	if strings.Contains(left.Entries[0].Content, "value_3800") {
		t.Error("left half duplicated context from right half's hunks")
	}
	if strings.Contains(right.Entries[0].Content, "value_0200") {
		t.Error("right half duplicated context from left half's hunks")
	}
}

func TestSplitChildrenDisableReasoningAndRespectMaxDepth(t *testing.T) {
	var hunks []diff.Hunk
	for i := range 32 {
		ln := i*50 + 10
		hunks = append(hunks, diff.Hunk{
			NewStart: ln, NewLines: 1,
			Lines: []diff.Line{{Kind: diff.LineAdded, NewLine: ln, Content: fmt.Sprintf("var k_%d = %d", i, i)}},
		})
	}
	f := &diff.File{Path: "deep.go", Kind: diff.ChangeModified, Hunks: hunks}
	entry := bundle.Entry{File: f, Tokens: 1000}
	batch := bundle.Batch{Entries: []bundle.Entry{entry}, Tokens: 1000}

	recorder := &alwaysLengthCapLLM{}
	e := newEngine(t, &scriptedLLM{}, &stubProvider{}, func(c *config.Config) {
		c.Review.TokenBudgetPerRequest = 1_000_000
	})
	c := llm.NewClientForTest(recorder, e.Config.Models.Default)
	e.Roles.Review = c

	_, err := e.reviewHalves(context.Background(), c, "", batch)
	if err == nil {
		t.Fatal("expected error when every split child fails")
	}
	if recorder.calls == 0 {
		t.Fatal("expected split child calls")
	}
	if recorder.reasoningNotOff > 0 {
		t.Errorf("split children sent %d calls without reasoning disabled", recorder.reasoningNotOff)
	}
	// With 32 hunks and maxSplitDepth=4, recursion halts at depth 4 (distinct
	// split sizes 16, 8, 4, 2 hunks) rather than descending to 1-hunk leaves.
	if len(recorder.uniqueBodies) != maxSplitDepth {
		t.Errorf("distinct split requests = %d, want %d (maxSplitDepth)", len(recorder.uniqueBodies), maxSplitDepth)
	}
}

type alwaysLengthCapLLM struct {
	mu              sync.Mutex
	calls           int
	reasoningNotOff int
	uniqueBodies    map[string]bool
}

func (m *alwaysLengthCapLLM) GenerateContent(_ context.Context, msgs []llms.Message, opts ...llms.CallOption) (*llms.Response, error) {
	applied := llms.ApplyOptions(opts...)
	var body string
	for _, msg := range msgs {
		if msg.Role == llms.RoleUser {
			body = msg.Content
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	if m.uniqueBodies == nil {
		m.uniqueBodies = map[string]bool{}
	}
	m.uniqueBodies[body] = true
	if applied.Reasoning == nil || applied.Reasoning.Enabled == nil || *applied.Reasoning.Enabled {
		m.reasoningNotOff++
	}
	return &llms.Response{Content: "", FinishReason: llms.FinishReasonLength}, nil
}

func (m *alwaysLengthCapLLM) Stream(context.Context, []llms.Message, ...llms.CallOption) (<-chan llms.StreamChunk, error) {
	return nil, nil
}
func (m *alwaysLengthCapLLM) Provider() llms.Provider { return "scripted" }
func (m *alwaysLengthCapLLM) Model() string           { return "scripted" }

const twoFileWithHunksDiff = `diff --git a/ok.go b/ok.go
--- a/ok.go
+++ b/ok.go
@@ -0,0 +1,2 @@
+package app
+var OK = 1
diff --git a/big.go b/big.go
--- a/big.go
+++ b/big.go
@@ -1,2 +1,3 @@
 package app
+var A = 1
 var X = 0
@@ -40,2 +41,3 @@
 var Y = 0
+var B = 1
 var Z = 0
`

func TestNotaryResumeReusesRecordedSplitDecisionAndSkipsFailedParent(t *testing.T) {
	// Run 1: ok.go succeeds; big.go parent fails at length cap, left half
	// succeeds, right half fails on run 1 so progress captures the parent's
	// split decision plus the left leaf.
	run1 := &resumableSplitLLM{failRight: true}
	provider1 := &incrementalProvider{stubProvider: stubProvider{diff: twoFileWithHunksDiff}, head: "abc123"}
	e1 := newEngine(t, &scriptedLLM{}, provider1, func(c *config.Config) {
		c.Review.MaxFilesPerRequest = 1
		c.Review.TokenBudgetPerRequest = 1_000_000
		c.Review.Incremental = true
	})
	e1.Resume = true
	e1.Roles.Review = llm.NewClientForTest(run1, e1.Config.Models.Default)

	rep1, err := e1.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatalf("run1: %v", err)
	}
	if run1.parentCalls == 0 {
		t.Fatal("run1 never attempted parent batch")
	}
	if len(rep1.Progress) == 0 {
		t.Fatal("run1 produced no progress snapshot")
	}

	// Run 2: resume with the saved progress snapshot; parent must not be called
	// again, left leaf is reused from cache, and only right leaf runs live.
	run2 := &resumableSplitLLM{failRight: false}
	provider2 := &incrementalProvider{
		stubProvider: stubProvider{diff: twoFileWithHunksDiff},
		head:         "abc123",
		prior:        &vcs.PriorReview{Progress: rep1.Progress},
	}
	e2 := newEngine(t, &scriptedLLM{}, provider2, func(c *config.Config) {
		c.Review.MaxFilesPerRequest = 1
		c.Review.TokenBudgetPerRequest = 1_000_000
		c.Review.Incremental = true
	})
	e2.Resume = true
	e2.Roles.Review = llm.NewClientForTest(run2, e2.Config.Models.Default)

	rep2, err := e2.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatalf("run2: %v", err)
	}
	if len(rep2.Incomplete) != 0 {
		t.Fatalf("run2 incomplete = %v, want 0", rep2.Incomplete)
	}
	if run2.parentCalls != 0 {
		t.Errorf("resumed run called failed parent %d times, want 0", run2.parentCalls)
	}
	if run2.leftCalls != 0 {
		t.Errorf("resumed run re-executed cached left half %d times, want 0", run2.leftCalls)
	}
	if run2.rightCalls != 1 {
		t.Errorf("resumed run right half calls = %d, want 1", run2.rightCalls)
	}
}

type resumableSplitLLM struct {
	mu          sync.Mutex
	failRight   bool
	parentCalls int
	leftCalls   int
	rightCalls  int
}

func (m *resumableSplitLLM) GenerateContent(_ context.Context, msgs []llms.Message, _ ...llms.CallOption) (*llms.Response, error) {
	var b strings.Builder
	for _, msg := range msgs {
		b.WriteString(msg.Content)
	}
	text := b.String()
	m.mu.Lock()
	defer m.mu.Unlock()
	if strings.Contains(text, "triaging findings") {
		return &llms.Response{Content: `{"summary":"","verdicts":[],"dropped":[]}`}, nil
	}
	hasA := strings.Contains(text, "var A")
	hasB := strings.Contains(text, "var B")
	if !hasA && !hasB {
		return &llms.Response{Content: `{"findings":[]}`}, nil
	}
	if hasA && hasB {
		m.parentCalls++
		return &llms.Response{Content: "", FinishReason: llms.FinishReasonLength}, nil
	}
	if hasA {
		m.leftCalls++
		return &llms.Response{Content: `{"findings":[]}`}, nil
	}
	m.rightCalls++
	if m.failRight {
		return &llms.Response{Content: "", FinishReason: llms.FinishReasonLength}, nil
	}
	return &llms.Response{Content: `{"findings":[]}`}, nil
}

func (m *resumableSplitLLM) Stream(context.Context, []llms.Message, ...llms.CallOption) (<-chan llms.StreamChunk, error) {
	return nil, nil
}
func (m *resumableSplitLLM) Provider() llms.Provider { return "scripted" }
func (m *resumableSplitLLM) Model() string           { return "scripted" }

func TestNotarySessionResumesRecordedSplitWithoutRepeatingParent(t *testing.T) {
	store := fileStore(t)

	run1 := &resumableSplitLLM{failRight: true}
	e1 := newEngine(t, &scriptedLLM{}, &stubProvider{diff: twoFileWithHunksDiff}, func(c *config.Config) {
		c.Review.MaxFilesPerRequest = 1
		c.Review.TokenBudgetPerRequest = 1_000_000
	})
	e1.Notary = store
	e1.NotarySource = "ci"
	e1.Roles.Review = llm.NewClientForTest(run1, e1.Config.Models.Default)

	if _, err := e1.Review(context.Background(), vcs.Ref{}); err != nil {
		t.Fatalf("run1: %v", err)
	}
	if run1.parentCalls == 0 {
		t.Fatal("run1 never attempted parent batch")
	}

	run2 := &resumableSplitLLM{failRight: false}
	e2 := newEngine(t, &scriptedLLM{}, &stubProvider{diff: twoFileWithHunksDiff}, func(c *config.Config) {
		c.Review.MaxFilesPerRequest = 1
		c.Review.TokenBudgetPerRequest = 1_000_000
	})
	e2.Notary = store
	e2.NotarySource = "ci"
	e2.Roles.Review = llm.NewClientForTest(run2, e2.Config.Models.Default)

	rep2, err := e2.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatalf("run2: %v", err)
	}
	if len(rep2.Incomplete) != 0 {
		t.Fatalf("run2 incomplete = %v, want 0", rep2.Incomplete)
	}
	if run2.parentCalls != 0 {
		t.Errorf("notary-resumed run called failed parent %d times, want 0", run2.parentCalls)
	}
	if run2.leftCalls != 0 {
		t.Errorf("notary-resumed run re-executed cached left half %d times, want 0", run2.leftCalls)
	}
	if run2.rightCalls != 1 {
		t.Errorf("notary-resumed run right half calls = %d, want 1", run2.rightCalls)
	}
}
