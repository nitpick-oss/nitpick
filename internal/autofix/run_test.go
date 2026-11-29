package autofix

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/fix"
)

type world struct {
	files map[string]string

	mu        sync.Mutex
	modelCall []fix.Request
	verifies  int
	verdicts  []Verdict // consumed one per Verify; the last repeats
	model     func(r fix.Request) (fix.Result, error)
	agent     func(r fix.Request) (fix.Result, error)
	agentRuns int
}

func (w *world) deps() Deps {
	return Deps{
		Guards: DefaultGuards(),
		Read: func(_ context.Context, p string) (string, error) {
			c, ok := w.files[p]
			if !ok {
				return "", errors.New("no such file")
			}
			return c, nil
		},
		Model: func(_ context.Context, r fix.Request) (fix.Result, error) {
			w.mu.Lock()
			w.modelCall = append(w.modelCall, r)
			w.mu.Unlock()
			if w.model == nil {
				return fix.Result{}, nil
			}
			return w.model(r)
		},
		Agent: func(_ context.Context, r fix.Request) (fix.Result, error) {
			w.mu.Lock()
			w.agentRuns++
			w.mu.Unlock()
			if w.agent == nil {
				return fix.Result{}, nil
			}
			return w.agent(r)
		},
		Verify: func(_ context.Context, _ map[string]string) (Verdict, error) {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.verifies++
			if len(w.verdicts) == 0 {
				return Verdict{Ran: true, Passed: true}, nil
			}
			v := w.verdicts[0]
			if len(w.verdicts) > 1 {
				w.verdicts = w.verdicts[1:]
			}
			return v, nil
		},
	}
}

func suggest(path string, line int, replacement string) Candidate {
	return Candidate{
		Finding:  fix.Finding{Path: path, Line: line, Fingerprint: fmt.Sprintf("fp-%s-%d-%s", path, line, replacement), Body: "Title\n\n```suggestion\n" + replacement + "\n```\n"},
		Severity: "error", Class: "bug",
	}
}

func plain(path string, line int) Candidate {
	return Candidate{Finding: fix.Finding{Path: path, Line: line, Fingerprint: fmt.Sprintf("fp-%s-%d", path, line), Body: "A finding with no suggestion"}, Severity: "error", Class: "bug"}
}

func run(t *testing.T, w *world, p Policy, cands ...Candidate) Report {
	t.Helper()
	rep, err := Run(context.Background(), p, cands, nil, w.deps())
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func TestWithNothingSelectedThePassSaysSoAndChangesNothing(t *testing.T) {
	rep := run(t, &world{}, Policy{})
	if rep.Outcome != NoneSelected || len(rep.Edits) != 0 || rep.Why == "" {
		t.Errorf("report = %+v, want none selected with a reason", rep)
	}
}

func TestASuggestionIsAppliedWithoutAModelAndProposedWhenTheChecksPass(t *testing.T) {
	w := &world{files: map[string]string{"a.go": "package a\n\nvar x = 1\n"}}
	rep := run(t, w, Policy{}, suggest("a.go", 3, "var x = 2"))
	if rep.Outcome != Proposed || !rep.Checked || rep.Edits["a.go"] != "package a\n\nvar x = 2\n" {
		t.Fatalf("report = %+v", rep)
	}
	if len(rep.Fixed) != 1 || rep.Fixed[0].By != "suggestion" || len(rep.Unfixed) != 0 {
		t.Errorf("fixed %+v unfixed %+v", rep.Fixed, rep.Unfixed)
	}
	if len(w.modelCall) != 0 {
		t.Error("a suggestion needed no model, and one was called")
	}
}

func TestAMultiLineSuggestionReplacesTheLinesItsCommentSpans(t *testing.T) {
	w := &world{files: map[string]string{"a.go": "l1\nl2\nl3\nl4\n"}}
	c := suggest("a.go", 3, "X")
	c.StartLine = 2
	rep := run(t, w, Policy{}, c)
	if rep.Edits["a.go"] != "l1\nX\nl4\n" {
		t.Errorf("edits = %q", rep.Edits["a.go"])
	}
}

func TestSeveralSuggestionsInOneFileAreAppliedBottomFirstSoLineNumbersHold(t *testing.T) {
	w := &world{files: map[string]string{"a.go": "l1\nl2\nl3\nl4\n"}}
	// The upper one adds a line; applied first it would move the lower one.
	upper := suggest("a.go", 1, "L1\nL1b")
	lower := suggest("a.go", 4, "L4")
	rep := run(t, w, Policy{}, upper, lower)
	if rep.Edits["a.go"] != "L1\nL1b\nl2\nl3\nL4\n" || len(rep.Fixed) != 2 {
		t.Errorf("edits = %q fixed %d", rep.Edits["a.go"], len(rep.Fixed))
	}
}

func TestTwoSuggestionsForTheSameLinesCannotBothBeApplied(t *testing.T) {
	w := &world{files: map[string]string{"a.go": "l1\nl2\n"}}
	rep := run(t, w, Policy{}, suggest("a.go", 2, "first"), suggest("a.go", 2, "second"))
	if len(rep.Fixed) != 1 || len(rep.Unfixed) != 1 || !strings.Contains(rep.Unfixed[0].Reason, "overlap") {
		t.Fatalf("fixed %+v unfixed %+v, want one fixed and one refused for overlap", rep.Fixed, rep.Unfixed)
	}
}

func TestASuggestionThatDoesNotFitTheFileIsReportedAndTheOthersStillApply(t *testing.T) {
	w := &world{files: map[string]string{"a.go": "l1\nl2\n", "b.go": "x\n"}}
	rep := run(t, w, Policy{}, suggest("a.go", 99, "nope"), suggest("b.go", 1, "y"))
	if rep.Outcome != Proposed || rep.Edits["b.go"] != "y\n" || len(rep.Edits) != 1 {
		t.Errorf("report = %+v", rep)
	}
	if len(rep.Unfixed) != 1 || !strings.Contains(rep.Unfixed[0].Reason, "does not fit") {
		t.Errorf("unfixed = %+v", rep.Unfixed)
	}
}

func TestAFileThatCannotBeReadMakesItsFindingUnfixedAndNotAnError(t *testing.T) {
	w := &world{files: map[string]string{"b.go": "x\n"}}
	rep := run(t, w, Policy{}, suggest("gone.go", 1, "y"), suggest("b.go", 1, "z"))
	if rep.Outcome != Proposed || len(rep.Unfixed) != 1 || !strings.Contains(rep.Unfixed[0].Reason, "could not be read") {
		t.Errorf("report = %+v", rep)
	}
}

func TestWithoutAnyCheckAnAutomaticFixIsRejectedAndOneThatAllowsItIsNotChecked(t *testing.T) {
	w := &world{files: map[string]string{"a.go": "x\n"}}
	d := w.deps()
	d.Verify = nil
	rep, err := Run(context.Background(), Policy{}, []Candidate{suggest("a.go", 1, "y")}, nil, d)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Outcome != Rejected || len(rep.Edits) != 0 || len(rep.Fixed) != 0 || len(rep.Unfixed) != 1 || !strings.Contains(rep.Why, "checks are required") {
		t.Fatalf("report = %+v, want it rejected because no check could be run", rep)
	}
	off := false
	rep, err = Run(context.Background(), Policy{RequireChecks: &off}, []Candidate{suggest("a.go", 1, "y")}, nil, d)
	if err != nil || rep.Outcome != Proposed || rep.Checked {
		t.Errorf("report = %+v %v, want proposed and not checked", rep, err)
	}
}

func TestAChecksThatCouldNotRunIsNotAPass(t *testing.T) {
	w := &world{files: map[string]string{"a.go": "x\n"}, verdicts: []Verdict{{Ran: false}}}
	rep := run(t, w, Policy{}, suggest("a.go", 1, "y"))
	if rep.Outcome != Rejected {
		t.Fatalf("outcome = %s, want rejected: unavailable checks are not passing checks", rep.Outcome)
	}
}

func TestAChangeThatFailsTheChecksIsRejectedAndNeverProposed(t *testing.T) {
	w := &world{files: map[string]string{"a.go": "x\n"}, verdicts: []Verdict{{Ran: true, Passed: false, Detail: "a.go:1: broken"}}}
	rep := run(t, w, Policy{}, suggest("a.go", 1, "y"))
	if rep.Outcome != Rejected || len(rep.Edits) != 0 || len(rep.Fixed) != 0 {
		t.Fatalf("report = %+v", rep)
	}
	if len(rep.Unfixed) != 1 || !strings.Contains(rep.Unfixed[0].Reason, "checks failed") {
		t.Errorf("unfixed = %+v, want the reason to say the checks failed", rep.Unfixed)
	}
}

func TestAGuardRefusesAChangeToAWorkflowAndTheRestOfThePassGoesAhead(t *testing.T) {
	w := &world{files: map[string]string{".github/workflows/ci.yml": "on: push\n", "a.go": "x\n"}}
	rep := run(t, w, Policy{}, suggest(".github/workflows/ci.yml", 1, "on: [push, pull_request]"), suggest("a.go", 1, "y"))
	if rep.Outcome != Proposed {
		t.Fatalf("outcome = %s", rep.Outcome)
	}
	if _, touched := rep.Edits[".github/workflows/ci.yml"]; touched {
		t.Fatal("a workflow file is in the proposal")
	}
	if rep.Edits["a.go"] != "y\n" {
		t.Errorf("the allowed change was dropped with the refused one: %v", rep.Edits)
	}
	if len(rep.Unfixed) != 1 || !strings.Contains(rep.Unfixed[0].Reason, "refused") {
		t.Errorf("unfixed = %+v", rep.Unfixed)
	}
}

func TestAGuardOnTheWholeChangeDropsOnlyTheFilesBeyondTheLimitAndSaysSo(t *testing.T) {
	files := map[string]string{}
	var cands []Candidate
	for i := 0; i < 4; i++ {
		name := fmt.Sprintf("f%d.go", i)
		files[name] = "x\n"
		cands = append(cands, suggest(name, 1, "y"))
	}
	w := &world{files: files}
	d := w.deps()
	d.Guards.MaxFiles = 3
	rep, err := Run(context.Background(), Policy{}, cands, nil, d)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Outcome != Proposed || len(rep.Edits) != 3 {
		t.Fatalf("want exactly the 3 files the limit allows, got %d: %+v", len(rep.Edits), rep.Outcome)
	}
	if v := d.Guards.Check(rep.Before, rep.Edits); v != nil {
		t.Errorf("the proposed change still breaks the guards: %v", v)
	}
	if len(rep.Fixed) != 3 || len(rep.Unfixed) != 1 || !strings.Contains(rep.Unfixed[0].Reason, "refused") {
		t.Errorf("fixed %d unfixed %+v, want 3 fixed and one refused with a reason", len(rep.Fixed), rep.Unfixed)
	}
}

func TestTheSetLevelLimitOnChangedLinesIsEnforcedAcrossFiles(t *testing.T) {
	files := map[string]string{}
	var cands []Candidate
	for i := 0; i < 3; i++ {
		name := fmt.Sprintf("f%d.go", i)
		files[name] = "x\n"
		cands = append(cands, suggest(name, 1, "y"))
	}
	w := &world{files: files}
	d := w.deps()
	d.Guards.MaxChangedLines = 4
	rep, err := Run(context.Background(), Policy{}, cands, nil, d)
	if err != nil {
		t.Fatal(err)
	}
	if v := d.Guards.Check(rep.Before, rep.Edits); v != nil {
		t.Fatalf("the proposed change breaks the line limit: %v", v)
	}
	if len(rep.Edits) == 3 {
		t.Errorf("all three files went through a limit that three cannot satisfy")
	}
}

func TestAFindingWithNoSuggestionIsLeftAloneWhenTheModelIsNotEnabled(t *testing.T) {
	w := &world{files: map[string]string{"a.go": "x\n"}}
	rep := run(t, w, Policy{}, plain("a.go", 1))
	if rep.Outcome != NothingFixable || len(w.modelCall) != 0 {
		t.Fatalf("report = %+v, model calls %d", rep, len(w.modelCall))
	}
	if len(rep.Unfixed) != 1 || !strings.Contains(rep.Unfixed[0].Reason, "model is not enabled") {
		t.Errorf("unfixed = %+v", rep.Unfixed)
	}
}

func modelWrites(content string) func(fix.Request) (fix.Result, error) {
	return func(r fix.Request) (fix.Result, error) {
		edits := map[string]string{}
		for p := range r.Files {
			edits[p] = content
		}
		return fix.Result{Edits: edits}, nil
	}
}

func TestTheModelFixesWhatCarriesNoSuggestionAndTheChecksRunOnceOnTheWholeChange(t *testing.T) {
	w := &world{files: map[string]string{"a.go": "x\n", "b.go": "p\n"}, model: modelWrites("fixed\n")}
	rep := run(t, w, Policy{UseModel: true}, suggest("b.go", 1, "q"), plain("a.go", 1))
	if rep.Outcome != Proposed || rep.Edits["a.go"] != "fixed\n" || rep.Edits["b.go"] != "q\n" {
		t.Fatalf("report = %+v", rep)
	}
	by := map[string]string{}
	for _, it := range rep.Fixed {
		by[it.Candidate.Finding.Path] = it.By
	}
	if by["a.go"] != "model" || by["b.go"] != "suggestion" {
		t.Errorf("who fixed what: %v", by)
	}
	if w.verifies != 1 || rep.Attempts != 1 {
		t.Errorf("%d verifications and %d attempts, want 1 and 1: the checks were run again on a change they had just passed", w.verifies, rep.Attempts)
	}
	if len(w.modelCall) != 1 || len(w.modelCall[0].Findings) != 1 || w.modelCall[0].Findings[0].Path != "a.go" {
		t.Errorf("the model was asked about %+v, want only the finding with no suggestion", w.modelCall)
	}
	if _, given := w.modelCall[0].Files["b.go"]; given {
		t.Error("the model was given a file that only a suggestion changed")
	}
}

func TestAFailedCheckSendsItsOutputBackToTheModelAndASecondTrySucceeds(t *testing.T) {
	w := &world{
		files:    map[string]string{"a.go": "x\n"},
		verdicts: []Verdict{{Ran: true, Passed: false, Detail: "a.go:1: undefined: y"}, {Ran: true, Passed: true}},
		model: func(r fix.Request) (fix.Result, error) {
			return fix.Result{Edits: map[string]string{"a.go": "attempt\n"}}, nil
		},
	}
	rep := run(t, w, Policy{UseModel: true}, plain("a.go", 1))
	if rep.Outcome != Proposed || rep.Attempts != 2 {
		t.Fatalf("report = %+v", rep)
	}
	if len(w.modelCall) != 2 || w.modelCall[0].Feedback != "" || !strings.Contains(w.modelCall[1].Feedback, "undefined: y") {
		t.Errorf("model calls = %+v, want the second to carry what the checks printed", w.modelCall)
	}
}

func TestAModelThatNeverPassesTheChecksIsAskedOnlyAsOftenAsThePolicyAllowsAndProposesNothing(t *testing.T) {
	w := &world{
		files:    map[string]string{"a.go": "x\n"},
		verdicts: []Verdict{{Ran: true, Passed: false, Detail: "still broken"}},
		model:    modelWrites("attempt\n"),
	}
	rep := run(t, w, Policy{UseModel: true, MaxAttempts: 3}, plain("a.go", 1))
	if rep.Outcome != NothingFixable || len(rep.Edits) != 0 || len(rep.Fixed) != 0 {
		t.Fatalf("report = %+v, want nothing fixable and nothing proposed", rep)
	}
	if len(w.modelCall) != 3 || rep.Attempts != 3 {
		t.Errorf("%d model calls and %d attempts, want 3", len(w.modelCall), rep.Attempts)
	}
	if len(rep.Unfixed) != 1 || !strings.Contains(rep.Unfixed[0].Reason, "checks failed after 3") {
		t.Errorf("unfixed = %+v", rep.Unfixed)
	}
}

func TestAModelFailureDoesNotTakeAnAlreadyFixedSuggestionDownWithIt(t *testing.T) {
	w := &world{
		files:    map[string]string{"a.go": "x\n", "b.go": "p\n"},
		verdicts: []Verdict{{Ran: true, Passed: false}, {Ran: true, Passed: false}, {Ran: true, Passed: true}},
		model:    modelWrites("attempt\n"),
	}
	rep := run(t, w, Policy{UseModel: true, MaxAttempts: 2}, suggest("b.go", 1, "q"), plain("a.go", 1))
	if rep.Outcome != Proposed || len(rep.Edits) != 1 || rep.Edits["b.go"] != "q\n" {
		t.Fatalf("report = %+v, want only the suggestion proposed", rep)
	}
	if len(rep.Unfixed) != 1 || rep.Unfixed[0].Candidate.Finding.Path != "a.go" {
		t.Errorf("unfixed = %+v", rep.Unfixed)
	}
}

func TestAModelThatDeclinesAFindingIsReportedWithItsReason(t *testing.T) {
	w := &world{files: map[string]string{"a.go": "x\n"}, model: func(fix.Request) (fix.Result, error) {
		return fix.Result{Skipped: map[string]string{"a.go": "I need the caller to know"}}, nil
	}}
	rep := run(t, w, Policy{UseModel: true}, plain("a.go", 1))
	if rep.Outcome != NothingFixable || len(rep.Unfixed) != 1 || !strings.Contains(rep.Unfixed[0].Reason, "I need the caller to know") {
		t.Errorf("report = %+v", rep)
	}
}

func TestAFileTheModelWasNotGivenCannotBeChangedByIt(t *testing.T) {
	w := &world{files: map[string]string{"a.go": "x\n", "other.go": "o\n"}, model: func(fix.Request) (fix.Result, error) {
		return fix.Result{Edits: map[string]string{"a.go": "ok\n", "other.go": "pwned\n"}}, nil
	}}
	// other.go is read for its own finding but that one has a suggestion, so the model is
	// given only a.go.
	rep := run(t, w, Policy{UseModel: true}, plain("a.go", 1), suggest("other.go", 1, "fine"))
	if rep.Edits["other.go"] != "fine\n" {
		t.Errorf("other.go = %q: the model's edit to a file it was not given got in", rep.Edits["other.go"])
	}
}

func TestAModelEditThatAddsACredentialIsRefusedAndNotRetried(t *testing.T) {
	w := &world{files: map[string]string{"a.go": "x\n"}, model: modelWrites(`password = "Zq8!vN2$kT9#mR4@xL7&pW3^"` + "\n")}
	rep := run(t, w, Policy{UseModel: true, MaxAttempts: 4}, plain("a.go", 1))
	if rep.Outcome != NothingFixable || len(rep.Edits) != 0 {
		t.Fatalf("report = %+v", rep)
	}
	if len(w.modelCall) != 1 {
		t.Errorf("the model was asked %d times: a guard is policy and is not retried", len(w.modelCall))
	}
	if len(rep.Unfixed) != 1 || !strings.Contains(rep.Unfixed[0].Reason, "credential") {
		t.Errorf("unfixed = %+v", rep.Unfixed)
	}
}

func TestAnErrorFromTheChecksOrTheModelStopsThePassAndIsNotSwallowed(t *testing.T) {
	w := &world{files: map[string]string{"a.go": "x\n"}}
	d := w.deps()
	d.Verify = func(context.Context, map[string]string) (Verdict, error) {
		return Verdict{}, errors.New("the sandbox is gone")
	}
	if _, err := Run(context.Background(), Policy{}, []Candidate{suggest("a.go", 1, "y")}, nil, d); err == nil || !strings.Contains(err.Error(), "sandbox") {
		t.Errorf("a failing verifier = %v, want its error", err)
	}
	d = w.deps()
	d.Model = func(context.Context, fix.Request) (fix.Result, error) {
		return fix.Result{}, errors.New("rate limited")
	}
	if _, err := Run(context.Background(), Policy{UseModel: true}, []Candidate{plain("a.go", 1)}, nil, d); err == nil || !strings.Contains(err.Error(), "rate limited") {
		t.Errorf("a failing model = %v, want its error", err)
	}
}

func TestEveryOutcomeIsDistinctAndTheSummaryNamesEachFinding(t *testing.T) {
	w := &world{files: map[string]string{"a.go": "x\n"}}
	rep, _ := Run(context.Background(), Policy{}, []Candidate{suggest("a.go", 1, "y")}, []Skip{{Path: "z.go", Line: 3, Reason: "below the minimum"}}, w.deps())
	sum := rep.Summary()
	for _, want := range []string{"autofix: proposed", "fixed by suggestion: a.go:1", "not selected: z.go:3: below the minimum"} {
		if !strings.Contains(sum, want) {
			t.Errorf("summary lacks %q:\n%s", want, sum)
		}
	}
	seen := map[Outcome]bool{NoneSelected: true, NothingFixable: true, Rejected: true, Proposed: true}
	if len(seen) != 4 {
		t.Error("two outcomes are the same text")
	}
}

func TestAModelEditThatLeavesTheFileAsItWasDoesNotCountAsAFix(t *testing.T) {
	w := &world{files: map[string]string{"a.go": "package a\n"}}
	w.model = func(r fix.Request) (fix.Result, error) {
		return fix.Result{Edits: map[string]string{"a.go": r.Files["a.go"]}}, nil
	}
	rep := run(t, w, Policy{UseModel: true}, plain("a.go", 1))
	if rep.Outcome == Proposed || len(rep.Fixed) != 0 {
		t.Fatalf("an unchanged file was reported as fixed: %+v", rep)
	}
	if len(rep.Unfixed) != 1 {
		t.Errorf("unfixed = %+v, want the finding listed with a reason", rep.Unfixed)
	}
}

func TestWhenTheSetIsOverALimitTheLeastSevereFindingsFileIsGivenUpFirst(t *testing.T) {
	files := map[string]string{"a.go": "x\n", "b.go": "x\n", "z.go": "x\n"}
	severe := suggest("z.go", 1, "y")
	severe.Severity = "critical"
	minor := suggest("a.go", 1, "y")
	minor.Severity = "info"
	mid := suggest("b.go", 1, "y")
	w := &world{files: files}
	d := w.deps()
	d.Guards.MaxFiles = 2
	// Most severe first, as Select orders them. By name z.go is last, so a name-ordered
	// revert would drop the critical finding and keep the info one.
	rep, err := Run(context.Background(), Policy{}, []Candidate{severe, mid, minor}, nil, d)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := rep.Edits["z.go"]; !ok {
		t.Errorf("the critical finding's file was given up: %v", keys(rep.Edits))
	}
	if _, ok := rep.Edits["a.go"]; ok {
		t.Errorf("the info finding's file was kept over a more severe one: %v", keys(rep.Edits))
	}
}

func keys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// crossFile is a case where the finding names server.go and the cause is in parse.go.
// The checks pass only when parse.go holds "fixed".
func crossFile(t *testing.T, agent func(r fix.Request) (fix.Result, error), model func(r fix.Request) (fix.Result, error)) (*world, Deps) {
	t.Helper()
	w := &world{files: map[string]string{"server.go": "call\n", "parse.go": "broken\n"}, agent: agent, model: model}
	d := w.deps()
	d.Verify = func(_ context.Context, edits map[string]string) (Verdict, error) {
		if edits["parse.go"] == "fixed\n" {
			return Verdict{Ran: true, Passed: true}, nil
		}
		return Verdict{Ran: true, Passed: false, Detail: "parse test failed"}, nil
	}
	return w, d
}

func readParse(r fix.Request) fix.Result {
	seen := map[string]string{}
	for p, c := range r.Files {
		seen[p] = c
	}
	seen["parse.go"] = "broken\n"
	return fix.Result{Edits: map[string]string{"parse.go": "fixed\n"}, Seen: seen}
}

func TestAnAgentFixesWhatTheFastPassCouldNotByEditingAFileItRead(t *testing.T) {
	// The fast pass edits only the file it was given, which the checks reject.
	model := func(r fix.Request) (fix.Result, error) {
		return fix.Result{Edits: map[string]string{"server.go": "patched\n"}}, nil
	}
	w, d := crossFile(t, func(r fix.Request) (fix.Result, error) { return readParse(r), nil }, model)
	rep, err := Run(context.Background(), Policy{UseModel: true, Agentic: true, MaxAttempts: 2}, []Candidate{plain("server.go", 1)}, nil, d)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Outcome != Proposed || rep.Edits["parse.go"] != "fixed\n" {
		t.Fatalf("the agent's cross-file fix was not proposed: %+v", rep)
	}
	if _, touched := rep.Edits["server.go"]; touched {
		t.Errorf("the rejected fast edit was kept: %v", keys(rep.Edits))
	}
	if rep.Before["parse.go"] != "broken\n" {
		t.Errorf("Before does not hold the file the agent changed: %v", rep.Before)
	}
	if len(rep.Fixed) != 1 || rep.Fixed[0].By != "agent" || !rep.Checked {
		t.Errorf("fixed = %+v checked = %v, want one finding fixed by the agent and checked", rep.Fixed, rep.Checked)
	}
	if w.agentRuns != 1 {
		t.Errorf("the agent ran %d times, want once", w.agentRuns)
	}
}

func TestTheAgentDoesNotRunWhenTheFastPassWorkedOrWhenItIsOff(t *testing.T) {
	agent := func(r fix.Request) (fix.Result, error) { return readParse(r), nil }
	patchServer := func(r fix.Request) (fix.Result, error) {
		return fix.Result{Edits: map[string]string{"server.go": "patched\n"}}, nil
	}

	// The fast pass works: the checks pass on its edit, so there is nothing to escalate.
	w, d := crossFile(t, agent, patchServer)
	d.Verify = func(context.Context, map[string]string) (Verdict, error) {
		return Verdict{Ran: true, Passed: true}, nil
	}
	rep, err := Run(context.Background(), Policy{UseModel: true, Agentic: true}, []Candidate{plain("server.go", 1)}, nil, d)
	if err != nil || rep.Outcome != Proposed {
		t.Fatalf("the fast pass did not propose: %+v %v", rep, err)
	}
	if w.agentRuns != 0 {
		t.Errorf("the agent ran %d times after the fast pass had worked", w.agentRuns)
	}

	// The fast pass fails the checks, but the agent is off.
	w2, d2 := crossFile(t, agent, patchServer)
	rep2, err := Run(context.Background(), Policy{UseModel: true, MaxAttempts: 1}, []Candidate{plain("server.go", 1)}, nil, d2)
	if err != nil {
		t.Fatal(err)
	}
	if w2.agentRuns != 0 || rep2.Outcome == Proposed {
		t.Errorf("with Agentic off the agent ran %d times and the outcome was %s", w2.agentRuns, rep2.Outcome)
	}
}

func TestTheAgentGetsOneAttemptWhateverItDoes(t *testing.T) {
	w, d := crossFile(t, func(r fix.Request) (fix.Result, error) {
		seen := map[string]string{"server.go": "call\n", "parse.go": "broken\n"}
		return fix.Result{Edits: map[string]string{"parse.go": "still broken\n"}, Seen: seen}, nil
	}, func(r fix.Request) (fix.Result, error) { return fix.Result{}, nil })
	rep, err := Run(context.Background(), Policy{UseModel: true, Agentic: true, MaxAttempts: 3}, []Candidate{plain("server.go", 1)}, nil, d)
	if err != nil {
		t.Fatal(err)
	}
	if w.agentRuns != 1 {
		t.Errorf("the agent ran %d times, want once", w.agentRuns)
	}
	if rep.Outcome == Proposed || len(rep.Edits) != 0 {
		t.Errorf("a change the checks rejected was proposed: %+v", rep)
	}
	if len(rep.Unfixed) != 1 {
		t.Errorf("unfixed = %+v, want the finding listed with a reason", rep.Unfixed)
	}
}

func TestAnAgentEditToAFileItDidNotReadIsDroppedAndOneToADeniedPathIsRefused(t *testing.T) {
	// parse.go is not in Seen, so the edit is ignored and nothing changes.
	w, d := crossFile(t, func(r fix.Request) (fix.Result, error) {
		return fix.Result{Edits: map[string]string{"parse.go": "fixed\n"}, Seen: map[string]string{"server.go": "call\n"}}, nil
	}, func(r fix.Request) (fix.Result, error) { return fix.Result{}, nil })
	rep, err := Run(context.Background(), Policy{UseModel: true, Agentic: true}, []Candidate{plain("server.go", 1)}, nil, d)
	if err != nil || rep.Outcome == Proposed {
		t.Fatalf("an edit to an unread file was accepted: %+v %v", rep, err)
	}
	if w.agentRuns != 1 {
		t.Errorf("agent runs = %d", w.agentRuns)
	}

	// A denied path the agent did read is still refused, by the same guards as any fix.
	w2 := &world{files: map[string]string{"a.go": "x\n"}}
	w2.agent = func(r fix.Request) (fix.Result, error) {
		return fix.Result{
			Edits: map[string]string{".github/workflows/ci.yml": "permissions: read\n"},
			Seen:  map[string]string{"a.go": "x\n", ".github/workflows/ci.yml": "permissions: write-all\n"},
		}, nil
	}
	d2 := w2.deps()
	rep2, err := Run(context.Background(), Policy{UseModel: true, Agentic: true}, []Candidate{plain("a.go", 1)}, nil, d2)
	if err != nil {
		t.Fatal(err)
	}
	if rep2.Outcome == Proposed {
		t.Fatalf("the agent changed a workflow: %+v", rep2.Edits)
	}
	if len(rep2.Unfixed) != 1 || !strings.Contains(rep2.Unfixed[0].Reason, "refused") {
		t.Errorf("unfixed = %+v, want a refusal that names the guard", rep2.Unfixed)
	}
}

// halfFixed is a set where a suggestion fixes a.go and server.go needs the agent. The
// checks fail when the agent's change leaves parse.go as "still broken".
func halfFixed(agent func(r fix.Request) (fix.Result, error)) (*world, Deps) {
	w := &world{files: map[string]string{"a.go": "x\n", "server.go": "call\n", "parse.go": "broken\n"}, agent: agent}
	d := w.deps()
	d.Model = func(context.Context, fix.Request) (fix.Result, error) { return fix.Result{}, nil }
	d.Verify = func(_ context.Context, edits map[string]string) (Verdict, error) {
		if edits["parse.go"] == "still broken\n" {
			return Verdict{Ran: true, Passed: false, Detail: "parse test failed"}, nil
		}
		return Verdict{Ran: true, Passed: true}, nil
	}
	return w, d
}

func TestAnAgentThatBreaksTheChecksDoesNotTakeAFixedFindingDownWithIt(t *testing.T) {
	w, d := halfFixed(func(r fix.Request) (fix.Result, error) {
		return fix.Result{
			Edits: map[string]string{"parse.go": "still broken\n"},
			Seen:  map[string]string{"server.go": "call\n", "parse.go": "broken\n"},
		}, nil
	})
	rep, err := Run(context.Background(), Policy{UseModel: true, Agentic: true}, []Candidate{suggest("a.go", 1, "y"), plain("server.go", 1)}, nil, d)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Outcome != Proposed || rep.Edits["a.go"] != "y\n" {
		t.Fatalf("the suggestion's fix was lost with the agent's: %+v", rep)
	}
	if _, bad := rep.Edits["parse.go"]; bad {
		t.Errorf("the agent's rejected change was kept: %v", keys(rep.Edits))
	}
	if len(rep.Fixed) != 1 || len(rep.Unfixed) != 1 || rep.Unfixed[0].Candidate.Finding.Path != "server.go" {
		t.Errorf("fixed %+v unfixed %+v, want a.go fixed and server.go left with a reason", rep.Fixed, rep.Unfixed)
	}
	if w.agentRuns != 1 {
		t.Errorf("agent runs = %d", w.agentRuns)
	}
}

func TestAPartialFastFixDoesNotCallTheAgentWhenItIsOff(t *testing.T) {
	w, d := halfFixed(func(r fix.Request) (fix.Result, error) {
		return fix.Result{Edits: map[string]string{"parse.go": "fixed\n"}, Seen: map[string]string{"parse.go": "broken\n"}}, nil
	})
	rep, err := Run(context.Background(), Policy{UseModel: true}, []Candidate{suggest("a.go", 1, "y"), plain("server.go", 1)}, nil, d)
	if err != nil {
		t.Fatal(err)
	}
	if w.agentRuns != 0 {
		t.Errorf("the agent ran %d times with Agentic off", w.agentRuns)
	}
	if rep.Outcome != Proposed || len(rep.Unfixed) != 1 {
		t.Errorf("outcome %s unfixed %+v, want a.go proposed and server.go left", rep.Outcome, rep.Unfixed)
	}
}
