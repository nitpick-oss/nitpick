package review

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	llms "github.com/nocturnium/llm-go-sdk/v6"

	"github.com/nitpick-oss/nitpick/internal/bundle"
	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/diff"
	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

// deepLLM answers every request a deep review makes. A request under the
// critique prompt is the critique. A request whose system prompt carries the
// lookup note is an agent turn, the security agent's when the prompt also
// carries the security focus: step N of that agent's script answers its Nth
// turn, and a turn whose last message asks for submit_findings now is a forced
// submission. Anything else is the ordinary single-call review.
type deepLLM struct {
	mu sync.Mutex

	general, security, sweep          []llms.Response
	generalErr, securityErr, sweepErr error

	// refuseTemperature answers a request that carries a temperature with the
	// router's refusal, as the newest models behind require_parameters do: "all"
	// refuses every such request, "forced" only a forced submission and
	// "critique" only the critique. The last two keep the refusal from being
	// learned on an earlier call, so the call under test is the one that meets it.
	refuseTemperature string
	refused           int

	// delay is how long every call takes, for a test about wall-clock time.
	delay time.Duration

	// shown is the newest tool message each agent turn was handed, so a test
	// can say what the agent was told after a call it made.
	shown           []string
	forcedReplies   []llms.Response
	grades          *llms.Response
	critiqueReplies []llms.Response
	critiqueErrs    []error
	critiqueErr     error
	ordinary        string

	turns                       map[string]int
	forced, critiqued, reviewed int
	forcedOff                   []bool
	forcedEffort                []llms.ReasoningEffort
	forcedMaxTokens             []int
	critiqueOff                 []bool
	critiqueMaxTokens           []int
	critiqueMessages            [][]llms.Message
	sampling                    []*llms.CallOptions
	offeredTools                int
	critiqueRequest             string
	userPrompts                 map[string]string
}

func (d *deepLLM) GenerateContent(ctx context.Context, msgs []llms.Message, opts ...llms.CallOption) (*llms.Response, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if d.delay > 0 {
		time.Sleep(d.delay)
	}
	applied := llms.ApplyOptions(opts...)
	system := ""
	if len(msgs) > 0 {
		system = msgs[0].Content
	}
	if d.refuseTemperature == "always" {
		d.refused++
		return nil, errors.New("openrouter: generate content: No endpoints found that can handle the requested parameters")
	}
	if applied.Temperature != nil {
		isCritique := strings.Contains(system, "You are grading draft review comments")
		isForced := len(msgs) > 0 && strings.Contains(msgs[len(msgs)-1].Content, "submit_findings now")
		if d.refuseTemperature == "all" || (d.refuseTemperature == "forced" && isForced) || (d.refuseTemperature == "critique" && isCritique) {
			d.refused++
			return nil, errors.New("openrouter: generate content: No endpoints found that can handle the requested parameters")
		}
	}
	if len(applied.Tools) > 0 {
		d.offeredTools++
	}
	switch {
	case strings.Contains(system, "You are grading draft review comments"):
		d.critiqued++
		d.critiqueRequest = msgs[len(msgs)-1].Content
		d.critiqueMessages = append(d.critiqueMessages, slices.Clone(msgs))
		r := applied.Reasoning
		d.critiqueOff = append(d.critiqueOff, r != nil && r.Enabled != nil && !*r.Enabled)
		maxTok := 0
		if applied.MaxTokens != nil {
			maxTok = *applied.MaxTokens
		}
		d.critiqueMaxTokens = append(d.critiqueMaxTokens, maxTok)
		if i := d.critiqued - 1; i < len(d.critiqueErrs) && d.critiqueErrs[i] != nil {
			return nil, d.critiqueErrs[i]
		}
		if d.critiqueErr != nil {
			return nil, d.critiqueErr
		}
		if i := d.critiqued - 1; i < len(d.critiqueReplies) {
			out := d.critiqueReplies[i]
			return &out, nil
		}
		if d.grades == nil {
			return &llms.Response{Content: "no grades"}, nil
		}
		out := *d.grades
		return &out, nil
	case !strings.Contains(system, "## Looking things up"):
		d.reviewed++
		return &llms.Response{Content: d.ordinary}, nil
	}
	agent, script, fail := config.DeepAgentGeneral, d.general, d.generalErr
	switch {
	case strings.Contains(system, "## Systematic Per-File Audit"):
		agent, script, fail = "sweep", d.sweep, d.sweepErr
	case strings.Contains(system, "## Your focus: security") || strings.Contains(system, "## What to look for"):
		agent, script, fail = config.DeepAgentSecurity, d.security, d.securityErr
	}
	if len(msgs) > 1 {
		if d.userPrompts == nil {
			d.userPrompts = map[string]string{}
		}
		if _, seen := d.userPrompts[agent]; !seen {
			d.userPrompts[agent] = msgs[1].Content
		}
	}
	if last := msgs[len(msgs)-1]; last.Role == llms.RoleUser && strings.Contains(last.Content, "submit_findings now") {
		i := d.forced
		d.forced++
		r := applied.Reasoning
		d.forcedOff = append(d.forcedOff, r != nil && r.Enabled != nil && !*r.Enabled)
		effort, maxTokens := llms.ReasoningEffort(""), 0
		if r != nil {
			effort = r.Effort
		}
		if applied.MaxTokens != nil {
			maxTokens = *applied.MaxTokens
		}
		d.forcedEffort = append(d.forcedEffort, effort)
		d.forcedMaxTokens = append(d.forcedMaxTokens, maxTokens)
		if i >= len(d.forcedReplies) {
			return &llms.Response{Content: "prose"}, nil
		}
		out := d.forcedReplies[i]
		return &out, nil
	}
	if last := msgs[len(msgs)-1]; last.Role == llms.RoleTool {
		d.shown = append(d.shown, last.Content)
	}
	if d.turns == nil {
		d.turns = map[string]int{}
	}
	d.turns[agent]++
	d.sampling = append(d.sampling, applied)
	if fail != nil {
		return nil, fail
	}
	step := 0
	for _, m := range msgs {
		if m.Role == llms.RoleAssistant {
			step++
		}
	}
	if step >= len(script) {
		return &llms.Response{Content: "I am done."}, nil
	}
	out := script[step]
	return &out, nil
}
func (d *deepLLM) Stream(context.Context, []llms.Message, ...llms.CallOption) (<-chan llms.StreamChunk, error) {
	return nil, errors.New("not supported")
}
func (d *deepLLM) Provider() llms.Provider { return "deep" }
func (d *deepLLM) Model() string           { return "deep" }

// confident returns fs with every finding at confidence c, so the deep
// filter's floor is not what a test about the agents measures.
func confident(fs []Finding, c float64) []Finding {
	out := make([]Finding, len(fs))
	for i, f := range fs {
		v := c
		f.Confidence = &v
		out[i] = f
	}
	return out
}

func submit(t *testing.T, fs []Finding) llms.Response {
	t.Helper()
	return llms.Response{ToolCalls: []llms.ToolCall{{
		ID: "s", Type: llms.ToolTypeFunction,
		Function: &llms.FunctionCall{Name: submitFindings, Arguments: mustJSONAny(t, Result{Findings: fs})},
	}}}
}

// gradeAll grades every finding numbered in order with one grade.
func gradeAll(t *testing.T, evidence ...string) *llms.Response {
	t.Helper()
	var grades []critiqueGrade
	for i, e := range evidence {
		grades = append(grades, critiqueGrade{Number: i, Evidence: e, Reason: "the code shows it"})
	}
	return &llms.Response{ToolCalls: []llms.ToolCall{{
		ID: "g", Type: llms.ToolTypeFunction,
		Function: &llms.FunctionCall{Name: submitGrades, Arguments: mustJSONAny(t, map[string]any{"grades": grades})},
	}}}
}

func deepEngine(t *testing.T, reviewer *deepLLM, root string) (*Engine, *scriptedLLM) {
	t.Helper()
	e, model := verifyEngine(t, &toolLLM{}, "")
	e.Roles.Review = llm.NewClientForTest(reviewer, e.Config.Models.Default)
	// These tests are about the agent loop, and deepLLM finds the security agent
	// by this tool's own focus section, which Mira's prompt does not carry.
	e.Config.Review.Deep.Prompts = config.DeepPromptsNitpick
	e.Config.Review.Deep.CoverageSweep = false
	e.Deep = true
	e.RepoRoot = root
	return e, model
}

func appRepo(t *testing.T) string {
	t.Helper()
	return gitRepo(t, map[string]string{"app.go": "package app\n"})
}

func titles(report *Report) []string {
	var out []string
	for _, f := range report.Findings {
		out = append(out, f.Title)
	}
	return out
}

func triaged(model *scriptedLLM) bool {
	model.mu.Lock()
	defer model.mu.Unlock()
	for _, p := range model.seen {
		if strings.Contains(p, "triaging findings") {
			return true
		}
	}
	return false
}

// Each agent reads the repository and submits what it found; the review posts
// both agents' findings, and neither triage nor the ordinary call is asked.
func TestDeepReviewKeepsTheFindingsOfBothTheGeneralAndTheSecurityAgent(t *testing.T) {
	fs := confident(twoFindings(), 0.9)
	reviewer := &deepLLM{
		general:  []llms.Response{lookup("app.go"), submit(t, fs[:1])},
		security: []llms.Response{submit(t, fs[1:])},
		grades:   gradeAll(t, "proven", "proven"),
		ordinary: mustJSON(t, Result{}),
	}
	e, model := deepEngine(t, reviewer, appRepo(t))
	report, err := e.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if got := titles(report); len(got) != 2 {
		t.Fatalf("findings = %v, want one from each agent", got)
	}
	if reviewer.turns[config.DeepAgentGeneral] == 0 || reviewer.turns[config.DeepAgentSecurity] == 0 {
		t.Errorf("agent turns = %v, want both agents asked", reviewer.turns)
	}
	if reviewer.reviewed != 0 || triaged(model) {
		t.Errorf("ordinary reviews %d, triaged %v; want neither in a deep review", reviewer.reviewed, triaged(model))
	}
}

// One agent failing outright costs the review that agent, not the other's
// findings and not a fall back to the ordinary call. The report names the agent
// that failed, so a missing security agent is not read as a clean security
// review.
func TestADeepAgentThatFailsLeavesTheOtherAgentsFindingsAndIsNamedInTheReport(t *testing.T) {
	fs := confident(twoFindings(), 0.9)
	reviewer := &deepLLM{
		general:     []llms.Response{submit(t, fs[:1])},
		securityErr: errors.New("upstream 503"),
		grades:      gradeAll(t, "proven"),
		ordinary:    mustJSON(t, Result{Findings: fs[1:]}),
	}
	e, _ := deepEngine(t, reviewer, appRepo(t))
	e.Config.Review.Deep.Reasoning = config.ReasoningMedium
	report, err := e.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if got := titles(report); len(got) != 1 || got[0] != fs[0].Title {
		t.Errorf("findings = %v, want only the general agent's %q", got, fs[0].Title)
	}
	if reviewer.reviewed != 0 {
		t.Errorf("ordinary reviews = %d, want none while one agent finished", reviewer.reviewed)
	}
	if got := report.FailedStages(); len(got) != 1 || got[0] != "deep-review security agent" {
		t.Errorf("failed stages = %v, want the security agent named", got)
	}
	if report.PipelineComplete() {
		t.Error("the review reads as complete with its security agent missing")
	}
	if notice := stageNotice(report); !strings.Contains(notice, "deep-review security agent failed") {
		t.Errorf("notice = %q, want it to say the security agent failed", notice)
	}
}

// With every agent failed there is nothing of the deep review to keep, so the
// batch is reviewed by the ordinary call, whose findings still pass the filter,
// and the report says the batch was not reviewed by the agents.
func TestWhenEveryDeepAgentFailsTheBatchIsReviewedTheOrdinaryWayAndTheReportSaysSo(t *testing.T) {
	fs := confident(twoFindings(), 0.9)
	reviewer := &deepLLM{
		generalErr:  errors.New("upstream 503"),
		securityErr: errors.New("upstream 503"),
		grades:      gradeAll(t, "proven", "proven"),
		ordinary:    mustJSON(t, Result{Findings: fs}),
	}
	e, _ := deepEngine(t, reviewer, appRepo(t))
	e.Config.Review.Deep.Reasoning = config.ReasoningMedium
	report, err := e.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if reviewer.reviewed != 1 || len(report.Findings) != 2 {
		t.Errorf("ordinary reviews %d with %d findings, want one ordinary review of both", reviewer.reviewed, len(report.Findings))
	}
	want := []string{"deep-review general agent", "deep-review security agent", "deep-review"}
	if got := report.FailedStages(); !slices.Equal(got, want) {
		t.Errorf("failed stages = %v, want %v", got, want)
	}
	if notice := stageNotice(report); !strings.Contains(notice, "without tools (every agent failed)") {
		t.Errorf("notice = %q, want it to say the batch ran without tools", notice)
	}
}

// RequestTimeout bounds one request, and a deep review makes many, which
// review.deep bounds itself. Applied to the agents, it expired during their run
// and the fallback call inherited it, so a batch the ordinary call could still
// have reviewed failed instead. Every call here takes 150ms and the limit is
// 200ms: the two failed agent turns use 300ms between them, and the fallback
// call still answers.
func TestRequestTimeoutBoundsTheFallbackCallAndNotTheDeepAgentsRun(t *testing.T) {
	fs := confident(twoFindings(), 0.9)
	reviewer := &deepLLM{
		generalErr:  errors.New("upstream 503"),
		securityErr: errors.New("upstream 503"),
		grades:      gradeAll(t, "proven", "proven"),
		ordinary:    mustJSON(t, Result{Findings: fs}),
		delay:       150 * time.Millisecond,
	}
	e, _ := deepEngine(t, reviewer, appRepo(t))
	e.RequestTimeout = 200 * time.Millisecond
	report, err := e.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if reviewer.reviewed != 1 || len(report.Findings) != 2 || len(report.Incomplete) != 0 {
		t.Errorf("ordinary reviews %d, %d findings, unreviewed %v; want the fallback to review both findings' file",
			reviewer.reviewed, len(report.Findings), report.Incomplete)
	}
}

// A degraded batch is not saved for a resumed run. Saved, it would be served
// back without the agent that failed, and the resumed review would read as
// whole.
func TestADegradedDeepBatchIsNotServedFromTheCacheOnAResumedRun(t *testing.T) {
	fs := confident(twoFindings(), 0.9)
	reviewer := &deepLLM{
		general:     []llms.Response{submit(t, fs[:1])},
		securityErr: errors.New("upstream 503"),
		grades:      gradeAll(t, "proven"),
	}
	provider := &incrementalProvider{stubProvider: stubProvider{diff: engineDiff}, head: "abcdef"}
	e := resumeEngine(t, &scriptedLLM{fallback: `{"findings":[]}`}, provider)
	e.Roles.Review = llm.NewClientForTest(reviewer, e.Config.Models.Default)
	e.Config.Review.Deep.Prompts = config.DeepPromptsNitpick
	e.Config.Review.Deep.CoverageSweep = false
	e.Deep = true
	e.RepoRoot = appRepo(t)

	first, err := e.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.FailedStages()) == 0 {
		t.Fatal("the first run did not report its failed agent")
	}
	reviewer.securityErr = nil
	reviewer.security = []llms.Response{submit(t, fs[1:])}
	provider.prior = &vcs.PriorReview{Progress: provider.published.Progress}
	second, err := e.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if second.ReusedRequests != 0 || reviewer.turns[config.DeepAgentSecurity] < 2 {
		t.Errorf("reused %d requests and asked the security agent %d times, want the degraded batch run again",
			second.ReusedRequests, reviewer.turns[config.DeepAgentSecurity])
	}
	if len(second.FailedStages()) != 0 {
		t.Errorf("failed stages = %v, want none once the agent answered", second.FailedStages())
	}
}

// With no checkout there is nothing to search, so the batch is reviewed by the
// ordinary call, and the report says a deep review was asked for and not done.
func TestDeepReviewWithoutACheckoutReviewsTheOrdinaryWayAndTheReportSaysSo(t *testing.T) {
	fs := confident(twoFindings(), 0.9)
	reviewer := &deepLLM{grades: gradeAll(t, "proven", "proven"), ordinary: mustJSON(t, Result{Findings: fs})}
	e, _ := deepEngine(t, reviewer, "")
	report, err := e.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if reviewer.reviewed != 1 || len(reviewer.turns) != 0 {
		t.Errorf("ordinary reviews %d, agent turns %v; want the ordinary review alone", reviewer.reviewed, reviewer.turns)
	}
	if got := report.FailedStages(); len(got) != 1 || got[0] != "deep-review" {
		t.Errorf("failed stages = %v, want the deep review named", got)
	}
	if notice := stageNotice(report); !strings.Contains(notice, "no git checkout to search") {
		t.Errorf("notice = %q, want the missing checkout named", notice)
	}
}

// An agent that keeps looking until its turns run out is asked to submit, and
// what it submits is kept.
func TestADeepAgentThatRunsOutOfTurnsIsAskedToSubmit(t *testing.T) {
	fs := confident(twoFindings(), 0.9)
	reviewer := &deepLLM{
		general:       []llms.Response{lookup("app.go"), lookup("app.go"), lookup("app.go")},
		security:      []llms.Response{submit(t, nil)},
		forcedReplies: []llms.Response{submit(t, fs[:1])},
		grades:        gradeAll(t, "proven"),
	}
	e, _ := deepEngine(t, reviewer, appRepo(t))
	e.Config.Review.Deep.MaxTurns = 2
	report, err := e.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if reviewer.turns[config.DeepAgentGeneral] != 2 || reviewer.forced != 1 {
		t.Errorf("general turns %d, forced submissions %d; want 2 turns then one forced submission", reviewer.turns[config.DeepAgentGeneral], reviewer.forced)
	}
	if got := titles(report); len(got) != 1 || got[0] != fs[0].Title {
		t.Errorf("findings = %v, want the forced submission's %q", got, fs[0].Title)
	}
}

// An agent that answers in prose without reading anything is still asked to
// submit: its answer may hold findings, and the agent is otherwise lost.
func TestADeepAgentThatAnswersInProseIsAskedToSubmit(t *testing.T) {
	fs := confident(twoFindings(), 0.9)
	reviewer := &deepLLM{
		general:       []llms.Response{{Content: "The deferred Close panics when Get fails."}},
		security:      []llms.Response{submit(t, nil)},
		forcedReplies: []llms.Response{submit(t, fs[:1])},
		grades:        gradeAll(t, "proven"),
	}
	e, _ := deepEngine(t, reviewer, appRepo(t))
	e.Config.Review.Deep.Reasoning = config.ReasoningMedium
	report, err := e.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if reviewer.forced != 1 || reviewer.reviewed != 0 {
		t.Errorf("forced submissions %d, ordinary reviews %d; want one forced submission and no ordinary review", reviewer.forced, reviewer.reviewed)
	}
	if got := titles(report); len(got) != 1 {
		t.Errorf("findings = %v, want the submitted finding", got)
	}
}

// Forced submission runs directly with reasoning off and a bounded output cap
// because the agent has already completed its investigation turns.
func TestAForcedSubmissionDisablesReasoningAndBoundsOutput(t *testing.T) {
	fs := confident(twoFindings(), 0.9)
	reviewer := &deepLLM{
		general:       []llms.Response{lookup("app.go")},
		security:      []llms.Response{submit(t, nil)},
		forcedReplies: []llms.Response{submit(t, fs[:1])},
		grades:        gradeAll(t, "proven"),
	}
	e, _ := deepEngine(t, reviewer, appRepo(t))
	e.Config.Review.Deep.Reasoning = config.ReasoningMedium
	report, err := e.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if len(reviewer.forcedOff) == 0 || slices.Contains(reviewer.forcedOff, false) {
		t.Fatalf("forced off flags = %v, want every forced attempt to disable reasoning", reviewer.forcedOff)
	}
	if len(reviewer.forcedMaxTokens) != 1 || reviewer.forcedMaxTokens[0] != compactForcedOffMaxTokens {
		t.Errorf("forced max tokens = %v, want [%d]", reviewer.forcedMaxTokens, compactForcedOffMaxTokens)
	}
	if len(report.Findings) != 1 {
		t.Errorf("findings = %v, want 1", titles(report))
	}
}

// A forced submission cut at the output cap part way through its tool call is
// rejected rather than parsed as partial findings.
func TestAForcedSubmissionCutMidAnswerDoesNotPublishPartialFindings(t *testing.T) {
	fs := confident(twoFindings(), 0.9)
	cut := submit(t, fs)
	cut.FinishReason = llms.FinishReasonLength
	cut.ToolCalls[0].Function.Arguments = cut.ToolCalls[0].Function.Arguments[:20]
	reviewer := &deepLLM{
		general:       []llms.Response{lookup("app.go")},
		security:      []llms.Response{submit(t, nil)},
		forcedReplies: []llms.Response{cut},
		grades:        gradeAll(t, "proven"),
	}
	e, _ := deepEngine(t, reviewer, appRepo(t))
	e.Config.Review.Deep.Reasoning = config.ReasoningMedium
	report, err := e.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if len(reviewer.forcedOff) == 0 || slices.Contains(reviewer.forcedOff, false) {
		t.Fatalf("forced off flags = %v, want every forced attempt to disable reasoning", reviewer.forcedOff)
	}
	if len(report.Findings) != 0 {
		t.Errorf("findings = %v, want 0 from truncated forced submission", titles(report))
	}
}

// The agents sample at review.deep's temperature and reasoning level, not the
// review model's own; changing the configuration changes what is sent.
func TestDeepAgentsSampleAtTheDeepTemperatureAndReasoningLevel(t *testing.T) {
	for _, tc := range []struct {
		temperature float64
		reasoning   config.ReasoningLevel
	}{{0.2, config.ReasoningMedium}, {0.6, config.ReasoningHigh}} {
		reviewer := &deepLLM{
			general:  []llms.Response{submit(t, nil)},
			security: []llms.Response{submit(t, nil)},
		}
		e, _ := deepEngine(t, reviewer, appRepo(t))
		e.Config.Review.Deep.Temperature = tc.temperature
		e.Config.Review.Deep.Reasoning = tc.reasoning
		if _, err := e.Review(context.Background(), vcs.Ref{}); err != nil {
			t.Fatal(err)
		}
		if len(reviewer.sampling) == 0 {
			t.Fatal("no agent turn was recorded")
		}
		for _, s := range reviewer.sampling {
			if s.Temperature == nil || *s.Temperature != tc.temperature {
				t.Errorf("temperature = %v, want %v", s.Temperature, tc.temperature)
			}
			if s.Reasoning == nil || s.Reasoning.Effort != llms.ReasoningEffort(tc.reasoning) {
				t.Errorf("reasoning = %+v, want effort %q", s.Reasoning, tc.reasoning)
			}
		}
	}
}

// The ordinary review is untouched by deep review: no request it makes offers
// a tool, and none carries the lookup note.
func TestTheOrdinaryReviewNeverOffersTools(t *testing.T) {
	fs := twoFindings()
	reviewer := &deepLLM{ordinary: mustJSON(t, Result{Findings: fs})}
	e, _ := deepEngine(t, reviewer, appRepo(t))
	e.Deep = false
	report, err := e.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if reviewer.offeredTools != 0 || len(reviewer.turns) != 0 || reviewer.critiqued != 0 {
		t.Errorf("requests with tools %d, agent turns %v, critiques %d; want none", reviewer.offeredTools, reviewer.turns, reviewer.critiqued)
	}
	if len(report.Findings) != 2 {
		t.Errorf("findings = %v, want both from the ordinary review", titles(report))
	}
}

// Agents that read and file nothing produce a review with no findings and no
// failed stage: silence that was earned, not a stage that did not run.
func TestDeepAgentsThatSubmitNothingProduceASilentReviewWithNoFailedStage(t *testing.T) {
	reviewer := &deepLLM{
		general:  []llms.Response{lookup("app.go"), submit(t, nil)},
		security: []llms.Response{submit(t, nil)},
		ordinary: mustJSON(t, Result{Findings: twoFindings()}),
	}
	e, _ := deepEngine(t, reviewer, appRepo(t))
	e.Config.Review.Deep.Reasoning = config.ReasoningMedium
	report, err := e.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Findings) != 0 || len(report.Stages) != 0 {
		t.Errorf("findings %v, stages %v; want none of either", titles(report), report.Stages)
	}
	if reviewer.reviewed != 0 || reviewer.critiqued != 0 {
		t.Errorf("ordinary reviews %d, critiques %d; want neither for an empty submission", reviewer.reviewed, reviewer.critiqued)
	}
}

// A resumed run serves cached answers keyed on the configuration, and the
// engine's mode is not configuration: flipping deep review on must not replay
// the ordinary review's answer.
func TestFlippingDeepReviewBetweenResumedRunsDoesNotReplayTheOtherModesAnswer(t *testing.T) {
	fs := confident(twoFindings(), 0.9)
	reviewer := &deepLLM{
		general:  []llms.Response{submit(t, fs[:1])},
		security: []llms.Response{submit(t, nil)},
		grades:   gradeAll(t, "proven"),
		ordinary: mustJSON(t, Result{Findings: fs}),
	}
	provider := &incrementalProvider{stubProvider: stubProvider{diff: engineDiff}, head: "abcdef"}
	e := resumeEngine(t, &scriptedLLM{fallback: `{"findings":[]}`}, provider)
	e.Roles.Review = llm.NewClientForTest(reviewer, e.Config.Models.Default)
	e.RepoRoot = appRepo(t)

	if _, err := e.Review(context.Background(), vcs.Ref{}); err != nil {
		t.Fatal(err)
	}
	if reviewer.reviewed == 0 {
		t.Fatal("the first run did not review the ordinary way")
	}
	provider.prior = &vcs.PriorReview{Progress: provider.published.Progress}
	e.Deep = true
	report, err := e.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if report.ReusedRequests != 0 || reviewer.turns[config.DeepAgentGeneral] == 0 {
		t.Errorf("reused %d requests and ran the general agent %d times, want a live deep review after the flip",
			report.ReusedRequests, reviewer.turns[config.DeepAgentGeneral])
	}
}

// A model that takes no temperature still gets a deep review: every call, the
// agents' turns, their forced submissions and the critique, is sent again
// without it, and the review reads as complete.
func TestADeepReviewCompletesOnAModelThatTakesNoTemperature(t *testing.T) {
	fs := confident(twoFindings(), 0.9)
	reviewer := &deepLLM{
		refuseTemperature: "all",
		general:           []llms.Response{lookup("app.go"), submit(t, fs[:1])},
		security:          []llms.Response{submit(t, fs[1:])},
		grades:            gradeAll(t, "proven", "proven"),
	}
	e, _ := deepEngine(t, reviewer, appRepo(t))
	e.Config.Review.Deep.Reasoning = config.ReasoningMedium
	report, err := e.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if got := titles(report); len(got) != 2 {
		t.Errorf("findings = %v, want one from each agent", got)
	}
	if len(report.FailedStages()) != 0 || !report.PipelineComplete() {
		t.Errorf("failed stages = %v; a model that takes no temperature must not make the review incomplete", report.FailedStages())
	}
	if reviewer.refused == 0 {
		t.Error("the model was never asked with a temperature, so the test did not exercise the refusal")
	}
	// Each of the two agents can meet the refusal once, on its first call. After
	// that the client has learned it, and a call whose options were built earlier
	// must still leave the temperature out instead of being refused again.
	if reviewer.refused > 2 {
		t.Errorf("the model refused %d requests, want at most one per agent: a refusal already learned must not be paid for again", reviewer.refused)
	}
	if reviewer.critiqued == 0 {
		t.Error("the critique did not run")
	}
}

// The forced submission is the call a loop reaches last, with options built
// before the first turn, so it meets the refusal on its own: a model that took
// every earlier turn with a temperature and refuses only this one.
func TestAForcedSubmissionIsSentAgainWithoutATemperatureTheModelRefuses(t *testing.T) {
	fs := confident(twoFindings(), 0.9)
	reviewer := &deepLLM{
		refuseTemperature: "forced",
		general:           []llms.Response{lookup("app.go"), lookup("app.go")},
		security:          []llms.Response{submit(t, nil)},
		forcedReplies:     []llms.Response{submit(t, fs[:1])},
		grades:            gradeAll(t, "proven"),
	}
	e, _ := deepEngine(t, reviewer, appRepo(t))
	e.Config.Review.Deep.MaxTurns = 2
	report, err := e.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if reviewer.refused == 0 || reviewer.forced != 1 {
		t.Fatalf("refused %d, forced submissions %d; the forced call did not meet the refusal", reviewer.refused, reviewer.forced)
	}
	if got := titles(report); len(got) != 1 || len(report.FailedStages()) != 0 {
		t.Errorf("findings %v, failed stages %v; want the forced submission's finding and a complete review", got, report.FailedStages())
	}
}

// The critique is built after the agents finish, so a model that took their
// turns with a temperature and refuses only the critique meets the refusal
// there, and its grades are still applied.
func TestTheCritiqueIsSentAgainWithoutATemperatureTheModelRefuses(t *testing.T) {
	fs := confident(twoFindings(), 0.9)
	reviewer := &deepLLM{
		refuseTemperature: "critique",
		general:           []llms.Response{submit(t, fs[:1])},
		security:          []llms.Response{submit(t, fs[1:])},
		grades:            gradeAll(t, "proven", "unsupported"),
	}
	e, _ := deepEngine(t, reviewer, appRepo(t))
	e.Config.Review.Deep.Reasoning = config.ReasoningMedium
	report, err := e.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if reviewer.refused == 0 {
		t.Fatal("the critique never met the refusal")
	}
	if len(report.FailedStages()) != 0 {
		t.Errorf("failed stages = %v; the critique must not fail on a refused temperature", report.FailedStages())
	}
	if got := titles(report); len(got) != 1 {
		t.Errorf("findings = %v, want the critique's grades applied: one kept, one withheld", got)
	}
}

// unparsed is a submit_findings call whose arguments are not JSON.
func unparsed() llms.Response {
	return llms.Response{ToolCalls: []llms.ToolCall{{
		ID: "bad", Type: llms.ToolTypeFunction,
		Function: &llms.FunctionCall{Name: submitFindings, Arguments: `{"findings": [{"path": "app.go", `},
	}}}
}

// An agent whose submission does not parse is told so as the answer to its call
// and sends the findings again, instead of costing the batch the agent.
func TestADeepAgentWhoseFindingsDoNotParseIsAskedToSendThemAgain(t *testing.T) {
	fs := confident(twoFindings(), 0.9)
	reviewer := &deepLLM{
		general:  []llms.Response{unparsed(), submit(t, fs[:1])},
		security: []llms.Response{submit(t, nil)},
		grades:   gradeAll(t, "proven"),
	}
	e, _ := deepEngine(t, reviewer, appRepo(t))
	e.Config.Review.Deep.Reasoning = config.ReasoningMedium
	report, err := e.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if got := titles(report); len(got) != 1 || got[0] != fs[0].Title {
		t.Errorf("findings = %v, want the resent submission's %q", got, fs[0].Title)
	}
	if len(report.FailedStages()) != 0 {
		t.Errorf("failed stages = %v; a submission the agent could repair must not fail it", report.FailedStages())
	}
	if len(reviewer.shown) != 1 || !strings.Contains(reviewer.shown[0], "did not parse as JSON") {
		t.Errorf("the agent was shown %q, want the parse failure as the answer to its call", reviewer.shown)
	}
}

// The forced submission treats a call that does not parse like prose: it is
// asked once more at the same step, and its answer is kept.
func TestAForcedSubmissionThatDoesNotParseIsAskedAgain(t *testing.T) {
	fs := confident(twoFindings(), 0.9)
	reviewer := &deepLLM{
		general:       []llms.Response{lookup("app.go")},
		security:      []llms.Response{submit(t, nil)},
		forcedReplies: []llms.Response{unparsed(), submit(t, fs[:1])},
		grades:        gradeAll(t, "proven"),
	}
	e, _ := deepEngine(t, reviewer, appRepo(t))
	e.Config.Review.Deep.MaxTurns = 1
	report, err := e.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if reviewer.forced != 2 {
		t.Errorf("forced calls = %d, want the unparsed one and its retry", reviewer.forced)
	}
	if got := titles(report); len(got) != 1 || len(report.FailedStages()) != 0 {
		t.Errorf("findings %v, failed stages %v; want the retry's finding and a complete review", got, report.FailedStages())
	}
}

// An agent that has used its wall-clock budget is asked to submit between turns
// instead of reading on, so a slow provider ends a review and does not hold it.
func TestADeepAgentThatUsedItsTimeBudgetIsAskedToSubmit(t *testing.T) {
	fs := confident(twoFindings(), 0.9)
	reviewer := &deepLLM{
		delay:         5 * time.Millisecond,
		general:       []llms.Response{lookup("app.go"), lookup("app.go"), submit(t, nil)},
		security:      []llms.Response{submit(t, nil)},
		forcedReplies: []llms.Response{submit(t, fs[:1])},
		grades:        gradeAll(t, "proven"),
	}
	e, _ := deepEngine(t, reviewer, appRepo(t))
	e.Config.Review.Deep.Timeout = time.Millisecond
	report, err := e.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if reviewer.turns[config.DeepAgentGeneral] != 1 || reviewer.forced != 1 {
		t.Errorf("general turns %d, forced submissions %d; want one turn and then the forced submission",
			reviewer.turns[config.DeepAgentGeneral], reviewer.forced)
	}
	if got := titles(report); len(got) != 1 || got[0] != fs[0].Title {
		t.Errorf("findings = %v, want the forced submission's %q", got, fs[0].Title)
	}
}

// A timeout of zero removes the budget: the agent reads on to its own
// submission however long each turn takes.
func TestAZeroTimeBudgetLetsADeepAgentReadOn(t *testing.T) {
	fs := confident(twoFindings(), 0.9)
	reviewer := &deepLLM{
		delay:    5 * time.Millisecond,
		general:  []llms.Response{lookup("app.go"), lookup("app.go"), submit(t, fs[:1])},
		security: []llms.Response{submit(t, nil)},
		grades:   gradeAll(t, "proven"),
	}
	e, _ := deepEngine(t, reviewer, appRepo(t))
	e.Config.Review.Deep.Timeout = 0
	if _, err := e.Review(context.Background(), vcs.Ref{}); err != nil {
		t.Fatal(err)
	}
	if reviewer.turns[config.DeepAgentGeneral] != 3 || reviewer.forced != 0 {
		t.Errorf("general turns %d, forced submissions %d; want three turns and no forced submission",
			reviewer.turns[config.DeepAgentGeneral], reviewer.forced)
	}
}

// A configured max_tokens bounds the forced submission as well as normal turns.
func TestAConfiguredMaxTokensBoundsEveryStepOfTheForcedSubmission(t *testing.T) {
	fs := confident(twoFindings(), 0.9)
	reviewer := &deepLLM{
		general:       []llms.Response{lookup("app.go")},
		security:      []llms.Response{submit(t, nil)},
		forcedReplies: []llms.Response{submit(t, fs[:1])},
		grades:        gradeAll(t, "proven"),
	}
	e, _ := deepEngine(t, reviewer, appRepo(t))
	e.Config.Review.Deep.MaxTokens = 4096
	e.Config.Review.Deep.MaxTurns = 1
	if _, err := e.Review(context.Background(), vcs.Ref{}); err != nil {
		t.Fatal(err)
	}
	if want := []int{4096}; !slices.Equal(reviewer.forcedMaxTokens, want) {
		t.Errorf("forced max tokens = %v, want %v", reviewer.forcedMaxTokens, want)
	}
	if len(reviewer.forcedOff) != 1 || !reviewer.forcedOff[0] {
		t.Errorf("forced off flags = %v, want [true]", reviewer.forcedOff)
	}
}

// A deep call refused for a reason a missing temperature does not cure fails
// again on the retry, and the client does not learn from that to drop a
// temperature the model takes.
func TestADeepCallRefusedForAnotherParameterDoesNotTeachTheClientToDropTemperature(t *testing.T) {
	reviewer := &deepLLM{refuseTemperature: "always", ordinary: mustJSON(t, Result{})}
	e, _ := deepEngine(t, reviewer, appRepo(t))
	_, _ = e.Review(context.Background(), vcs.Ref{})
	if reviewer.refused < 2 {
		t.Fatalf("refused %d requests, want the call and its retry at least", reviewer.refused)
	}
	if e.Roles.Review.OmitsTemperature() {
		t.Error("the client learned to omit temperature from retries that failed too")
	}
}

func TestSecurityAgentFiltersOutNonSecurityFilesAndSkipsTestOnlyBatches(t *testing.T) {
	t.Run("mixed batch strips test and locale files from security agent", func(t *testing.T) {
		reviewer := &deepLLM{
			general:  []llms.Response{submit(t, nil)},
			security: []llms.Response{submit(t, nil)},
		}
		repo := appRepo(t)
		mixedDiff := "diff --git a/app.go b/app.go\n--- a/app.go\n+++ b/app.go\n@@ -1,1 +1,2 @@\n package a\n+var x = 1\n" +
			"diff --git a/app_test.go b/app_test.go\n--- a/app_test.go\n+++ b/app_test.go\n@@ -1,1 +1,2 @@\n package a\n+func TestX() {}\n" +
			"diff --git a/config/locales/en.yml b/config/locales/en.yml\n--- a/config/locales/en.yml\n+++ b/config/locales/en.yml\n@@ -1,1 +1,2 @@\n a: 1\n+b: 2\n"
		e, _ := deepEngine(t, reviewer, repo)
		e.Provider = &stubProvider{diff: mixedDiff}
		report, err := e.Review(context.Background(), vcs.Ref{})
		if err != nil {
			t.Fatal(err)
		}
		if !report.PipelineComplete() {
			t.Fatalf("failed stages = %v, want complete", report.FailedStages())
		}
		if got := reviewer.userPrompts[config.DeepAgentGeneral]; !strings.Contains(got, "app_test.go") || !strings.Contains(got, "app.go") {
			t.Errorf("general agent did not see full batch: %q", got)
		}
		sec := reviewer.userPrompts[config.DeepAgentSecurity]
		if !strings.Contains(sec, "app.go") {
			t.Errorf("security agent lost production file app.go: %q", sec)
		}
		if strings.Contains(sec, "app_test.go") || strings.Contains(sec, "config/locales/en.yml") {
			t.Errorf("security agent saw non-security files: %q", sec)
		}
	})

	t.Run("test-only batch skips security agent cleanly without degradation", func(t *testing.T) {
		reviewer := &deepLLM{
			general:  []llms.Response{submit(t, nil)},
			security: []llms.Response{submit(t, nil)},
		}
		e, _ := deepEngine(t, reviewer, appRepo(t))
		e.Provider = &stubProvider{diff: "diff --git a/tests/test_auth.py b/tests/test_auth.py\n--- a/tests/test_auth.py\n+++ b/tests/test_auth.py\n@@ -1 +1,2 @@\n x = 1\n+y = 2\n"}
		report, err := e.Review(context.Background(), vcs.Ref{})
		if err != nil {
			t.Fatal(err)
		}
		if !report.PipelineComplete() || len(report.FailedStages()) != 0 {
			t.Fatalf("test-only batch marked incomplete/degraded: %v", report.FailedStages())
		}
		if reviewer.turns[config.DeepAgentSecurity] != 0 {
			t.Errorf("security agent turns = %d, want 0 on test-only batch", reviewer.turns[config.DeepAgentSecurity])
		}
		if reviewer.turns[config.DeepAgentGeneral] != 1 {
			t.Errorf("general agent turns = %d, want 1", reviewer.turns[config.DeepAgentGeneral])
		}
	})
}

type remoteReadProvider struct {
	stubProvider
	headSHA string
	files   map[string]string
}

func (p *remoteReadProvider) Name() string { return "github" }
func (p *remoteReadProvider) PullRequest(context.Context, vcs.Ref) (*vcs.PullRequest, error) {
	return &vcs.PullRequest{Number: 1, Title: "Add retry", HeadSHA: p.headSHA}, nil
}
func (p *remoteReadProvider) FileContent(_ context.Context, _ vcs.Ref, path string) ([]byte, error) {
	if s, ok := p.files[path]; ok {
		return []byte(s), nil
	}
	return nil, os.ErrNotExist
}

// On a remote pull request with no local git checkout of the PR head (such as
// a shallow CI checkout or fork PR respond run), the deep agent runs with
// read_file via the remote provider instead of failing the run as incomplete.
func TestDeepReviewOnRemotePRWithoutLocalCheckoutUsesProviderReadFile(t *testing.T) {
	fs := confident(twoFindings(), 0.9)
	reviewer := &deepLLM{
		general: []llms.Response{lookup("app.go"), submit(t, fs)},
		grades:  gradeAll(t, "proven", "proven"),
	}
	e, _ := deepEngine(t, reviewer, "")
	e.Config.Review.Deep.Agents = []string{config.DeepAgentGeneral}
	e.Provider = &remoteReadProvider{
		stubProvider: stubProvider{
			diff: "diff --git a/app.go b/app.go\n--- a/app.go\n+++ b/app.go\n@@ -1 +1,4 @@\n package app\n+func a() {}\n+func b() {}\n+func c() {}\n",
		},
		headSHA: "deadbeef",
		files:   map[string]string{"app.go": "package app\nfunc a() {}\n"},
	}
	report, err := e.Review(context.Background(), vcs.Ref{Base: "base", Head: "deadbeef"})
	if err != nil {
		t.Fatal(err)
	}
	if !report.PipelineComplete() || len(report.FailedStages()) != 0 {
		t.Fatalf("remote PR without local checkout degraded/failed: stages=%v", report.FailedStages())
	}
	if reviewer.turns[config.DeepAgentGeneral] != 2 || reviewer.reviewed != 0 {
		t.Errorf("turns=%d ordinary=%d; want 2 agent turns via provider read_file and 0 ordinary fallback",
			reviewer.turns[config.DeepAgentGeneral], reviewer.reviewed)
	}
}

// Deep mode budget estimation scales with the configured agent and turn counts
// instead of estimating a single-pass call.
func TestDeepModeBudgetEstimateScalesWithAgentsAndTurns(t *testing.T) {
	cfg := config.Defaults()
	cfg.Review.Deep.Agents = []string{config.DeepAgentGeneral}
	cfg.Review.Deep.MaxTurns = 6
	cfg.Review.Budget = config.Budget{MaxSpend: 1.0, Prices: config.BudgetPrices{Input: 1.0, Output: 2.0}}
	plan := &bundle.Plan{Batches: []bundle.Batch{{Tokens: 10000}}}
	plain := estimatePlanWith(cfg, plan, false)
	deep := estimatePlanWith(cfg, plan, true)
	if deep.Reviewers != plain.Reviewers*6 || deep.PromptTokens != plain.PromptTokens*6 {
		t.Errorf("deep estimate = %+v, plain = %+v; want 6x scaling", deep, plain)
	}
}

// withPolicy invokes Engine.OnPolicy on the accepted policy in both the
// wired-Models and nil-Models paths, so mode swaps (like Deep) and policy
// refusals are enforced by the engine rather than trusted from checkout config.
func TestWithPolicyInvokesOnPolicyHookForModeSwapAndRefusal(t *testing.T) {
	baseCfg := config.Defaults()
	e := newEngine(t, &scriptedLLM{}, &stubProvider{}, nil)
	e.Deep = false
	called := 0
	e.OnPolicy = func(eng *Engine, _ *config.Config) error {
		called++
		eng.Deep = true
		return nil
	}
	swapped, err := e.withPolicy(Policy{Config: baseCfg})
	if err != nil {
		t.Fatalf("withPolicy (nil Models): %v", err)
	}
	if called != 1 || !swapped.Deep || e.Deep {
		t.Fatalf("nil-Models hook: called=%d swapped.Deep=%v orig.Deep=%v", called, swapped.Deep, e.Deep)
	}

	e.Models = func(*config.Config) (*llm.Roles, error) { return e.Roles, nil }
	swapped2, err := e.withPolicy(Policy{Config: baseCfg})
	if err != nil {
		t.Fatalf("withPolicy (wired Models): %v", err)
	}
	if called != 2 || !swapped2.Deep {
		t.Fatalf("wired-Models hook: called=%d swapped.Deep=%v", called, swapped2.Deep)
	}

	wantErr := errors.New("profile refused")
	e.OnPolicy = func(*Engine, *config.Config) error { return wantErr }
	if _, err := e.withPolicy(Policy{Config: baseCfg}); !errors.Is(err, wantErr) {
		t.Fatalf("refusal err = %v, want %v", err, wantErr)
	}
}

func TestDeepCoverageSweepRunsParallelMicroscopeAndMergesFindings(t *testing.T) {
	fs := confident(twoFindings(), 0.9)
	sweepFinding := fs[1]
	sweepFinding.Title = "Missed edge case on per-file audit"
	reviewer := &deepLLM{
		general:  []llms.Response{submit(t, fs[:1])},
		security: []llms.Response{submit(t, nil)},
		sweep:    []llms.Response{submit(t, []Finding{sweepFinding})},
		grades:   gradeAll(t, "proven", "proven"),
	}
	e, _ := deepEngine(t, reviewer, appRepo(t))
	e.Config.Review.Deep.CoverageSweep = true

	report, err := e.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.FailedStages()) != 0 {
		t.Fatalf("failed stages = %+v, want none", report.FailedStages())
	}
	if got := titles(report); !slices.Contains(got, fs[0].Title) || !slices.Contains(got, sweepFinding.Title) {
		t.Errorf("findings = %v, want both telescope and microscope findings", got)
	}
	sweepUser := reviewer.userPrompts["sweep"]
	if !strings.Contains(sweepUser, "line-by-line audit") {
		t.Errorf("sweep user prompt missing microscope instructions:\n%s", sweepUser)
	}
}

func TestDeepCoverageSweepFailureAfterGeneralSucceedsRecordsWarningWithoutPoisoningCompletion(t *testing.T) {
	fs := confident(twoFindings(), 0.9)
	reviewer := &deepLLM{
		general:  []llms.Response{submit(t, fs[:1])},
		security: []llms.Response{submit(t, nil)},
		sweepErr: errors.New("upstream 503"),
		grades:   gradeAll(t, "proven"),
	}
	e, _ := deepEngine(t, reviewer, appRepo(t))
	e.Config.Review.Deep.CoverageSweep = true

	report, err := e.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if got := titles(report); !slices.Equal(got, []string{fs[0].Title}) {
		t.Errorf("findings = %v, want telescope finding preserved when auxiliary sweep fails", got)
	}
	if !report.PipelineComplete() || len(report.FailedStages()) != 0 {
		t.Fatalf("auxiliary sweep failure poisoned PipelineComplete: complete=%v failed=%v", report.PipelineComplete(), report.FailedStages())
	}
	if len(report.StageWarnings) != 1 || report.StageWarnings[0].Stage != "deep-review sweep agent" {
		t.Fatalf("stage warnings = %+v, want non-fatal sweep warning (Rule 10 silence check)", report.StageWarnings)
	}
}

func TestDeepCoverageSweepFailureWithoutGeneralStillMarksReviewIncomplete(t *testing.T) {
	fs := confident(twoFindings(), 0.9)
	reviewer := &deepLLM{
		generalErr: errors.New("upstream 503"),
		security:   []llms.Response{submit(t, fs[:1])},
		sweepErr:   errors.New("upstream 503"),
		grades:     gradeAll(t, "proven"),
	}
	e, _ := deepEngine(t, reviewer, appRepo(t))
	e.Config.Review.Deep.CoverageSweep = true

	report, err := e.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if report.PipelineComplete() {
		t.Fatal("general and sweep failures must keep PipelineComplete false")
	}
	failed := report.FailedStages()
	if !slices.Contains(failed, "deep-review general agent") || !slices.Contains(failed, "deep-review sweep agent") {
		t.Fatalf("failed stages = %v, want both general and sweep named", failed)
	}
}

func TestDeepForcedSubmissionEscalatesConfiguredMaxTokensAfterLengthCutoff(t *testing.T) {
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
	e.Config.Review.Deep.MaxTokens = 6144
	e.Config.Review.Deep.MaxTurns = 4
	e.Config.Review.Deep.CoverageSweep = false

	report, err := e.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Findings) != 1 {
		t.Fatalf("findings = %d, want 1 salvaged via escalated forced rung", len(report.Findings))
	}
	wantCaps := []int{6144, deepTurnMaxTokens}
	if !slices.Equal(reviewer.forcedMaxTokens, wantCaps) {
		t.Fatalf("forced max tokens = %v, want %v", reviewer.forcedMaxTokens, wantCaps)
	}
}

func TestDeepAgentsRespectPerModelTemperatureOnEnsembleSpecs(t *testing.T) {
	primary := &deepLLM{general: []llms.Response{submit(t, nil)}}
	ensemble := &deepLLM{general: []llms.Response{submit(t, nil)}}

	e, _ := deepEngine(t, primary, appRepo(t))
	e.Config.Review.Deep.Agents = []string{config.DeepAgentGeneral}
	e.Config.Review.Deep.Temperature = 0.2
	e.Config.Review.Deep.CoverageSweep = false
	e.Config.Review.Deep.Critique = false

	ensembleTemp := 0.65
	ensembleZero := 0.0
	e.Config.Models.Ensemble = []config.ModelSpec{
		{Provider: "test", Model: "ensemble-temp", Temperature: &ensembleTemp},
		{Provider: "test", Model: "ensemble-zero", Temperature: &ensembleZero},
		{Provider: "test", Model: "ensemble-inherit"},
	}
	resolved := e.Config.Models.ResolveEnsemble(nil)
	if len(resolved) != 3 {
		t.Fatalf("resolved ensemble len = %d, want 3", len(resolved))
	}
	ensembleZeroLLM := &deepLLM{general: []llms.Response{submit(t, nil)}}
	ensembleInherit := &deepLLM{general: []llms.Response{submit(t, nil)}}
	e.Roles.Build = func(spec config.ModelSpec) (*llm.Client, error) {
		switch spec.Model {
		case "ensemble-temp":
			return llm.NewClientForTest(ensemble, spec), nil
		case "ensemble-zero":
			return llm.NewClientForTest(ensembleZeroLLM, spec), nil
		case "ensemble-inherit":
			return llm.NewClientForTest(ensembleInherit, spec), nil
		default:
			return nil, fmt.Errorf("unexpected build for %s", spec.Model)
		}
	}

	if _, err := e.Review(context.Background(), vcs.Ref{}); err != nil {
		t.Fatal(err)
	}
	if len(primary.sampling) == 0 || primary.sampling[0].Temperature == nil || *primary.sampling[0].Temperature != 0.2 {
		t.Fatalf("primary temperature = %+v, want deep default 0.2", primary.sampling)
	}
	if len(ensemble.sampling) == 0 || ensemble.sampling[0].Temperature == nil || *ensemble.sampling[0].Temperature != 0.65 {
		t.Fatalf("ensemble explicit temperature = %+v, want per-model 0.65", ensemble.sampling)
	}
	if len(ensembleZeroLLM.sampling) == 0 || ensembleZeroLLM.sampling[0].Temperature == nil || *ensembleZeroLLM.sampling[0].Temperature != 0.0 {
		t.Fatalf("ensemble explicit zero temperature = %+v, want per-model 0.0", ensembleZeroLLM.sampling)
	}
	if len(ensembleInherit.sampling) == 0 || ensembleInherit.sampling[0].Temperature == nil || *ensembleInherit.sampling[0].Temperature != 0.2 {
		t.Fatalf("ensemble inherited temperature = %+v, want deep default 0.2", ensembleInherit.sampling)
	}
}

func TestShardForMicroscopeGivesLargeFilesSoloShardsAndCapsFanOut(t *testing.T) {
	makeEntry := func(path string, changed int) bundle.Entry {
		lines := make([]diff.Line, changed)
		for i := range lines {
			lines[i] = diff.Line{Kind: diff.LineAdded}
		}
		return bundle.Entry{File: &diff.File{Path: path, Hunks: []diff.Hunk{{Lines: lines}}}}
	}
	b := bundle.Batch{Entries: []bundle.Entry{
		makeEntry("small1.go", 10),
		makeEntry("big.go", 150),
		makeEntry("small2.go", 20),
		makeEntry("small3.go", 25),
	}}
	shards := shardForMicroscope(b, 2, 120, 12)
	if len(shards) != 3 {
		t.Fatalf("got %d shards, want 3 ([small1], [big], [small2, small3])", len(shards))
	}
	if len(shards[0].Entries) != 1 || len(shards[1].Entries) != 1 || len(shards[2].Entries) != 2 {
		t.Fatalf("shard sizes = [%d, %d, %d], want [1, 1, 2]", len(shards[0].Entries), len(shards[1].Entries), len(shards[2].Entries))
	}

	many := bundle.Batch{Entries: make([]bundle.Entry, 30)}
	for i := range many.Entries {
		many.Entries[i] = makeEntry(fmt.Sprintf("f%02d.go", i), 10)
	}
	capped := shardForMicroscope(many, 2, 120, 12)
	if len(capped) > 12 {
		t.Fatalf("capped shards = %d, want <= 12", len(capped))
	}
	total := 0
	for _, s := range capped {
		total += len(s.Entries)
	}
	if total != 30 {
		t.Fatalf("capped total entries = %d, want 30", total)
	}
}

func TestShardBatchSplitsLargeBatchesIntoBalancedShards(t *testing.T) {
	makeBatch := func(n int) bundle.Batch {
		entries := make([]bundle.Entry, n)
		return bundle.Batch{Entries: entries}
	}
	if shards := shardBatch(makeBatch(10), 10); len(shards) != 1 || len(shards[0].Entries) != 10 {
		t.Fatalf("10 files with max 10 gave %d shards, want 1", len(shards))
	}
	shards := shardBatch(makeBatch(16), 10)
	if len(shards) != 2 || len(shards[0].Entries) != 8 || len(shards[1].Entries) != 8 {
		t.Fatalf("16 files with max 10 gave %d shards (%d, %d), want 2 shards of 8", len(shards), len(shards[0].Entries), len(shards[1].Entries))
	}
	shards25 := shardBatch(makeBatch(25), 10)
	total := 0
	for _, s := range shards25 {
		if len(s.Entries) > 10 {
			t.Errorf("shard size %d exceeds max 10", len(s.Entries))
		}
		total += len(s.Entries)
	}
	if len(shards25) != 3 || total != 25 {
		t.Fatalf("25 files gave %d shards totaling %d entries, want 3 totaling 25", len(shards25), total)
	}
}

func TestDeepCritiqueExecutesLookupTurnsBeforeGrading(t *testing.T) {
	fs := confident(twoFindings(), 0.9)
	reviewer := &deepLLM{
		general:  []llms.Response{submit(t, fs)},
		security: []llms.Response{submit(t, nil)},
		critiqueReplies: []llms.Response{
			{ToolCalls: []llms.ToolCall{
				{ID: "c1", Function: &llms.FunctionCall{Name: "read_file", Arguments: `{"path":"app.go","start_line":1,"end_line":20}`}},
				{ID: "c2", Function: &llms.FunctionCall{Name: "list_files", Arguments: `{"path":"."}`}},
			}},
			*gradeAll(t, "proven", "unsupported"),
		},
	}
	e, _ := deepEngine(t, reviewer, appRepo(t))
	e.Config.Review.Deep.CoverageSweep = false

	report, err := e.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if reviewer.critiqued != 2 {
		t.Fatalf("critique turns = %d, want 2 (one lookup turn plus one grading turn)", reviewer.critiqued)
	}
	if !strings.Contains(reviewer.critiqueRequest, "app.go") {
		t.Errorf("second critique turn did not receive lookup output: %q", reviewer.critiqueRequest)
	}
	if got := titles(report); !slices.Equal(got, []string{fs[0].Title}) {
		t.Errorf("findings = %v, want only the proven finding %q", got, fs[0].Title)
	}
}

func TestParseSubmissionRejectsNullWithoutNilWrap(t *testing.T) {
	_, err := parseSubmission("null")
	if err == nil {
		t.Fatal("parseSubmission(\"null\") succeeded, want error")
	}
	if strings.Contains(err.Error(), "%!w") {
		t.Errorf("parseSubmission(\"null\") error = %q, must not wrap a nil error", err.Error())
	}
}

func TestParseSubmissionRecoversTrailingStopTagAndRejectsCorruptedTrailers(t *testing.T) {
	valid := `{"findings":[{"path":"app.go","line":4,"severity":"warning","class":"correctness","title":"Nil check missing","rationale":"panics on nil","confidence":0.85}]}`
	for _, tc := range []struct {
		name    string
		raw     string
		wantOK  bool
		wantLen int
	}{
		{"deepseek DSML stop tag trailer", valid + "<｜DSML｜function_calls>", true, 1},
		{"xml closing tool_call trailer", valid + "\n</tool_call>", true, 1},
		{"markdown fence trailer", valid + "\n```", true, 1},
		{"empty findings with trailing tag", `{"findings":[]}<|im_end|>`, true, 0},
		{"truncated json fails for repair", `{"findings":[{"path":"app.go"`, false, 0},
		{"non-tag trailing junk fails for repair", valid + ` trailing garbage`, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := parseSubmission(tc.raw)
			if tc.wantOK {
				if err != nil {
					t.Fatalf("parseSubmission() error = %v, want nil", err)
				}
				if len(res.Findings) != tc.wantLen {
					t.Errorf("findings = %d, want %d", len(res.Findings), tc.wantLen)
				}
				return
			}
			if err == nil {
				t.Fatalf("parseSubmission(%q) succeeded with %+v, want error", tc.raw, res)
			}
		})
	}
}

func TestUnsetMaxTokensStillGrantsRoomOnEveryForcedSubmissionRung(t *testing.T) {
	fs := confident(twoFindings(), 0.9)
	reviewer := &deepLLM{
		general:  []llms.Response{lookup("app.go")},
		security: []llms.Response{submit(t, nil)},
		forcedReplies: []llms.Response{
			submit(t, fs[:1]),
		},
		grades: gradeAll(t, "proven"),
	}
	e, _ := deepEngine(t, reviewer, appRepo(t))
	e.Config.Review.Deep.Reasoning = config.ReasoningMedium
	e.Config.Review.Deep.MaxTokens = 0
	e.Config.Review.Deep.MaxTurns = 1
	e.Config.Review.Deep.CoverageSweep = false

	if _, err := e.Review(context.Background(), vcs.Ref{}); err != nil {
		t.Fatal(err)
	}
	want := []int{compactForcedOffMaxTokens}
	if !slices.Equal(reviewer.forcedMaxTokens, want) {
		t.Errorf("forced max tokens = %v, want %v", reviewer.forcedMaxTokens, want)
	}
	if len(reviewer.forcedOff) != 1 || !reviewer.forcedOff[0] {
		t.Errorf("forced off flags = %v, want [true]", reviewer.forcedOff)
	}
}

func TestCompactDeepForcedSubmissionUsesNoReasoningAndBoundedOutput(t *testing.T) {
	fs := confident(twoFindings(), 0.9)
	reviewer := &deepLLM{
		general:       []llms.Response{lookup("app.go")},
		security:      []llms.Response{submit(t, nil)},
		forcedReplies: []llms.Response{submit(t, fs[:1])},
		grades:        gradeAll(t, "proven"),
	}
	e, _ := deepEngine(t, reviewer, appRepo(t))
	e.CompactDeep = true
	e.Config.Review.Deep.Agents = []string{config.DeepAgentGeneral}
	e.Config.Review.Deep.Reasoning = config.ReasoningMedium
	e.Config.Review.Deep.CoverageSweep = false

	if _, err := e.Review(context.Background(), vcs.Ref{}); err != nil {
		t.Fatal(err)
	}
	wantTokens := []int{compactForcedOffMaxTokens}
	if !slices.Equal(reviewer.forcedMaxTokens, wantTokens) {
		t.Errorf("compact forced max tokens = %v, want %v", reviewer.forcedMaxTokens, wantTokens)
	}
	if len(reviewer.forcedOff) != 1 || !reviewer.forcedOff[0] {
		t.Errorf("compact forced off flags = %v, want [true]", reviewer.forcedOff)
	}
}

func TestCompactDeepReasoningOffCapsForcedSubmissionOutput(t *testing.T) {
	fs := confident(twoFindings(), 0.9)
	reviewer := &deepLLM{
		general:       []llms.Response{lookup("app.go")},
		forcedReplies: []llms.Response{submit(t, fs[:1])},
		grades:        gradeAll(t, "proven"),
	}
	e, _ := deepEngine(t, reviewer, appRepo(t))
	e.CompactDeep = true
	e.Config.Review.Deep.Agents = []string{config.DeepAgentGeneral}
	e.Config.Review.Deep.Reasoning = config.ReasoningOff
	e.Config.Review.Deep.CoverageSweep = false

	if _, err := e.Review(context.Background(), vcs.Ref{}); err != nil {
		t.Fatal(err)
	}
	wantTokens := []int{compactForcedOffMaxTokens}
	if !slices.Equal(reviewer.forcedMaxTokens, wantTokens) {
		t.Errorf("compact reasoning-off forced max tokens = %v, want %v", reviewer.forcedMaxTokens, wantTokens)
	}
}

func TestCritiqueReasoningUsesMediumInCompactModeUnlessExplicit(t *testing.T) {
	cfg := config.Defaults()
	cfg.Review.Deep.Reasoning = config.ReasoningOff
	e := &Engine{Config: cfg, CompactDeep: true}
	if got := e.critiqueReasoning(); got != config.ReasoningMedium {
		t.Errorf("default CompactDeep critiqueReasoning = %q, want medium", got)
	}

	eFull := &Engine{Config: cfg, CompactDeep: false}
	if got := eFull.critiqueReasoning(); got != config.ReasoningOff {
		t.Errorf("non-compact critiqueReasoning = %q, want off", got)
	}

	cfgHigh := config.Defaults()
	cfgHigh.Review.Deep.Reasoning = config.ReasoningHigh
	eHigh := &Engine{Config: cfgHigh, CompactDeep: true}
	if got := eHigh.critiqueReasoning(); got != config.ReasoningHigh {
		t.Errorf("CompactDeep with high reasoning = %q, want high", got)
	}
}

func TestStripMessageReasoningClearsPriorTracesWithoutMutatingInput(t *testing.T) {
	orig := []llms.Message{
		{Role: llms.RoleUser, Content: "diff"},
		{Role: llms.RoleAssistant, Content: "checking", Reasoning: &llms.ReasoningContent{Content: "thought"}},
	}
	stripped := stripMessageReasoning(orig)
	if stripped[1].Reasoning != nil {
		t.Fatalf("stripped reasoning = %+v, want nil", stripped[1].Reasoning)
	}
	if orig[1].Reasoning == nil {
		t.Fatal("stripMessageReasoning mutated the input slice")
	}
}

func TestCompactSweepReasoningDropsHigherEffortWithoutUpgradingOff(t *testing.T) {
	cases := []struct {
		in   config.ReasoningLevel
		want config.ReasoningLevel
	}{
		{config.ReasoningHigh, config.ReasoningLow},
		{config.ReasoningMedium, config.ReasoningLow},
		{config.ReasoningLow, config.ReasoningLow},
		{config.ReasoningOff, config.ReasoningOff},
		{"", config.ReasoningLow},
	}
	for _, tc := range cases {
		if got := compactSweepReasoning(tc.in); got != tc.want {
			t.Errorf("compactSweepReasoning(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestSweepRelevantBatchIncludesTestsAndStylesWhileExcludingDocsLockfilesAndLocales(t *testing.T) {
	paths := []string{
		"pkg/handler.go",
		"pkg/handler_test.go",
		"tests/test_queue.py",
		"testsuite/test_worker.py",
		"web/widget.spec.ts",
		"web/widget.test.tsx",
		"app/assets/stylesheets/header.scss",
		"apps/web/public/static/locales/en/common.json",
		"go.sum",
		"go.work.sum",
		"README.md",
	}
	entries := make([]bundle.Entry, len(paths))
	for i, p := range paths {
		entries[i] = bundle.Entry{File: &diff.File{Path: p}}
	}
	got := sweepRelevantBatch(bundle.Batch{Entries: entries})
	want := []string{
		"pkg/handler.go",
		"pkg/handler_test.go",
		"tests/test_queue.py",
		"testsuite/test_worker.py",
		"web/widget.spec.ts",
		"web/widget.test.tsx",
		"app/assets/stylesheets/header.scss",
	}
	if !slices.Equal(got.Paths(), want) {
		t.Errorf("sweepRelevantBatch paths = %v, want %v", got.Paths(), want)
	}
	// Security agent must still exclude test files.
	for _, testPath := range []string{"pkg/handler_test.go", "tests/test_queue.py", "testsuite/test_worker.py", "web/widget.spec.ts"} {
		if securityRelevantPath(testPath) {
			t.Errorf("securityRelevantPath(%q) = true, want false", testPath)
		}
	}
}

func TestDeepAgentAppliesDefaultTurnMaxTokensWhenUnset(t *testing.T) {
	reviewer := &deepLLM{
		general:  []llms.Response{submit(t, nil)},
		security: []llms.Response{submit(t, nil)},
	}
	e, _ := deepEngine(t, reviewer, appRepo(t))
	e.Config.Review.Deep.Agents = []string{config.DeepAgentGeneral}
	e.Config.Review.Deep.MaxTokens = 0
	e.Config.Review.Deep.CoverageSweep = false

	if _, err := e.Review(context.Background(), vcs.Ref{}); err != nil {
		t.Fatal(err)
	}
	if len(reviewer.sampling) == 0 || reviewer.sampling[0].MaxTokens == nil || *reviewer.sampling[0].MaxTokens != deepTurnMaxTokens {
		t.Fatalf("sampling[0].MaxTokens = %+v, want %d", reviewer.sampling, deepTurnMaxTokens)
	}
}
