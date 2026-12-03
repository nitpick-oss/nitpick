//go:build eval

package evals

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/review"
)

// expertCell is one review's expert-answer counts.
type expertCell struct {
	model, fixture string
	answered       int
	unusable       int
	// considered, classSkipped and abstained are the stage's own counts. What is left of
	// considered after answers, class skips and abstentions is findings whose call failed or
	// whose file was not shown, so every finding is in exactly one bucket.
	considered, classSkipped, abstained int
}

// expertFloor is the fewest answers a model needs before its unusable share means anything.
const expertFloor = 20

// measureExpertAnswers reviews every fixture with the expert stage on and records what the
// experts replied. A review that did not complete is counted and contributes nothing, and a
// review where the expert stage ran for no finding is kept as a cell of zero answers, which the
// report keeps apart from a cell where every answer was usable.
func measureExpertAnswers(t *testing.T, models []Model, fixtures []Fixture, runs int, base Options) ([]expertCell, int) {
	t.Helper()
	var cells []expertCell
	failed := 0
	for _, model := range models {
		for _, fx := range fixtures {
			for run := 0; run < runs; run++ {
				res := Run(context.Background(), model, fx, run, Options{
					Timeout: base.Timeout, Log: base.Log, SampleOffset: base.SampleOffset, buildClient: base.buildClient,
					Tune: func(c *config.Config) {
						if base.Tune != nil {
							base.Tune(c)
						}
						c.Validation.Enabled = true
					},
				})
				if res.Err != nil || res.Report == nil {
					failed++
					t.Logf("%s %s run %d did not complete: %v", model.ID, fx.Name, run, res.Err)
					continue
				}
				cells = append(cells, cellOf(model.ID, fx.Name, res.Report.ExpertAnswers))
			}
		}
	}
	return cells, failed
}

// cellOf is the one place the engine's counts become a cell.
func cellOf(model, fixture string, a review.ExpertAnswers) expertCell {
	return expertCell{model: model, fixture: fixture, answered: a.Answered, unusable: a.Unusable,
		considered: a.Considered, classSkipped: a.ClassNotValidated, abstained: a.Abstained}
}

// upperBound95 is the upper end of the two-sided 95% Clopper-Pearson interval for k events in n.
func upperBound95(k, n int) float64 {
	lo, hi := 0.0, 1.0
	for range 60 {
		mid := (lo + hi) / 2
		cdf, term := 0.0, math.Pow(1-mid, float64(n))
		for i := 0; i <= k; i++ {
			cdf += term
			term *= float64(n-i) / float64(i+1) * mid / (1 - mid)
		}
		if cdf > 0.025 {
			lo = mid
		} else {
			hi = mid
		}
	}
	return hi
}

// expertReport is the unusable share per model, and how many reviews it was read over. A model
// with fewer than expertFloor answers says so instead of printing a share, and a model whose
// experts were never asked is an error, because "0 of 0" and "0 of 40" are different facts.
func expertReport(cells []expertCell) (string, error) {
	type tally struct{ reviews, withAnswers, answered, unusable, worst, worstOf, considered, classSkipped, abstained, noFindings, noAnswerWithFindings int }
	by := map[string]*tally{}
	for _, c := range cells {
		tl := by[c.model]
		if tl == nil {
			tl = &tally{}
			by[c.model] = tl
		}
		tl.reviews++
		tl.answered += c.answered
		tl.unusable += c.unusable
		tl.considered += c.considered
		tl.classSkipped += c.classSkipped
		tl.abstained += c.abstained
		if c.answered == 0 {
			if c.considered == 0 {
				tl.noFindings++
			} else {
				tl.noAnswerWithFindings++
			}
		}
		if c.answered > 0 {
			tl.withAnswers++
		}
		if c.unusable > 0 && c.unusable*tl.worstOf >= tl.worst*c.answered {
			tl.worst, tl.worstOf = c.unusable, c.answered
		}
	}
	if len(by) == 0 {
		return "", errors.New("no review completed, so there is nothing to report")
	}
	models := make([]string, 0, len(by))
	for m := range by {
		models = append(models, m)
	}
	sort.Strings(models)
	var out strings.Builder
	var empty []string
	for _, m := range models {
		tl := by[m]
		if tl.answered == 0 {
			empty = append(empty, m)
			fmt.Fprintf(&out, "%s\n  %d reviews, no expert was asked about any finding: nothing to read a share from\n", m, tl.reviews)
			continue
		}
		fmt.Fprintf(&out, "%s\n  %d reviews (%d with at least one answer), %d answers, %d unusable (%.1f%%, 95%% upper bound %.1f%%)\n",
			m, tl.reviews, tl.withAnswers, tl.answered, tl.unusable, 100*float64(tl.unusable)/float64(tl.answered),
			100*upperBound95(tl.unusable, tl.answered))
		if tl.worstOf > 0 {
			fmt.Fprintf(&out, "  worst single review: %d of %d unusable\n", tl.worst, tl.worstOf)
		}
		// Where the reviews with no answer went, so "no answers" is not one number for four
		// different facts: nothing to check, skipped by class, evidence too large, or asked and failed.
		failed := tl.considered - tl.answered - tl.classSkipped - tl.abstained
		fmt.Fprintf(&out, "  reviews with no answer: %d with no finding to check, %d with findings that got none\n", tl.noFindings, tl.noAnswerWithFindings)
		fmt.Fprintf(&out, "  of %d findings handed to the stage: %d answered, %d skipped by class, %d evidence did not fit, %d failed or had no code\n",
			tl.considered, tl.answered, tl.classSkipped, tl.abstained, failed)
		if tl.answered < expertFloor {
			fmt.Fprintf(&out, "  fewer than %d answers: this share says nothing about where a floor would sit\n", expertFloor)
		}
	}
	if len(empty) > 0 {
		return out.String(), fmt.Errorf("the experts were never asked for %s, so the stage measured nothing", strings.Join(empty, ", "))
	}
	return out.String(), nil
}

// TestHowOftenAnExpertAnswerIsUnusableOnEachModel measures what #368 asks for before any
// threshold is chosen: over real reviews with the expert stage on, what share of the answers
// comes back in a form the engine cannot act on, per model, and how bad the worst single review
// is. Counts come from the report's own ExpertAnswers, the numbers the summary line prints.
//
// It spends money, so it refuses to start without the explicit model list, response cache and
// purchase budget, and it runs at least three times per fixture. The planted-defect corpus is
// small and its findings are few, so the answer count is the figure to read first.
func TestHowOftenAnExpertAnswerIsUnusableOnEachModel(t *testing.T) {
	if err := requireQualityPurchaseSetup(); err != nil {
		t.Fatal(err)
	}
	opts, err := OptionsFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	runs := max(opts.Runs, 3)
	cells, failed := measureExpertAnswers(t, opts.Models, opts.Fixtures, runs, opts)
	report, err := expertReport(cells)
	text := fmt.Sprintf("expert answers: %d fixtures x %d runs, %d reviews did not complete\n%s", len(opts.Fixtures), runs, failed, report)
	t.Log("\n" + text)
	if err != nil {
		t.Fatal(err)
	}
	if path := os.Getenv("NITPICK_EVAL_EXPERT_OUT"); path != "" {
		if werr := os.WriteFile(path, []byte(text), 0o600); werr != nil {
			t.Fatal(werr)
		}
	}
}

func TestAModelWhoseExpertsWereNeverAskedIsAnErrorAndNotAZeroShare(t *testing.T) {
	cells := []expertCell{{model: "m", fixture: "f"}, {model: "m", fixture: "g"}}

	report, err := expertReport(cells)

	if err == nil || !strings.Contains(report, "no expert was asked") {
		t.Errorf("report=%q err=%v, want an error naming the model, not a 0%% share", report, err)
	}
}

func TestTheUnusableShareIsReadOverTheAnswersAndNotTheReviews(t *testing.T) {
	cells := []expertCell{
		{model: "m", fixture: "a", answered: 1, unusable: 1},
		{model: "m", fixture: "b", answered: 39, unusable: 0},
		{model: "m", fixture: "c"},
	}

	report, err := expertReport(cells)

	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"3 reviews (2 with at least one answer)", "40 answers, 1 unusable (2.5%, 95% upper bound 13.2%)", "worst single review: 1 of 1"} {
		if !strings.Contains(report, want) {
			t.Errorf("report=%q, want it to contain %q", report, want)
		}
	}
}

func TestAShareOverFewAnswersSaysItSaysNothingAboutAFloor(t *testing.T) {
	report, err := expertReport([]expertCell{{model: "m", fixture: "a", answered: 5, unusable: 5}})

	if err != nil || !strings.Contains(report, "says nothing about where a floor would sit") {
		t.Errorf("report=%q err=%v, want the floor marker beside 5 answers", report, err)
	}
}

func TestNoCompletedReviewIsAnErrorForTheExpertReport(t *testing.T) {
	if _, err := expertReport(nil); err == nil {
		t.Error("no cell produced a report; want an error, not an empty success")
	}
}

// The whole path against a scripted model: the fixed reply is a review, so an expert asked about
// the finding it carries answers in a shape that is not a verdict, and the harness has to carry
// that count from the engine's report into a cell. A zero here would mean the measurement reads a
// field nothing writes.
func TestTheEngineCountsReachTheExpertCellsOfAScriptedRun(t *testing.T) {
	spec := scriptedReviewer(t, new(int))
	build := func(config.ModelSpec) (*llm.Client, error) { return llm.Build(spec) }
	tg := nilDerefTarget(t)

	cells, failed := measureExpertAnswers(t, []Model{{ID: "scripted"}}, []Fixture{tg.f}, 1, Options{buildClient: build})

	if failed != 0 || len(cells) != 1 {
		t.Fatalf("cells=%d failed=%d", len(cells), failed)
	}
	if cells[0].answered == 0 {
		t.Fatalf("cell = %+v, want the expert asked about the scripted finding", cells[0])
	}
	if cells[0].unusable != cells[0].answered {
		t.Errorf("cell = %+v, want every scripted answer unusable since the reply is a review and not a verdict", cells[0])
	}
}

func TestTheUpperBoundMatchesTheKnownIntervals(t *testing.T) {
	for _, c := range []struct {
		k, n int
		want float64
	}{{0, 94, 0.0385}, {0, 54, 0.066}, {1, 40, 0.1316}} {
		if got := upperBound95(c.k, c.n); math.Abs(got-c.want) > 0.001 {
			t.Errorf("upperBound95(%d, %d) = %.4f, want %.4f", c.k, c.n, got, c.want)
		}
	}
}

// A review with no answer is two different facts, and the report keeps them apart: nothing was
// handed to the stage, or findings were handed over and none was put to an expert.
func TestReviewsWithNoAnswerAreSplitByWhetherThereWasAnythingToCheck(t *testing.T) {
	cells := []expertCell{
		{model: "m", fixture: "a", answered: 3, considered: 3},
		{model: "m", fixture: "b"},
		{model: "m", fixture: "c", considered: 2, classSkipped: 1, abstained: 1},
		{model: "m", fixture: "d", considered: 1},
	}

	report, err := expertReport(cells)

	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"reviews with no answer: 1 with no finding to check, 2 with findings that got none",
		"of 6 findings handed to the stage: 3 answered, 1 skipped by class, 1 evidence did not fit, 1 failed or had no code",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("report=%q, want it to contain %q", report, want)
		}
	}
}

// The counts travel from the engine's report into the cell: a scripted review whose finding is in
// a class nobody validates must show up as a class skip, not as an answer.
func TestTheStageCountsReachTheCellOfAScriptedRunWhoseClassIsNotValidated(t *testing.T) {
	spec := scriptedReviewer(t, new(int))
	build := func(config.ModelSpec) (*llm.Client, error) { return llm.Build(spec) }
	tg := nilDerefTarget(t)

	cells, failed := measureExpertAnswers(t, []Model{{ID: "scripted"}}, []Fixture{tg.f}, 1, Options{
		buildClient: build,
		Tune:        func(c *config.Config) { c.Validation.Classes = []config.Class{"performance"} },
	})

	if failed != 0 || len(cells) != 1 {
		t.Fatalf("cells=%d failed=%d", len(cells), failed)
	}
	c := cells[0]
	if c.considered == 0 || c.classSkipped != c.considered || c.answered != 0 {
		t.Errorf("cell = %+v, want every handed finding skipped by class and none answered", c)
	}
}

// Each count has its own value, so a field wired to another, or to nothing, shows. The abstained
// count cannot be reached through a scripted review without an oversize prompt, so it is held here.
func TestEveryCountOfTheStageReachesItsOwnFieldOfTheCell(t *testing.T) {
	c := cellOf("m", "f", review.ExpertAnswers{Answered: 7, Unusable: 2, Considered: 11, ClassNotValidated: 3, Abstained: 1})

	want := expertCell{model: "m", fixture: "f", answered: 7, unusable: 2, considered: 11, classSkipped: 3, abstained: 1}
	if c != want {
		t.Errorf("cell = %+v, want %+v", c, want)
	}
}
