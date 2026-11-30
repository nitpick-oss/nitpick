package fix

import (
	"context"
	"strings"
	"testing"

	llms "github.com/nocturnium/llm-go-sdk/v6"
)

func twoFindings() Request {
	return Request{
		Findings: []Finding{
			{Path: "a.go", Line: 3, Body: "returns the wrong value", Fingerprint: "f1"},
			{Path: "b.go", Line: 9, Body: "never closes the file", Fingerprint: "f2"},
		},
		Files: map[string]string{"a.go": "package a\n", "b.go": "package b\n"},
	}
}

func TestTheReviewerJudgesEachFindingAndTheDiagnosisTextCarriesOnlyTheConfirmedOnes(t *testing.T) {
	m := &scripted{steps: []func([]llms.Message) *llms.Response{
		tools(call("1", "submit_diagnosis", `{"findings":[
			{"index":1,"verdict":"confirmed","reason":"a.go:3 returns x","cause":"helper in c.go","files":["c.go","a.go"],"contract":["Get refreshes recency (cache.go doc)"],"plan":"fix c.go"},
			{"index":2,"verdict":"refuted","reason":"b.go:5 has defer f.Close()","cause":"none","files":["b.go"],"contract":["close the file"],"plan":"add a close"}]}`)),
	}}
	d, err := Diagnose(context.Background(), clientFor(m), &memRepo{}, twoFindings(), AgentLimits{})
	if err != nil {
		t.Fatal(err)
	}
	if v := d.For(1).Verdict; v != Confirmed {
		t.Errorf("finding 1 = %q", v)
	}
	if v := d.For(2).Verdict; v != Refuted {
		t.Errorf("finding 2 = %q", v)
	}
	text := d.Text(2)
	if !strings.Contains(text, "helper in c.go") || !strings.Contains(text, "Contract 1.1: Get refreshes recency") {
		t.Errorf("the confirmed finding's cause and contract are missing:\n%s", text)
	}
	if strings.Contains(text, "defer f.Close()") || strings.Contains(text, "Finding 2") || strings.Contains(text, "close the file") {
		t.Errorf("a refuted finding reached the implementer:\n%s", text)
	}
	if got := d.Files(2); strings.Join(got, ",") != "a.go,c.go" {
		t.Errorf("files = %v, want the confirmed finding's files sorted", got)
	}
}

func TestAnAnswerThatLeavesAFindingUnjudgedIsSentBackAndNeverReadAsAgreement(t *testing.T) {
	var told string
	m := &scripted{steps: []func([]llms.Message) *llms.Response{
		// Finding 2 is missing, and finding 1 has a verdict that is not one of the three.
		tools(call("1", "submit_diagnosis", `{"findings":[{"index":1,"verdict":"definitely-yes","reason":"r"}]}`)),
		func(msgs []llms.Message) *llms.Response {
			for _, msg := range msgs {
				if msg.Role == llms.RoleTool && strings.Contains(msg.Content, "did not fit the format") {
					told = msg.Content
				}
			}
			return &llms.Response{ToolCalls: []llms.ToolCall{call("2", "submit_diagnosis", `{"findings":[{"index":1,"verdict":"confirmed","reason":"r1"},{"index":2,"verdict":"refuted","reason":"r2"}]}`)}}
		},
	}}
	d, err := Diagnose(context.Background(), clientFor(m), &memRepo{}, twoFindings(), AgentLimits{})
	if err != nil {
		t.Fatal(err)
	}
	if m.calls != 2 || !strings.Contains(told, "finding 1 has no verdict") {
		t.Errorf("calls %d, told %q: want the reviewer sent back and told which finding", m.calls, told)
	}
	if d.For(1).Verdict != Confirmed || d.For(2).Verdict != Refuted {
		t.Errorf("verdicts %q %q", d.For(1).Verdict, d.For(2).Verdict)
	}

	// A reviewer that never judges every finding ends in an error, which the pipeline
	// leaves unfixed, and not in a guess.
	never := &scripted{steps: []func([]llms.Message) *llms.Response{tools(call("1", "submit_diagnosis", `{"findings":[]}`))}}
	if _, err := Diagnose(context.Background(), clientFor(never), &memRepo{}, twoFindings(), AgentLimits{MaxTurns: 3}); err == nil {
		t.Error("an empty diagnosis was accepted")
	}
}

func TestAFindingWithNoEntryIsStillUncertainWhenAskedAboutDirectly(t *testing.T) {
	var d Diagnosis
	if j := d.For(1); j.Verdict != Uncertain || j.Reason == "" {
		t.Errorf("For on an empty diagnosis = %+v, want uncertain with a reason", j)
	}
	if v := (Diagnosis{Judgements: []Judgement{{Index: 1, Verdict: "definitely-yes"}}}).For(1).Verdict; v != Uncertain {
		t.Errorf("an unknown verdict read as %q", v)
	}
}

func TestAVerdictThatIsNotAcceptReviseOrRejectIsSentBack(t *testing.T) {
	m := &scripted{steps: []func([]llms.Message) *llms.Response{
		tools(call("1", "submit_verdict", `{"verdict":"looks good","reason":"r"}`)),
		tools(call("2", "submit_verdict", `{"verdict":"revise","reason":"r"}`)),
	}}
	c, err := Critic(context.Background(), clientFor(m), &memRepo{}, CritiqueRequest{Request: twoFindings(), Diff: "d"}, AgentLimits{})
	if err != nil || m.calls != 2 || c.Verdict != "revise" {
		t.Errorf("critique %+v err %v calls %d: want the odd verdict sent back", c, err, m.calls)
	}
}

func TestTheReviewerIsNeverShownADiagnosisAndIsForcedToAnswerOnItsLastTurn(t *testing.T) {
	r := twoFindings()
	r.Diagnosis = "a diagnosis a caller left in the request"
	m := &scripted{steps: []func([]llms.Message) *llms.Response{tools(call("1", "list_files", `{"path":""}`))}}
	_, _ = Diagnose(context.Background(), clientFor(m), &memRepo{files: map[string]string{"x.go": "x"}}, r, AgentLimits{MaxTurns: 2})
	for _, msg := range m.sent[0] {
		if strings.Contains(msg.Content, "a diagnosis a caller left") {
			t.Error("the reviewer was shown a diagnosis, so it could not be independent of it")
		}
	}
	// The lookup turn is not forced; the nudge after it is, and then it is over.
	if len(m.forced) != 3 || m.forced[0] != "" || m.forced[1] != "submit_diagnosis" || m.forced[2] != "submit_diagnosis" {
		t.Errorf("forced tool per turn = %v, want the lookup free and the nudge forced", m.forced)
	}
}

func TestACritiqueIsAcceptedOnlyWhenItSaysAcceptAndContradictsItselfNowhere(t *testing.T) {
	for name, tc := range map[string]struct {
		c    Critique
		want bool
	}{
		"accept, all met":           {Critique{Verdict: "accept", Contract: []ContractCheck{{Statement: "s", Met: true}}}, true},
		"accept in another case":    {Critique{Verdict: " ACCEPT "}, true},
		"accept with an unmet item": {Critique{Verdict: "accept", Contract: []ContractCheck{{Statement: "s", Met: true}, {Statement: "t", Met: false}}}, false},
		"accept with an open issue": {Critique{Verdict: "accept", Issues: []Issue{{Problem: "p"}}}, false},
		"revise":                    {Critique{Verdict: "revise"}, false},
		"reject":                    {Critique{Verdict: "reject"}, false},
		"no verdict":                {Critique{}, false},
		"a verdict that is not one": {Critique{Verdict: "looks good"}, false},
	} {
		if got := tc.c.Accepted(); got != tc.want {
			t.Errorf("%s: Accepted = %v, want %v", name, got, tc.want)
		}
	}
	if !(Critique{Verdict: "Reject"}).Rejected() || (Critique{Verdict: "revise"}).Rejected() {
		t.Error("Rejected does not follow the verdict")
	}
}

func TestTheFeedbackNamesEveryUnmetStatementAndEveryIssue(t *testing.T) {
	c := Critique{Verdict: "revise", Reason: "Put is still wrong.",
		Contract: []ContractCheck{{Statement: "Get refreshes", Met: true}, {Statement: "Put refreshes", Met: false, Evidence: "cache.go:31 does not move it"}},
		Issues:   []Issue{{Where: "cache.go:31", Problem: "Put on a present key does not refresh", Action: "move it to the front"}}}
	got := c.Feedback()
	for _, want := range []string{"Put is still wrong.", "Contract not met: Put refreshes (cache.go:31 does not move it)", "Issue 1 at cache.go:31: Put on a present key does not refresh Do: move it to the front"} {
		if !strings.Contains(got, want) {
			t.Errorf("feedback lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "Get refreshes") {
		t.Errorf("a met statement was sent back as a fault:\n%s", got)
	}
}

func TestTheCriticSeesTheDiffAndTheChecksInsideTheMarkersAndReadsChangedFilesAsChanged(t *testing.T) {
	base := &memRepo{files: map[string]string{"c.go": "package c // before\n"}}
	m := &scripted{steps: []func([]llms.Message) *llms.Response{
		tools(call("1", "read_file", `{"path":"c.go"}`)),
		tools(call("2", "submit_verdict", `{"verdict":"accept","reason":"ok","contract":[{"statement":"s","met":true}]}`)),
	}}
	req := twoFindings()
	req.Files = map[string]string{"c.go": "package c // before\n"}
	cr := CritiqueRequest{
		Request:   req,
		Diagnosis: "Finding 1 is real: the helper.",
		Diff:      "--- a/c.go\n+++ b/c.go\n@@ -1,1 +1,1 @@\n-package c // before\n+package c // after\n",
		Checks:    "passed: go test ./...",
		Changed:   map[string]string{"c.go": "package c // after\n"},
	}
	c, err := Critic(context.Background(), clientFor(m), base, cr, AgentLimits{})
	if err != nil {
		t.Fatal(err)
	}
	if !c.Accepted() {
		t.Errorf("critique = %+v", c)
	}
	var system, user, tool string
	for _, msg := range m.sent[1] {
		switch msg.Role {
		case llms.RoleSystem:
			system = msg.Content
		case llms.RoleUser:
			user = msg.Content
		case llms.RoleTool:
			tool = msg.Content
		}
	}
	marker := ""
	if _, after, ok := strings.Cut(system, "The markers are "); ok {
		marker, _, _ = strings.Cut(after, " and nothing else.")
	}
	for _, want := range []string{"+package c // after", "passed: go test ./...", "Finding 1 is real"} {
		if !strings.Contains(user, want) {
			t.Errorf("the critic was not shown %q", want)
		}
	}
	if marker == "" || !strings.Contains(user, marker+"\n--- a/c.go") {
		t.Errorf("the diff is not inside the markers %q", marker)
	}
	if !strings.Contains(tool, "after") || strings.Contains(tool, "before") {
		t.Errorf("read_file showed %q, want the file as the change leaves it", tool)
	}
}

func TestTheCriticRefusesToGradeNothingAndASilentCriticIsAnError(t *testing.T) {
	// A model that would accept anything is never asked about an empty change.
	m := &scripted{steps: []func([]llms.Message) *llms.Response{
		tools(call("1", "submit_verdict", `{"verdict":"accept","reason":"fine"}`)),
	}}
	if _, err := Critic(context.Background(), clientFor(m), &memRepo{}, CritiqueRequest{Request: twoFindings()}, AgentLimits{}); err == nil || m.calls != 0 {
		t.Errorf("a critique of an empty diff: err %v, %d model calls, want an error and none", err, m.calls)
	}
	silent := &scripted{steps: []func([]llms.Message) *llms.Response{tools(call("1", "list_files", `{"path":""}`))}}
	if _, err := Critic(context.Background(), clientFor(silent), &memRepo{}, CritiqueRequest{Request: twoFindings(), Diff: "x"}, AgentLimits{MaxTurns: 2}); err == nil {
		t.Error("a critic that never answered was taken as accepting")
	}
}

func TestTheDiagnosisHandedOnIsRenumberedForTheFindingsTheImplementerSees(t *testing.T) {
	d := Diagnosis{Judgements: []Judgement{
		{Index: 1, Verdict: Refuted, Reason: "fine as it is"},
		{Index: 2, Verdict: Confirmed, Reason: "second is real", Files: []string{"b.go"}, Contract: []string{"keeps the invariant"}},
		{Index: 3, Verdict: Uncertain, Reason: "cannot tell"},
		{Index: 4, Verdict: Confirmed, Reason: "fourth is real"},
	}}
	pos := d.ConfirmedPositions(4)
	if len(pos) != 2 || pos[0] != 2 || pos[1] != 4 {
		t.Fatalf("confirmed positions = %v, want [2 4]", pos)
	}
	sub := d.Subset(pos)
	text := sub.Text(2)
	if !strings.Contains(text, "Finding 1 is real: second is real") || !strings.Contains(text, "Finding 2 is real: fourth is real") || !strings.Contains(text, "Contract 1.1: keeps the invariant") {
		t.Errorf("the subset is not numbered 1 and 2:\n%s", text)
	}
}
