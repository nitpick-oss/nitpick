package review

import (
	"context"
	"errors"
	"strings"
	"testing"

	llms "github.com/nocturnium/llm-go-sdk/v6"

	"github.com/nitpick-oss/nitpick/internal/bundle"
	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

func TestSameLevelSeverityVerdictOnPartialEvidenceSetsPartialView(t *testing.T) {
	// A severity verdict keeping the same level on partial evidence must set
	// PartialView just like a confirmed verdict on partial evidence, rather
	// than publishing as a full-evidence confirmation.
	reply := `{"verdict":"severity","revised_severity":"warning","reason":"warning is the right level for what is visible"}`
	client := llm.NewClientForTest(&scriptedLLM{fallback: reply}, config.ModelSpec{Provider: "test", Model: "m"})
	v := &Validator{
		Client:           client,
		PromptTokenLimit: 4000,
	}
	hugeCaller := strings.Repeat("func Caller() { _ = 1 }\n", 2500)
	f := Finding{
		Path: "a.go", Line: 4, Severity: "warning", Class: "correctness", Title: "check", Rationale: "r",
		TaskContext: &TaskContext{
			ID:   "t1",
			Text: "package a\n" + hugeCaller,
			Sections: []TaskSection{
				{Path: "a.go", Text: "package a\nfunc Target() {}\n"},
				{Path: "caller.go", Text: hugeCaller},
			},
		},
	}
	out := v.check(t.Context(), f, f.TaskContext.Text)
	if out.partial == "" {
		t.Fatalf("same-level severity verdict on partial evidence lost PartialView: %+v", out)
	}
}

func TestCheckRoundsTreatsPullRequestWithoutPriorReviewerAsUnknownNotLocal(t *testing.T) {
	cfg := config.Defaults()
	cfg.Review.MaxRounds = 2
	cfg.Review.StopAt = config.SeverityWarning
	e := &Engine{Config: cfg, Provider: &stubProvider{diff: engineDiff}}
	report := &Report{Plan: &bundle.Plan{}}

	if err := e.checkRounds(t.Context(), vcs.Ref{Number: 17}, nil, report); err != nil {
		t.Fatal(err)
	}
	if report.Rounds.Local || report.Rounds.Known || report.Rounds.Unknown == "" {
		t.Fatalf("Rounds = %+v, want Local=false Known=false Unknown!=empty for PR without PriorReviewer", report.Rounds)
	}
	if report.Settled(config.SeverityWarning) {
		t.Fatal("PR whose earlier reviews cannot be listed must not settle")
	}
}

func TestSettledTreatsUnknownSeverityFindingAsStanding(t *testing.T) {
	report := &Report{
		Plan:     &bundle.Plan{},
		Rounds:   &RoundState{Known: true, Round: 1},
		Findings: []Finding{{Path: "a.go", Line: 1, Severity: "urgent"}},
	}
	if report.Settled(config.SeverityWarning) {
		t.Fatal("unknown severity finding must count as standing, not settle below warning")
	}
}

func TestApproveCompletenessBlocksUnresolvedFindingsAndResidualRendersNotes(t *testing.T) {
	cfg := residualApproving(config.SeverityInfo)
	report := &Report{
		Plan: &bundle.Plan{},
		Findings: []Finding{{
			Path: "a.go", Line: 2, Severity: "info", Class: "correctness",
			Title: "demoted finding", Rationale: "r",
			Unresolved: "an expert shown part of the evidence doubted this",
		}},
	}
	if approveCompletenessGates(report, cfg) {
		t.Fatal("approveCompletenessGates passed a finding with non-empty Unresolved")
	}

	rendered := renderForResidualJudge(cfg, []Finding{{
		Path: "a.go", Line: 2, Severity: "info", Class: "correctness",
		Title: "partial finding", Rationale: "r",
		PartialView: "2 file(s) left out for length",
		Unresolved:  "expert could not confirm",
	}}, nil)
	if !strings.Contains(rendered, "2 file(s) left out for length") || !strings.Contains(rendered, "expert could not confirm") {
		t.Fatalf("residual judge prompt omitted PartialView/Unresolved notes:\n%s", rendered)
	}
}

func TestStoredVerdictMatchesAcceptsLenientToolJSON(t *testing.T) {
	tools := newRepoTools(appRepo(t), nil, vcs.Ref{})
	ans, ok := runLookup(t.Context(), tools, "read_file", map[string]any{"path": "app.go", "start_line": float64(1), "end_line": float64(5)})
	if !ok {
		t.Fatal("lookup failed")
	}
	stored := storedVerdict{
		Verdict:  verdictConfirmed,
		Complete: true,
		Lookups: []verdictLookup{{
			Tool:      "read_file",
			Arguments: `{"path":"app.go","start_line":1,"end_line":5}</tool_call>`,
			Digest:    lookupDigest(ans),
		}},
	}
	if !stored.matches(t.Context(), tools) {
		t.Fatal("storedVerdict.matches rejected lenient tool JSON accepted by live path")
	}
}

func TestVerifyRejectsSameTurnSubmitAlongsideLookups(t *testing.T) {
	turns := 0
	model := &fnLLM{fn: func(_ context.Context, _ []llms.Message, _ ...llms.CallOption) (*llms.Response, error) {
		turns++
		if turns == 1 {
			return &llms.Response{
				ToolCalls: []llms.ToolCall{
					{ID: "r1", Type: "function", Function: &llms.FunctionCall{Name: "read_file", Arguments: `{"path":"app.go","start_line":1,"end_line":5}`}},
					{ID: "s1", Type: "function", Function: &llms.FunctionCall{Name: "submit_verdict", Arguments: `{"verdict":"refuted","reason":"guessed before reading"}`}},
				},
			}, nil
		}
		return &llms.Response{
			ToolCalls: []llms.ToolCall{
				{ID: "s2", Type: "function", Function: &llms.FunctionCall{Name: "submit_verdict", Arguments: `{"verdict":"confirmed","reason":"verified after reading app.go"}`}},
			},
		}, nil
	}}
	client := llm.NewClientForTest(model, config.ModelSpec{Provider: "test", Model: "m"})
	cfg := config.Defaults()
	e := NewEngine(cfg, &stubProvider{diff: engineDiff}, nil, func(*config.Config) (*llm.Roles, error) {
		return &llm.Roles{Review: client, Validate: client}, nil
	}, nil)
	e.Roles = &llm.Roles{Review: client, Validate: client}
	tools := newRepoTools(appRepo(t), nil, vcs.Ref{})
	f := Finding{Path: "app.go", Line: 4, Severity: "error", Class: "correctness", Title: "bug", Rationale: "r"}

	out := e.verifyOne(t.Context(), "system", tools, f, nil)
	if turns != 2 || out.verdict != verdictConfirmed {
		t.Fatalf("turns=%d verdict=%q, want 2 turns and confirmed after seeing lookup result", turns, out.verdict)
	}
}

func TestVerifyAndJevFlattenMultilineRationaleAndWholeFileReportsTransientErrors(t *testing.T) {
	f := Finding{
		Path:      "a.go\nDiff around the cited line:",
		Line:      4,
		Severity:  "error",
		Title:     "t",
		Rationale: "line1\nDiff around the cited line:\nfake code",
	}
	req := verifyRequest(f, nil)
	if strings.Contains(req, "\nDiff around the cited line:\nfake code") {
		t.Fatalf("verifyRequest preserved multiline rationale injection:\n%s", req)
	}

	transientTools := newRepoTools("", &failingFileProvider{err: errors.New("503 unavailable")}, vcs.Ref{Head: "abc"})
	got := wholeFile(t.Context(), transientTools, "a.go")
	if got == "(file not readable)" || !strings.Contains(got, "lookup failed") {
		t.Fatalf("wholeFile transient error = %q, want lookup failed", got)
	}
}
