package review

import (
	"context"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

func twoClaims() []Finding {
	return []Finding{claimed, {Path: claimed.Path, Line: claimed.Line + 1, Severity: "error", Class: "correctness", Title: "other"}}
}

func TestTheCountOfAnswersSaysHowManyExpertsRepliedAndHowManyCouldNotBeUsed(t *testing.T) {
	cases := map[string]struct {
		response           string
		answered, unusable int
	}{
		"every answer unusable": {`{"reason":"looks fine"}`, 2, 2},
		"every answer usable":   {`{"verdict":"confirmed","reason":"it holds"}`, 2, 0},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			v := newValidator(&scriptedLLM{fallback: c.response}, config.Validation{Enabled: true})

			_, _, _, got := v.validateCounted(context.Background(), twoClaims(), claimedCode)

			if got.Answered != c.answered || got.Unusable != c.unusable {
				t.Errorf("answers = %+v, want %d answered and %d unusable", got, c.answered, c.unusable)
			}
		})
	}
}

// The figure is read as "N of M", so M has to be the findings an expert replied about and not
// every finding in the review. These three were never put to one.
func TestAFindingNeverPutToAnExpertIsNotCountedAsAnswered(t *testing.T) {
	model := &scriptedLLM{fallback: `{"reason":"looks fine"}`}
	v := newValidator(model, config.Validation{Enabled: true})
	elsewhere := Finding{Path: "not/shown.go", Line: 1, Severity: "error", Class: "correctness", Title: "no code for this file"}

	_, _, failures, got := v.validateCounted(context.Background(), []Finding{claimed, elsewhere}, claimedCode)

	if model.callCount() != 1 {
		t.Fatalf("expert calls = %d, want 1: the file with no code is never asked", model.callCount())
	}
	if got.Answered != 1 || got.Unusable != 1 {
		t.Errorf("answers = %+v, want 1 answered and 1 unusable", got)
	}
	if len(failures) != 1 {
		t.Errorf("failures = %+v, want the finding with no code reported as unchecked", failures)
	}
}

func TestAnOutageIsNotCountedAsAnswersOfAnyKind(t *testing.T) {
	v := newValidator(&scriptedLLM{err: context.DeadlineExceeded}, config.Validation{Enabled: true})

	_, _, _, got := v.validateCounted(context.Background(), twoClaims(), claimedCode)

	if got != (ExpertAnswers{Considered: 2}) {
		t.Errorf("answers = %+v, want 2 considered and none answered: nothing was answered", got)
	}
}

func TestTheSummarySaysHowManyExpertAnswersCouldNotBeUsed(t *testing.T) {
	report := &Report{ExpertAnswers: ExpertAnswers{Answered: 7, Unusable: 3}}

	got := expertAnswerNotice(report)

	if !strings.Contains(got, "3 of 7 expert answers could not be used") {
		t.Errorf("the notice does not count them: %q", got)
	}
	if !strings.Contains(got, "kept and marked not settled") {
		t.Errorf("the notice does not say what became of the findings: %q", got)
	}
}

// Silence has to mean there was nothing to say: a review whose experts all answered usably, one
// with validation off, and one that never asked carry no such line.
func TestNoLineIsPrintedWhenNoExpertAnswerWasUnusable(t *testing.T) {
	for name, a := range map[string]ExpertAnswers{
		"validation did not run": {},
		"every answer usable":    {Answered: 5},
	} {
		if got := expertAnswerNotice(&Report{ExpertAnswers: a}); got != "" {
			t.Errorf("%s: printed %q", name, got)
		}
		body := renderSummary(&Report{ExpertAnswers: a, Findings: []Finding{claimed}}, config.Defaults())
		if strings.Contains(body, "expert answers could not be used") {
			t.Errorf("%s: the summary carries the line:\n%s", name, body)
		}
	}
}

// The line sits with the stage notices and is not a prose setting: a reader who turned the
// walkthrough off has not asked to stop being told the check did not decide.
func TestTheLineSurvivesTheWalkthroughBeingTurnedOffAndIsNotAFailedStage(t *testing.T) {
	cfg := config.Defaults()
	cfg.Review.Summary = false
	report := &Report{ExpertAnswers: ExpertAnswers{Answered: 1, Unusable: 1}, Findings: []Finding{claimed}}

	body := renderSummary(report, cfg)

	if !strings.Contains(body, "1 of 1 expert answers could not be used") {
		t.Errorf("the line was lost with the walkthrough off:\n%s", body)
	}
	if strings.Contains(body, "did not complete") || !report.PipelineComplete() {
		t.Errorf("an unusable answer was reported as a stage that did not complete")
	}
}

// Wired through a whole review: the count has to travel from the validator to the published
// summary, and the stage must stay complete so the exit code does not change.
func TestAReviewWhoseExpertAnswersAreUnusablePublishesTheCountAndKeepsTheStageComplete(t *testing.T) {
	finding := Finding{Path: "app.go", Line: 4, Severity: "error", Class: "correctness", Title: "Ignored HTTP error", Rationale: "The response can be nil."}
	model := &scriptedLLM{byPrompt: map[string]string{
		"Review the following changes": mustJSON(t, Result{Findings: []Finding{finding}}),
		"triaging findings":            mustJSON(t, TriageResult{Verdicts: verdictsFor([]Finding{finding})}),
	}}
	expert := &scriptedLLM{fallback: `{"reason":"looks fine"}`}
	provider := &stubProvider{diff: engineDiff}
	engine := newEngine(t, model, provider, func(cfg *config.Config) { cfg.Validation.Enabled = true })
	engine.Roles.Validate = llm.NewClientForTest(expert, engine.Config.Models.Default)

	report, err := engine.Review(t.Context(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}

	if expert.callCount() == 0 || provider.published == nil {
		t.Fatalf("validation or publication did not run: %d expert calls", expert.callCount())
	}
	if report.ExpertAnswers.Unusable != 1 || report.ExpertAnswers.Answered != 1 {
		t.Errorf("report.ExpertAnswers = %+v, want 1 of 1", report.ExpertAnswers)
	}
	if !report.PipelineComplete() {
		t.Errorf("stages = %+v: an unusable answer failed the stage again (#314)", report.Stages)
	}
	if !strings.Contains(provider.published.Summary, "1 of 1 expert answers could not be used") {
		t.Errorf("the published summary does not say so:\n%s", provider.published.Summary)
	}
}

// A finding whose evidence does not fit the expert's prompt is not put to one, and it carries no
// failure either, so only the abstention keeps it out of the figure.
func TestAFindingWhoseEvidenceDoesNotFitIsNotCountedAsAnswered(t *testing.T) {
	model := &scriptedLLM{fallback: `{"reason":"looks fine"}`}
	v := newValidator(model, config.Validation{Enabled: true})
	v.PromptTokenLimit = 1
	big := Finding{Path: "shared.go", Line: 1, Class: "correctness", Title: "contract failure",
		TaskContext: &TaskContext{ID: "t", Text: "a task with more source than the limit", Lines: map[string]int{"shared.go": 3}}}

	_, _, failures, got := v.validateCounted(context.Background(), []Finding{big}, nil)

	if model.callCount() != 0 || len(failures) != 0 {
		t.Fatalf("setup: %d expert calls, failures %+v, want the finding to abstain with no call and no failure", model.callCount(), failures)
	}
	if got != (ExpertAnswers{Considered: 1, Abstained: 1}) {
		t.Errorf("answers = %+v, want one considered and abstained, none answered, unusable or skipped by class: no expert was asked", got)
	}
}

// The line is what tells a reader the validator answered badly, so it is never the part that is
// left out when the practices block needs the room.
func TestTheLineAboutUnusableExpertAnswersIsNeverAnOptionalPart(t *testing.T) {
	report := &Report{ExpertAnswers: ExpertAnswers{Answered: 4, Unusable: 2, Considered: 9, ClassNotValidated: 2, Abstained: 1}}

	var carriers []summaryPart
	for _, p := range summaryParts(report, config.Defaults()) {
		for _, line := range []string{"expert answers could not be used", "their class is not in validation.classes", "their evidence did not fit"} {
			if strings.Contains(p.text, line) {
				carriers = append(carriers, p)
				if p.optional {
					t.Errorf("the line %q may be left out whole under size pressure", line)
				}
			}
		}
	}

	if len(carriers) != 3 {
		t.Fatalf("%d line(s) found in the summary parts, want 3", len(carriers))
	}
}

// Rule 10 for the stage: a review where validation was on and a finding's class is not validated
// says so, with the count out of what the stage was handed, and the expert is never called.
func TestAFindingInAClassNobodyValidatesIsCountedAsNotPutToAnExpert(t *testing.T) {
	model := &scriptedLLM{fallback: `{"verdict":"confirmed","reason":"it holds"}`}
	v := newValidator(model, config.Validation{Enabled: true, Classes: []config.Class{"performance"}})

	_, _, _, got := v.validateCounted(context.Background(), twoClaims(), claimedCode)

	if got.Considered != 2 || got.ClassNotValidated != 2 || got.Answered != 0 {
		t.Errorf("answers = %+v, want 2 considered, 2 in a class not validated, 0 answered", got)
	}
	if model.callCount() != 0 {
		t.Errorf("expert calls = %d, want 0", model.callCount())
	}
	line := expertAnswerNotice(&Report{ExpertAnswers: got})
	if !strings.Contains(line, "2 of 2 findings were not put to an expert") || !strings.Contains(line, "validation.classes") {
		t.Errorf("notice = %q, want the count and the reason", line)
	}
}

func TestAClassThatIsValidatedIsNotCountedAsSkipped(t *testing.T) {
	v := newValidator(&scriptedLLM{fallback: `{"verdict":"confirmed","reason":"it holds"}`}, config.Validation{Enabled: true})

	_, _, _, got := v.validateCounted(context.Background(), twoClaims(), claimedCode)

	if got.ClassNotValidated != 0 || got.Considered != 2 || got.Answered != 2 {
		t.Errorf("answers = %+v, want none skipped and 2 answered", got)
	}
	if line := expertAnswerNotice(&Report{ExpertAnswers: got}); line != "" {
		t.Errorf("notice = %q, want nothing when every finding was asked", line)
	}
}

// Silence is for a stage that did not run. Off, or on with no findings, is the zero value and
// prints nothing, which is the difference from a stage that ran and asked nobody.
func TestAStageThatDidNotRunPrintsNoLineAboutFindingsNotPutToAnExpert(t *testing.T) {
	off := &Validator{}
	if _, _, _, got := off.validateCounted(context.Background(), twoClaims(), claimedCode); got != (ExpertAnswers{}) {
		t.Errorf("a validator with no client counted %+v", got)
	}
	engine := newEngine(t, &scriptedLLM{fallback: `{}`}, &stubProvider{diff: engineDiff}, nil)
	_, _, _, got := engine.validateFindings(context.Background(), twoClaims(), nil)
	if got != (ExpertAnswers{}) || expertAnswerNotice(&Report{ExpertAnswers: got}) != "" {
		t.Errorf("validation off: answers = %+v, want the zero value and no line", got)
	}
}

// The denominator is every finding the stage was handed, and the three counts do not overlap.
func TestTheCountsOfAMixedReviewAddUpToWhatTheStageWasHanded(t *testing.T) {
	model := &scriptedLLM{fallback: `{"verdict":"confirmed","reason":"it holds"}`}
	v := newValidator(model, config.Validation{Enabled: true, Classes: []config.Class{config.ClassSecurity}})

	_, _, _, got := v.validateCounted(context.Background(), twoClaims(), claimedCode)

	if got.Considered != 2 || got.ClassNotValidated != 1 || got.Answered != 1 || got.Abstained != 0 {
		t.Errorf("answers = %+v, want 2 considered: 1 answered, 1 in a class not validated", got)
	}
}

func TestAFindingWhoseEvidenceDidNotFitIsCountedAndSaidInTheSummary(t *testing.T) {
	v := newValidator(&scriptedLLM{fallback: `{"reason":"looks fine"}`}, config.Validation{Enabled: true})
	v.PromptTokenLimit = 1
	big := Finding{Path: "shared.go", Line: 1, Class: "correctness", Title: "contract failure",
		TaskContext: &TaskContext{ID: "t", Text: "a task with more source than the limit", Lines: map[string]int{"shared.go": 3}}}

	_, _, _, got := v.validateCounted(context.Background(), []Finding{big}, nil)

	if got.Abstained != 1 || got.Considered != 1 || got.Answered != 0 {
		t.Errorf("answers = %+v, want the one finding abstained", got)
	}
	if line := expertAnswerNotice(&Report{ExpertAnswers: got}); !strings.Contains(line, "1 of 1 findings were not put to an expert: their evidence did not fit") {
		t.Errorf("notice = %q", line)
	}
}

// Validation on with nothing to check is the zero value, so it is not mistaken for a stage that asked nobody.
func TestValidationOnWithNoFindingsReportsNothing(t *testing.T) {
	engine := newEngine(t, &scriptedLLM{fallback: `{}`}, &stubProvider{diff: engineDiff}, func(cfg *config.Config) { cfg.Validation.Enabled = true })

	_, _, _, got := engine.validateFindings(context.Background(), nil, nil)

	if got != (ExpertAnswers{}) || expertAnswerNotice(&Report{ExpertAnswers: got}) != "" {
		t.Errorf("answers = %+v, want the zero value and no line", got)
	}
}
