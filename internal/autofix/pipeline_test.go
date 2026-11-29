package autofix

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/fix"
)

// play scripts the three roles and records what each was asked.
type play struct {
	mu        sync.Mutex
	diagnosis fix.Diagnosis
	reviewErr error
	impls     []func(r fix.Request) (fix.Result, error) // one for each round; the last repeats
	crits     []func(cr fix.CritiqueRequest) (fix.Critique, error)

	reviewed    int
	implemented []fix.Request
	criticised  []fix.CritiqueRequest
}

func (p *play) roles() *Roles {
	return &Roles{
		Review: func(_ context.Context, _ fix.Request) (fix.Diagnosis, error) {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.reviewed++
			return p.diagnosis, p.reviewErr
		},
		Implement: func(_ context.Context, r fix.Request) (fix.Result, error) {
			p.mu.Lock()
			i := len(p.implemented)
			p.implemented = append(p.implemented, r)
			p.mu.Unlock()
			return p.impls[min(i, len(p.impls)-1)](r)
		},
		Critic: func(_ context.Context, cr fix.CritiqueRequest) (fix.Critique, error) {
			p.mu.Lock()
			i := len(p.criticised)
			p.criticised = append(p.criticised, cr)
			p.mu.Unlock()
			return p.crits[min(i, len(p.crits)-1)](cr)
		},
	}
}

func confirm(files ...string) fix.Diagnosis {
	return fix.Diagnosis{Judgements: []fix.Judgement{{
		Index: 1, Verdict: fix.Confirmed, Reason: "parse.go:2 returns the wrong value",
		Cause: "the helper in parse.go", Files: files, Contract: []string{"a bad port is rejected (parse_test.go)"}, Plan: "fix parse.go",
	}}}
}

// editing is an implementer that returns edits, having read the files it names.
func editing(edits map[string]string, read map[string]string) func(fix.Request) (fix.Result, error) {
	return func(r fix.Request) (fix.Result, error) {
		seen := map[string]string{}
		for p, c := range r.Files {
			seen[p] = c
		}
		for p, c := range read {
			seen[p] = c
		}
		return fix.Result{Edits: edits, Seen: seen}, nil
	}
}

func accepting(fix.CritiqueRequest) (fix.Critique, error) {
	return fix.Critique{Verdict: "accept", Reason: "the contract is met", Contract: []fix.ContractCheck{{Statement: "a bad port is rejected", Met: true}}}, nil
}

func asking(reason string) func(fix.CritiqueRequest) (fix.Critique, error) {
	return func(fix.CritiqueRequest) (fix.Critique, error) {
		return fix.Critique{Verdict: "revise", Reason: reason, Issues: []fix.Issue{{Where: "parse.go:3", Problem: reason, Action: "handle it"}}}, nil
	}
}

// pipelineWorld is a finding at server.go whose cause is in parse.go.
func pipelineWorld(t *testing.T, p *play) (*world, Deps) {
	t.Helper()
	w := &world{files: map[string]string{"server.go": "call\n", "parse.go": "broken\n", "parse_test.go": "func TestA() {\n\tcheck(1)\n}\n"}}
	d := w.deps()
	d.Roles = p.roles()
	d.Model = func(context.Context, fix.Request) (fix.Result, error) {
		t.Error("the fix model was called although the pipeline was on")
		return fix.Result{}, nil
	}
	return w, d
}

var agentic = Policy{UseModel: true, Agentic: true, AddTests: true}

func TestAFindingTheReviewerRefutesIsLeftAloneWithItsReasonAndNoCodeIsWritten(t *testing.T) {
	p := &play{diagnosis: fix.Diagnosis{Judgements: []fix.Judgement{{Index: 1, Verdict: fix.Refuted, Reason: "server.go:4 already checks the bound"}}}}
	_, d := pipelineWorld(t, p)
	rep, err := Run(context.Background(), agentic, []Candidate{plain("server.go", 1)}, nil, d)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Outcome != NothingFixable || len(rep.Edits) != 0 {
		t.Fatalf("a refuted finding produced %s with edits %v", rep.Outcome, rep.Edits)
	}
	if len(rep.Unfixed) != 1 || !strings.Contains(rep.Unfixed[0].Reason, "the reviewer found no defect: server.go:4 already checks the bound") {
		t.Errorf("unfixed = %+v, want the reviewer's reason", rep.Unfixed)
	}
	if len(p.implemented) != 0 || len(p.criticised) != 0 {
		t.Errorf("code was written for a refuted finding: %d implementer and %d critic calls", len(p.implemented), len(p.criticised))
	}
}

func TestAFindingTheReviewerCannotConfirmIsNotFixed(t *testing.T) {
	p := &play{diagnosis: fix.Diagnosis{Judgements: []fix.Judgement{{Index: 1, Verdict: fix.Uncertain, Reason: "the caller is outside the checkout"}}}}
	_, d := pipelineWorld(t, p)
	rep, err := Run(context.Background(), agentic, []Candidate{plain("server.go", 1)}, nil, d)
	if err != nil || rep.Outcome != NothingFixable || len(p.implemented) != 0 {
		t.Fatalf("outcome %s err %v implementer calls %d", rep.Outcome, err, len(p.implemented))
	}
	if !strings.Contains(rep.Unfixed[0].Reason, "could not confirm") {
		t.Errorf("reason = %q", rep.Unfixed[0].Reason)
	}
}

func TestAConfirmedFindingIsImplementedCheckedAndCriticisedAndProposedOnlyOnceTheCriticAccepts(t *testing.T) {
	p := &play{
		diagnosis: confirm("parse.go"),
		impls:     []func(fix.Request) (fix.Result, error){editing(map[string]string{"parse.go": "fixed\n"}, nil)},
		crits:     []func(fix.CritiqueRequest) (fix.Critique, error){accepting},
	}
	w, d := pipelineWorld(t, p)
	rep, err := Run(context.Background(), agentic, []Candidate{plain("server.go", 1)}, nil, d)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Outcome != Proposed || rep.Edits["parse.go"] != "fixed\n" || rep.Before["parse.go"] != "broken\n" {
		t.Fatalf("report = %+v", rep)
	}
	if len(rep.Fixed) != 1 || rep.Fixed[0].By != "agent" || !rep.Checked {
		t.Errorf("fixed %+v checked %v, want one finding fixed by the agent after the checks", rep.Fixed, rep.Checked)
	}
	impl, crit := p.implemented[0], p.criticised[0]
	if _, ok := impl.Files["parse.go"]; !ok || impl.Files["parse.go"] != "broken\n" {
		t.Errorf("the implementer was not handed the file the reviewer named: %v", impl.Files)
	}
	if !strings.Contains(impl.Diagnosis, "Contract 1.1: a bad port is rejected") || !impl.AddTests {
		t.Errorf("the implementer was not given the contract or the permission to add a test: %q %v", impl.Diagnosis, impl.AddTests)
	}
	if !strings.Contains(crit.Diff, "-broken") || !strings.Contains(crit.Diff, "+fixed") || !strings.Contains(crit.Checks, "checks passed") {
		t.Errorf("the critic was shown diff %q and checks %q", crit.Diff, crit.Checks)
	}
	if crit.Changed["parse.go"] != "fixed\n" || !strings.Contains(crit.Diagnosis, "Contract 1.1") {
		t.Errorf("the critic lacks the changed file or the contract: %+v", crit)
	}
	if w.verifies != 1 {
		t.Errorf("the checks ran %d times, want once", w.verifies)
	}
	joined := strings.Join(rep.Trail, "\n")
	for _, want := range []string{"reviewer: server.go:1 is confirmed", "round 1: the checks passed", "round 1: the critic accepted"} {
		if !strings.Contains(joined, want) {
			t.Errorf("the trail lacks %q:\n%s", want, joined)
		}
	}
}

func TestACriticThatSendsTheChangeBackMakesTheImplementerGoRoundAgainWithItsFeedback(t *testing.T) {
	p := &play{
		diagnosis: confirm("parse.go"),
		impls: []func(fix.Request) (fix.Result, error){
			editing(map[string]string{"parse.go": "half\n"}, nil),
			editing(map[string]string{"parse.go": "fixed\n"}, nil),
		},
		crits: []func(fix.CritiqueRequest) (fix.Critique, error){asking("Put still does not refresh"), accepting},
	}
	_, d := pipelineWorld(t, p)
	rep, err := Run(context.Background(), agentic, []Candidate{plain("server.go", 1)}, nil, d)
	if err != nil || rep.Outcome != Proposed || rep.Edits["parse.go"] != "fixed\n" {
		t.Fatalf("outcome %s edits %v err %v", rep.Outcome, rep.Edits, err)
	}
	if len(p.implemented) != 2 || !strings.Contains(p.implemented[1].Feedback, "Put still does not refresh") {
		t.Errorf("the second round was not given the critic's feedback: %d rounds, %q", len(p.implemented), p.implemented[len(p.implemented)-1].Feedback)
	}
	if rep.Attempts != 2 {
		t.Errorf("attempts = %d, want 2", rep.Attempts)
	}
}

func TestAChangeTheCriticNeverAcceptsIsNotProposedAndTheRoundsAreBounded(t *testing.T) {
	for rounds, want := range map[int]int{0: 2, 3: 3, 1: 1} {
		p := &play{
			diagnosis: confirm("parse.go"),
			impls:     []func(fix.Request) (fix.Result, error){editing(map[string]string{"parse.go": "half\n"}, nil)},
			crits:     []func(fix.CritiqueRequest) (fix.Critique, error){asking("still wrong")},
		}
		_, d := pipelineWorld(t, p)
		pol := agentic
		pol.MaxRounds = rounds
		rep, err := Run(context.Background(), pol, []Candidate{plain("server.go", 1)}, nil, d)
		if err != nil {
			t.Fatal(err)
		}
		if rep.Outcome == Proposed || len(rep.Edits) != 0 {
			t.Fatalf("rounds=%d: a change the critic never accepted was proposed", rounds)
		}
		if len(p.implemented) != want {
			t.Errorf("rounds=%d: the implementer ran %d times, want %d", rounds, len(p.implemented), want)
		}
		if !strings.Contains(rep.Unfixed[0].Reason, "no change was accepted") || !strings.Contains(rep.Unfixed[0].Reason, "still wrong") {
			t.Errorf("reason = %q", rep.Unfixed[0].Reason)
		}
	}
}

func TestACriticThatRejectsEndsItAtOnceAndOneThatCannotRunNeverPassesTheChange(t *testing.T) {
	p := &play{
		diagnosis: confirm("parse.go"),
		impls:     []func(fix.Request) (fix.Result, error){editing(map[string]string{"parse.go": "x\n"}, nil)},
		crits: []func(fix.CritiqueRequest) (fix.Critique, error){func(fix.CritiqueRequest) (fix.Critique, error) {
			return fix.Critique{Verdict: "reject", Reason: "the change does not address the finding"}, nil
		}},
	}
	_, d := pipelineWorld(t, p)
	rep, _ := Run(context.Background(), agentic, []Candidate{plain("server.go", 1)}, nil, d)
	if rep.Outcome == Proposed || len(p.implemented) != 1 || !strings.Contains(rep.Unfixed[0].Reason, "the critic rejected the change") {
		t.Errorf("a rejection: outcome %s, %d rounds, unfixed %+v", rep.Outcome, len(p.implemented), rep.Unfixed)
	}

	p = &play{
		diagnosis: confirm("parse.go"),
		impls:     []func(fix.Request) (fix.Result, error){editing(map[string]string{"parse.go": "x\n"}, nil)},
		crits: []func(fix.CritiqueRequest) (fix.Critique, error){func(fix.CritiqueRequest) (fix.Critique, error) {
			return fix.Critique{}, errors.New("provider down")
		}},
	}
	_, d = pipelineWorld(t, p)
	rep, err := Run(context.Background(), agentic, []Candidate{plain("server.go", 1)}, nil, d)
	if err != nil || rep.Outcome == Proposed || len(rep.Edits) != 0 {
		t.Fatalf("a critic that could not run let the change through: outcome %s err %v", rep.Outcome, err)
	}
	if !strings.Contains(rep.Unfixed[0].Reason, "the critic could not run, so the change was not validated") {
		t.Errorf("reason = %q", rep.Unfixed[0].Reason)
	}
}

func TestAnAcceptanceThatContradictsItselfIsNotAnAcceptance(t *testing.T) {
	p := &play{
		diagnosis: confirm("parse.go"),
		impls:     []func(fix.Request) (fix.Result, error){editing(map[string]string{"parse.go": "x\n"}, nil)},
		crits: []func(fix.CritiqueRequest) (fix.Critique, error){func(fix.CritiqueRequest) (fix.Critique, error) {
			return fix.Critique{Verdict: "accept", Reason: "looks fine", Contract: []fix.ContractCheck{{Statement: "Put refreshes", Met: false, Evidence: "cache.go:31"}}}, nil
		}},
	}
	_, d := pipelineWorld(t, p)
	pol := agentic
	pol.MaxRounds = 1
	rep, _ := Run(context.Background(), pol, []Candidate{plain("server.go", 1)}, nil, d)
	if rep.Outcome == Proposed {
		t.Fatal("an accept beside an unmet contract statement was taken as an acceptance")
	}
}

func TestAChangeThatFailsTheChecksGoesBackWithWhatTheyPrintedAndNeverReachesTheCritic(t *testing.T) {
	p := &play{
		diagnosis: confirm("parse.go"),
		impls: []func(fix.Request) (fix.Result, error){
			editing(map[string]string{"parse.go": "bad\n"}, nil),
			editing(map[string]string{"parse.go": "fixed\n"}, nil),
		},
		crits: []func(fix.CritiqueRequest) (fix.Critique, error){accepting},
	}
	w, d := pipelineWorld(t, p)
	w.verdicts = []Verdict{{Ran: true, Passed: false, Detail: "parse_test.go:9: want error"}, {Ran: true, Passed: true}}
	rep, err := Run(context.Background(), agentic, []Candidate{plain("server.go", 1)}, nil, d)
	if err != nil || rep.Outcome != Proposed {
		t.Fatalf("outcome %s err %v", rep.Outcome, err)
	}
	if len(p.criticised) != 1 {
		t.Errorf("the critic read %d changes, want only the one that passed the checks", len(p.criticised))
	}
	if !strings.Contains(p.implemented[1].Feedback, "parse_test.go:9: want error") {
		t.Errorf("the retry was not given what the checks printed: %q", p.implemented[1].Feedback)
	}
	if !strings.Contains(strings.Join(rep.Trail, "\n"), "round 1: the checks failed: parse_test.go:9: want error") {
		t.Errorf("the trail does not say why the round failed: %v", rep.Trail)
	}
}

func TestTheImplementerMayAddATestButNotWeakenOneAndAWeakenedTestIsSentBackWithoutTheCriticSeeingIt(t *testing.T) {
	existing := "func TestA() {\n\tcheck(1)\n}\n"
	weakened := "func TestA() {\n}\n"
	added := existing + "\nfunc TestB() {\n\tcheck(2)\n}\n"
	p := &play{
		diagnosis: confirm("parse.go", "parse_test.go"),
		impls: []func(fix.Request) (fix.Result, error){
			editing(map[string]string{"parse.go": "fixed\n", "parse_test.go": weakened}, nil),
			editing(map[string]string{"parse.go": "fixed\n", "parse_test.go": added}, nil),
		},
		crits: []func(fix.CritiqueRequest) (fix.Critique, error){accepting},
	}
	_, d := pipelineWorld(t, p)
	rep, err := Run(context.Background(), agentic, []Candidate{plain("server.go", 1)}, nil, d)
	if err != nil || rep.Outcome != Proposed {
		t.Fatalf("outcome %s err %v", rep.Outcome, err)
	}
	if rep.Edits["parse_test.go"] != added {
		t.Errorf("the added test was lost: %q", rep.Edits["parse_test.go"])
	}
	if len(p.criticised) != 1 || !strings.Contains(p.implemented[1].Feedback, "A rule refused your change") {
		t.Errorf("the weakened test reached the critic (%d reads) or the implementer was not told why (%q)", len(p.criticised), p.implemented[1].Feedback)
	}

	// With AddTests off, no edit to a test file is allowed at all.
	p = &play{
		diagnosis: confirm("parse.go", "parse_test.go"),
		impls:     []func(fix.Request) (fix.Result, error){editing(map[string]string{"parse.go": "fixed\n", "parse_test.go": added}, nil)},
		crits:     []func(fix.CritiqueRequest) (fix.Critique, error){accepting},
	}
	_, d = pipelineWorld(t, p)
	pol := agentic
	pol.AddTests, pol.MaxRounds = false, 1
	rep, _ = Run(context.Background(), pol, []Candidate{plain("server.go", 1)}, nil, d)
	if rep.Outcome == Proposed || p.implemented[0].AddTests {
		t.Errorf("a test was added with AddTests off (outcome %s, told it may: %v)", rep.Outcome, p.implemented[0].AddTests)
	}
}

func TestAnEditToAFileTheImplementerNeverSawIsIgnoredAndLeavesNothingToPropose(t *testing.T) {
	p := &play{
		diagnosis: confirm("parse.go"),
		impls: []func(fix.Request) (fix.Result, error){func(fix.Request) (fix.Result, error) {
			return fix.Result{Edits: map[string]string{"other.go": "x\n"}, Seen: map[string]string{"server.go": "call\n"}}, nil
		}},
		crits: []func(fix.CritiqueRequest) (fix.Critique, error){accepting},
	}
	_, d := pipelineWorld(t, p)
	rep, _ := Run(context.Background(), agentic, []Candidate{plain("server.go", 1)}, nil, d)
	if rep.Outcome == Proposed || len(p.criticised) != 0 {
		t.Errorf("an edit to an unseen file was accepted (outcome %s)", rep.Outcome)
	}
}

func TestAPathTheReviewerNamesThatTheGuardsRefuseIsNeverRead(t *testing.T) {
	p := &play{
		diagnosis: confirm(".env", "../secret", ".github/workflows/ci.yml", "parse.go"),
		impls:     []func(fix.Request) (fix.Result, error){editing(map[string]string{"parse.go": "fixed\n"}, nil)},
		crits:     []func(fix.CritiqueRequest) (fix.Critique, error){accepting},
	}
	w, d := pipelineWorld(t, p)
	w.files[".env"], w.files[".github/workflows/ci.yml"] = "SECRET=1\n", "name: ci\n"
	var mu sync.Mutex
	var read []string
	inner := d.Read
	d.Read = func(ctx context.Context, path string) (string, error) {
		mu.Lock()
		read = append(read, path)
		mu.Unlock()
		return inner(ctx, path)
	}
	if _, err := Run(context.Background(), agentic, []Candidate{plain("server.go", 1)}, nil, d); err != nil {
		t.Fatal(err)
	}
	for _, path := range read {
		if path == ".env" || path == "../secret" || strings.HasPrefix(path, ".github") {
			t.Errorf("%q was read for the implementer, and its text would go to the model provider", path)
		}
	}
	for path := range p.implemented[0].Files {
		if path == ".env" || strings.HasPrefix(path, ".github") || strings.HasPrefix(path, "..") {
			t.Errorf("the implementer was handed %q", path)
		}
	}
	if _, ok := p.implemented[0].Files["parse.go"]; !ok {
		t.Error("an ordinary file the reviewer named was not handed over")
	}
}

func TestTheGuardsStillRefuseAChangeToAProtectedFileBeforeTheCriticIsAsked(t *testing.T) {
	p := &play{
		diagnosis: confirm(".github/workflows/ci.yml"),
		impls: []func(fix.Request) (fix.Result, error){editing(map[string]string{".github/workflows/ci.yml": "permissions: read\n"},
			map[string]string{".github/workflows/ci.yml": "permissions: write-all\n"})},
		crits: []func(fix.CritiqueRequest) (fix.Critique, error){accepting},
	}
	_, d := pipelineWorld(t, p)
	rep, _ := Run(context.Background(), agentic, []Candidate{plain("server.go", 1)}, nil, d)
	if rep.Outcome == Proposed || len(p.criticised) != 0 {
		t.Fatalf("a workflow change got to the critic or was proposed: %s", rep.Outcome)
	}
	if !strings.Contains(rep.Unfixed[0].Reason, "refused") {
		t.Errorf("reason = %q", rep.Unfixed[0].Reason)
	}
}

func TestAReviewerThatCannotRunLeavesTheFindingUnfixedAndAStillSuggestionStillGoesThrough(t *testing.T) {
	p := &play{reviewErr: errors.New("provider down")}
	w, d := pipelineWorld(t, p)
	w.files["a.go"] = "var x = 1\n"
	rep, err := Run(context.Background(), agentic, []Candidate{suggest("a.go", 1, "var x = 2"), plain("server.go", 1)}, nil, d)
	if err != nil {
		t.Fatalf("a role failing aborted the whole pass: %v", err)
	}
	if rep.Outcome != Proposed || rep.Edits["a.go"] != "var x = 2\n" {
		t.Errorf("the suggestion's fix was lost with the reviewer: %+v", rep)
	}
	if len(rep.Unfixed) != 1 || !strings.Contains(rep.Unfixed[0].Reason, "the reviewer could not run") {
		t.Errorf("unfixed = %+v", rep.Unfixed)
	}
}

func TestTheRolesAreUsedOnlyWhenAgenticIsOnAndTheFastModelOnlyWhenItIsOff(t *testing.T) {
	p := &play{diagnosis: confirm("parse.go"), impls: []func(fix.Request) (fix.Result, error){editing(nil, nil)}, crits: []func(fix.CritiqueRequest) (fix.Critique, error){accepting}}
	w := &world{files: map[string]string{"server.go": "call\n"}}
	w.model = func(r fix.Request) (fix.Result, error) { return fix.Result{}, nil }
	d := w.deps()
	d.Roles = p.roles()
	_, err := Run(context.Background(), Policy{UseModel: true}, []Candidate{plain("server.go", 1)}, nil, d)
	if err != nil || p.reviewed != 0 || len(w.modelCall) != 1 {
		t.Errorf("with Agentic off: reviewer ran %d times, fix model %d times, err %v", p.reviewed, len(w.modelCall), err)
	}

	w2 := &world{files: map[string]string{"server.go": "call\n"}}
	d2 := w2.deps()
	rep, _ := Run(context.Background(), agentic, []Candidate{plain("server.go", 1)}, nil, d2)
	if len(w2.modelCall) != 0 {
		t.Error("the fast model was called with Agentic on")
	}
	if len(rep.Unfixed) != 1 || !strings.Contains(rep.Unfixed[0].Reason, "no reviewer, implementer and critic are configured") {
		t.Errorf("with Agentic on and no roles, unfixed = %+v", rep.Unfixed)
	}
}

func TestMoreThanFourRoundsIsRefused(t *testing.T) {
	if err := (Policy{MaxRounds: 5}).Validate(); err == nil {
		t.Error("max_rounds 5 was accepted")
	}
	if err := (Policy{MaxRounds: 4}).Validate(); err != nil {
		t.Errorf("max_rounds 4 was refused: %v", err)
	}
}

func TestAFileTheImplementerLeavesAloneIsNotADeclineOfTheFindingItPointsAt(t *testing.T) {
	// What a strong model did: the cause was in parse.go, so it fixed that and noted that
	// the finding's own file needed no change. The critic accepted the fix.
	p := &play{
		diagnosis: confirm("parse.go"),
		impls: []func(fix.Request) (fix.Result, error){func(r fix.Request) (fix.Result, error) {
			res, err := editing(map[string]string{"parse.go": "fixed\n"}, nil)(r)
			res.Skipped = map[string]string{"server.go": "server.go is correct and stays unchanged"}
			return res, err
		}},
		crits: []func(fix.CritiqueRequest) (fix.Critique, error){accepting},
	}
	_, d := pipelineWorld(t, p)
	rep, err := Run(context.Background(), agentic, []Candidate{plain("server.go", 1)}, nil, d)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Outcome != Proposed || rep.Edits["parse.go"] != "fixed\n" || len(rep.Fixed) != 1 {
		t.Fatalf("an accepted fix was dropped because the implementer left the finding's own file alone: %+v", rep)
	}
}

func TestAFindingTheImplementerDeclinesByNumberIsLeftWhileTheOtherIsFixed(t *testing.T) {
	p := &play{
		diagnosis: fix.Diagnosis{Judgements: []fix.Judgement{
			{Index: 1, Verdict: fix.Confirmed, Reason: "first is real", Files: []string{"parse.go"}},
			{Index: 2, Verdict: fix.Confirmed, Reason: "second is real", Files: []string{"z.go"}},
		}},
		impls: []func(fix.Request) (fix.Result, error){func(r fix.Request) (fix.Result, error) {
			res, err := editing(map[string]string{"parse.go": "fixed\n"}, nil)(r)
			res.Declined = map[int]string{2: "the caller is outside the checkout"}
			return res, err
		}},
		crits: []func(fix.CritiqueRequest) (fix.Critique, error){accepting},
	}
	w, d := pipelineWorld(t, p)
	w.files["z.go"] = "z\n"
	rep, err := Run(context.Background(), agentic, []Candidate{plain("server.go", 1), plain("z.go", 1)}, nil, d)
	if err != nil || rep.Outcome != Proposed {
		t.Fatalf("outcome %s err %v", rep.Outcome, err)
	}
	if len(rep.Fixed) != 1 || rep.Fixed[0].Candidate.Finding.Path != "server.go" {
		t.Errorf("fixed = %+v, want only the first finding", rep.Fixed)
	}
	if len(rep.Unfixed) != 1 || rep.Unfixed[0].Candidate.Finding.Path != "z.go" || !strings.Contains(rep.Unfixed[0].Reason, "the implementer declined: the caller is outside the checkout") {
		t.Errorf("unfixed = %+v, want the second finding with the implementer's reason", rep.Unfixed)
	}
}

func TestTheFailingLineOfCheckOutputIsTheOneThatNamesAFailure(t *testing.T) {
	out := "# example.com/x\nbackoff_test.go:14:31: undefined: time\nFAIL\texample.com/x [build failed]\n"
	if got := failingLine(out); got != "backoff_test.go:14:31: undefined: time" {
		t.Errorf("failingLine = %q", got)
	}
	if got := failingLine("\n\nsomething odd\n"); got != "something odd" {
		t.Errorf("with no failure named, failingLine = %q, want the first line", got)
	}
}
