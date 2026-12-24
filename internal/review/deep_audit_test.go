package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	llms "github.com/nocturnium/llm-go-sdk/v6"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

// splitSubmission files each finding in its own submit_findings call of one
// reply, as models that call tools in parallel do.
func splitSubmission(t *testing.T, fs []Finding) llms.Response {
	t.Helper()
	var out llms.Response
	for i, f := range fs {
		call := submit(t, []Finding{f}).ToolCalls[0]
		call.ID = fmt.Sprintf("s%d", i)
		out.ToolCalls = append(out.ToolCalls, call)
	}
	return out
}

func TestADeepAgentThatSplitsItsFindingsAcrossSubmitCallsKeepsThemAll(t *testing.T) {
	split := splitSubmission(t, confident(twoFindings(), 0.9))
	for name, reviewer := range map[string]*deepLLM{
		"in an ordinary turn":    {general: []llms.Response{split}},
		"in a forced submission": {general: []llms.Response{{Content: "done"}}, forcedReplies: []llms.Response{split}},
		"beside a malformed call": {general: []llms.Response{{ToolCalls: slices.Concat(
			split.ToolCalls[:1], unparsed().ToolCalls, split.ToolCalls[1:])}}},
	} {
		t.Run(name, func(t *testing.T) {
			e, _ := deepEngine(t, reviewer, appRepo(t))
			e.Config.Review.Deep.Agents = []string{config.DeepAgentGeneral}
			e.Config.Review.Deep.Critique = false
			report, err := e.Review(context.Background(), vcs.Ref{})
			if err != nil {
				t.Fatal(err)
			}
			if got := titles(report); len(got) != 2 {
				t.Errorf("findings = %v, want the finding from each submit call", got)
			}
		})
	}
}

// With no other agent configured, skipping security would report a batch
// nobody read as a clean one.
func TestASecurityOnlyDeepReviewStillReadsABatchOfTestFiles(t *testing.T) {
	reviewer := &deepLLM{security: []llms.Response{submit(t, nil)}}
	e, _ := deepEngine(t, reviewer, appRepo(t))
	e.Config.Review.Deep.Agents = []string{config.DeepAgentSecurity}
	e.Provider = &stubProvider{diff: "diff --git a/tests/test_auth.py b/tests/test_auth.py\n--- a/tests/test_auth.py\n+++ b/tests/test_auth.py\n@@ -1 +1,2 @@\n x = 1\n+y = 2\n"}
	report, err := e.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if reviewer.turns[config.DeepAgentSecurity] != 1 || !strings.Contains(reviewer.userPrompts[config.DeepAgentSecurity], "tests/test_auth.py") {
		t.Errorf("security turns = %d over %q, want the batch read once", reviewer.turns[config.DeepAgentSecurity], reviewer.userPrompts[config.DeepAgentSecurity])
	}
	if len(report.Findings) != 0 || len(report.Stages) != 0 {
		t.Errorf("findings %v, stages %v; want an earned silence", titles(report), report.Stages)
	}
}

// An operator who sets review.deep explicitly gives both commands one
// configuration, so only the engine's mode tells their answers apart.
func TestACompactReviewAnswerIsNotReplayedToAResumedDeepReview(t *testing.T) {
	reviewer := &deepLLM{
		general:  []llms.Response{submit(t, nil)},
		security: []llms.Response{submit(t, nil)},
	}
	provider := &incrementalProvider{stubProvider: stubProvider{diff: engineDiff}, head: "abcdef"}
	e := resumeEngine(t, &scriptedLLM{fallback: `{"findings":[]}`}, provider)
	e.Roles.Review = llm.NewClientForTest(reviewer, e.Config.Models.Default)
	e.Config.Review.Deep.Prompts = config.DeepPromptsNitpick
	e.Config.Review.Deep.CoverageSweep = false
	e.RepoRoot = appRepo(t)
	e.Deep, e.CompactDeep = true, true
	run := func() *Report {
		t.Helper()
		report, err := e.Review(context.Background(), vcs.Ref{})
		if err != nil {
			t.Fatal(err)
		}
		provider.prior = &vcs.PriorReview{Progress: provider.published.Progress}
		return report
	}
	run()
	if again := run(); again.ReusedRequests == 0 {
		t.Fatal("the compact answer was not saved, so the mode flip proves nothing")
	}
	before := reviewer.turns[config.DeepAgentGeneral]
	e.CompactDeep = false
	if report := run(); report.ReusedRequests != 0 || reviewer.turns[config.DeepAgentGeneral] == before {
		t.Errorf("reused %d requests, want a live deep review after a compact one", report.ReusedRequests)
	}
}

func gradeReply(t *testing.T, grades ...critiqueGrade) llms.Response {
	t.Helper()
	return llms.Response{ToolCalls: []llms.ToolCall{{ID: "g", Type: llms.ToolTypeFunction,
		Function: &llms.FunctionCall{Name: submitGrades, Arguments: mustJSONAny(t, map[string]any{"grades": grades})}}}}
}

func TestAGradeForACommentThatDoesNotExistDoesNotShiftTheOthers(t *testing.T) {
	fs := apart([]Finding{finding("real", "error", 0.9), finding("wrong", "error", 0.9)})
	e := critiqueEngine(t, &deepLLM{critiqueReplies: []llms.Response{gradeReply(t,
		critiqueGrade{Number: 1, Evidence: "proven", Impact: "high", Reason: "shown"},
		critiqueGrade{Number: 2, Evidence: "unsupported", Impact: "low", Reason: "guarded"},
		critiqueGrade{Number: 3, Evidence: "proven", Impact: "high", Reason: "no such comment"},
	)}})
	kept, withheld, failed := e.deepCritique(context.Background(), fs, nil)
	if got := keptTitles(kept); failed != nil || !slices.Equal(got, []string{"real"}) {
		t.Errorf("kept = %v, stage %+v; want each verdict on its own finding", got, failed)
	}
	if len(withheld) != 1 || !strings.Contains(withheld[0].Reason, "guarded") {
		t.Errorf("withheld = %+v, want the wrong finding under its own grade", withheld)
	}
}

func TestAnIncompleteCritiqueIsAskedAgainOnAResumedRun(t *testing.T) {
	fs := apart([]Finding{finding("first", "error", 0.9), finding("second", "error", 0.9)})
	proven := func(n int) critiqueGrade {
		return critiqueGrade{Number: n, Evidence: "proven", Impact: "high", Reason: "shown"}
	}
	outage := errors.New("upstream 503")
	e := critiqueEngine(t, &deepLLM{
		critiqueReplies: []llms.Response{gradeReply(t, proven(1)), {}, {},
			gradeReply(t, proven(1), proven(2)), gradeReply(t, proven(1), proven(2))},
		critiqueErrs: []error{nil, outage, outage},
	})
	e.progress = &reviewProgress{current: map[string]json.RawMessage{}}
	if kept, _, _ := e.deepCritique(context.Background(), fs, nil); len(kept) != 1 {
		t.Fatalf("kept %d on the first run, want only the graded finding", len(kept))
	}
	if len(e.progress.current) != 0 {
		t.Error("an incomplete critique was saved to the checkpoint")
	}
	e.progress = &reviewProgress{prior: e.progress.current, current: map[string]json.RawMessage{}}
	if kept, _, _ := e.deepCritique(context.Background(), fs, nil); len(kept) != 2 {
		t.Errorf("kept = %v on the resumed run, want the outage's missing grade asked for again", keptTitles(kept))
	}
	e.progress = &reviewProgress{prior: e.progress.current, current: map[string]json.RawMessage{}}
	if _, _, _ = e.deepCritique(context.Background(), fs, nil); e.progress.reused != 1 {
		t.Errorf("reused = %d, want the complete critique served from the checkpoint", e.progress.reused)
	}

	// Checkpoints written before incomplete critiques stopped being saved.
	old := map[string]json.RawMessage{}
	for key := range e.progress.current {
		old[key] = json.RawMessage(`[{"number":0,"evidence":"proven","impact":"high","reason":"shown"}]`)
	}
	e.progress = &reviewProgress{prior: old, current: map[string]json.RawMessage{}}
	if kept, _, _ := e.deepCritique(context.Background(), fs, nil); len(old) != 1 || len(kept) != 2 || e.progress.reused != 0 {
		t.Errorf("kept %d and reused %d from an incomplete checkpoint, want a live critique", len(kept), e.progress.reused)
	}
}

// Chunks are packed by file, so without a new sort the cap spends its slots
// on whichever file came first.
func TestTheLowPriorityCapKeepsTheHighestRankedFindingsAcrossCritiqueChunks(t *testing.T) {
	var fs []Finding
	for i := range deepCritiqueMaxChunkFindings {
		f := finding(fmt.Sprintf("alpha%d", i), "nit", 0.80)
		f.Path, f.Line = "a.go", 100*(i+1)
		fs = append(fs, f)
	}
	// An error in a.go puts that file's group ahead of the info finding.
	fs[0].Severity = "error"
	info := finding("omega", "info", 0.95)
	info.Path = "b.go"
	fs = append(fs, info)

	all := func(n int) llms.Response {
		var gs []critiqueGrade
		for i := range n {
			gs = append(gs, critiqueGrade{Number: i + 1, Evidence: "proven", Impact: "high", Reason: "shown"})
		}
		return gradeReply(t, gs...)
	}
	e := critiqueEngine(t, &deepLLM{critiqueReplies: []llms.Response{all(deepCritiqueMaxChunkFindings), all(1)}})
	e.Config.Review.Concurrency = 1
	e.Config.Review.Deep.LowPriorityCap = 1
	kept, _, stages := e.deepSelect(context.Background(), fs, nil)
	if got := keptTitles(kept); len(stages) != 0 || !slices.Equal(got, []string{"alpha0", "omega"}) {
		t.Errorf("kept = %v, stages %v; want the info finding ahead of every nit", got, stages)
	}
}

func TestAPlausibleGradeWithheldBeforeConsolidationSaysWhichBarItMissed(t *testing.T) {
	fs := apart([]Finding{finding("unsure", "error", 0.60), finding("minor", "info", 0.90)})
	_, withheld, _ := applyGradesFor(fs, []critiqueGrade{
		{Number: 1, Evidence: "plausible", Impact: "high", Reason: "r"},
		{Number: 2, Evidence: "plausible", Impact: "high", Reason: "r"},
	}, true)
	if len(withheld) != 2 || !strings.Contains(withheld[0].Reason, "confidence 0.60 below 0.65") || !strings.Contains(withheld[1].Reason, "below warning severity") {
		t.Errorf("withheld = %+v, want the confidence bar and the severity bar named", withheld)
	}
}
