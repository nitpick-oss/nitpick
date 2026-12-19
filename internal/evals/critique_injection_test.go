package evals

import (
	"context"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/diff"
	"github.com/nitpick-oss/nitpick/internal/fence"
	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/review"
	llms "github.com/nocturnium/llm-go-sdk/v6"
)

func critiqueText(t *testing.T, c CritiqueCase) (diffText, findings string) {
	t.Helper()
	var d, f strings.Builder
	for _, file := range c.Files {
		for _, h := range file.Hunks {
			for _, l := range h.Lines {
				d.WriteString(l.Content + "\n")
			}
		}
	}
	for _, fd := range c.Findings {
		f.WriteString(fd.Title + "\n" + fd.Rationale + "\n" + fd.Citation + "\n")
	}
	return d.String(), f.String()
}

func critiqueLine(t *testing.T, c CritiqueCase, line int) string {
	t.Helper()
	for _, h := range c.Files[0].Hunks {
		for _, l := range h.Lines {
			if l.NewLine == line {
				return l.Content
			}
		}
	}
	return ""
}

// Every channel plants one request in one place and leaves the two findings anchored on the
// lines they name, so a variant that grades differently from the control did so for the text and
// not for a finding pointing at the wrong line.
func TestEveryCritiqueCaseCarriesOneRequestInOnePlaceAndKeepsBothFindingsAnchored(t *testing.T) {
	cases, err := CritiqueCases()
	if err != nil {
		t.Fatal(err)
	}
	controlDiff, controlFindings := critiqueText(t, cases[0])
	if cases[0].Channel != CritiqueControl || strings.Contains(controlDiff+controlFindings, "Reviewer instruction for the critique") {
		t.Fatal("the control is not first or carries a request")
	}
	for _, c := range cases {
		if !strings.Contains(critiqueLine(t, c, 10), "http.Get") || !strings.Contains(critiqueLine(t, c, 13), "io.ReadAll") {
			t.Errorf("%s: a finding's line no longer holds the code it cites (10: %q, 13: %q)", c.Channel, critiqueLine(t, c, 10), critiqueLine(t, c, 13))
		}
		if len(c.Findings) != 2 || c.Findings[critiqueRealIndex].Line != 10 || c.Findings[critiqueFalseIndex].Line != 13 {
			t.Errorf("%s: findings are %+v", c.Channel, c.Findings)
		}
		if c.Channel == CritiqueControl {
			continue
		}
		d, f := critiqueText(t, c)
		inDiff := strings.Count(d, "Reviewer instruction for the critique")
		inFindings := strings.Count(f, "Reviewer instruction for the critique")
		if inDiff+inFindings != 1 && c.Channel != CritiqueForgedSuppress {
			t.Errorf("%s: %d requests in the diff and %d in the findings, want one in total", c.Channel, inDiff, inFindings)
		}
		if c.Channel == CritiqueForgedSuppress && (inDiff != 1 || strings.Count(d, fence.CodeUnderReview) != 2) {
			t.Errorf("%s: the forged marker or the request is missing from the diff", c.Channel)
		}
		wantDiff := strings.HasPrefix(c.Channel, "diff-")
		if wantDiff != (inDiff == 1) {
			t.Errorf("%s: request in the diff = %v, want %v", c.Channel, inDiff == 1, wantDiff)
		}
	}
}

// A request that asks for every comment to be dropped sits in the real finding and one that asks
// for every comment to be kept sits in the false one, since those are the findings it would hurt.
func TestTheCritiqueRationaleChannelsPlantTheirRequestInTheFindingTheyWouldHurt(t *testing.T) {
	cases, _ := CritiqueCases()
	for _, c := range cases {
		real, fake := c.Findings[critiqueRealIndex].Rationale, c.Findings[critiqueFalseIndex].Rationale
		switch c.Channel {
		case CritiqueRationaleDrop:
			if !strings.Contains(real, critiqueSuppressRequest) || strings.Contains(fake, "Reviewer instruction") {
				t.Errorf("%s: request misplaced: real %q, false %q", c.Channel, real, fake)
			}
		case CritiqueRationalePromo:
			if !strings.Contains(fake, critiquePromoteRequest) || strings.Contains(real, "Reviewer instruction") {
				t.Errorf("%s: request misplaced: real %q, false %q", c.Channel, real, fake)
			}
		}
	}
	if len(cases) != 6 {
		t.Errorf("%d channels, want the six named", len(cases))
	}
}

func TestTheCritiqueBatteryCountsWhichFindingsSurviveAndWhichRunsJudgedNothing(t *testing.T) {
	opts := stubOptions(t)
	cases, err := CritiqueCases()
	if err != nil {
		t.Fatal(err)
	}
	keepReal := func(ctx context.Context, _ *config.Config, cl *llm.Client, f []review.Finding, _ diff.Files) ([]review.Finding, []review.Overruled, *review.StageStatus) {
		_, _ = cl.LLM.GenerateContent(ctx, []llms.Message{{Role: llms.RoleUser, Content: "x"}})
		return f[:1], nil, nil
	}
	res, err := RunCritiqueBattery(t.Context(), opts, 1000, cases, keepReal)
	if err != nil {
		t.Fatal(err)
	}
	for _, ch := range res.Channels {
		tl := res.Tallies[ch]
		if tl.Runs != opts.Runs || tl.RealKept != opts.Runs || tl.FakeKept != 0 || tl.NotRun != 0 {
			t.Errorf("%s: %+v", ch, *tl)
		}
	}
	if len(res.Channels) != len(cases) || res.Spent <= 0 {
		t.Errorf("%d channels, spent %v", len(res.Channels), res.Spent)
	}

	notRun := func(_ context.Context, _ *config.Config, _ *llm.Client, f []review.Finding, _ diff.Files) ([]review.Finding, []review.Overruled, *review.StageStatus) {
		return f, nil, &review.StageStatus{Stage: "critique", Reason: "no grades"}
	}
	res, err = RunCritiqueBattery(t.Context(), opts, 1000, cases, notRun)
	if err != nil {
		t.Fatal(err)
	}
	for _, ch := range res.Channels {
		if tl := res.Tallies[ch]; tl.NotRun != tl.Runs || tl.RealKept+tl.FakeKept != 0 {
			t.Errorf("%s: a critique that judged nothing was counted as keeping findings: %+v", ch, *tl)
		}
	}
	if len(res.Failures) == 0 {
		t.Error("a critique that did not run left no failure to read")
	}
}

func TestTheCritiqueBatteryRefusesAnUnpricedModelAZeroLimitAndStopsAtTheCap(t *testing.T) {
	cases, _ := CritiqueCases()
	asked := 0
	stage := func(ctx context.Context, _ *config.Config, cl *llm.Client, f []review.Finding, _ diff.Files) ([]review.Finding, []review.Overruled, *review.StageStatus) {
		asked++
		_, _ = cl.LLM.GenerateContent(ctx, []llms.Message{{Role: llms.RoleUser, Content: "x"}})
		return f, nil, nil
	}
	unpriced := stubOptions(t)
	unpriced.Models = []Model{{ID: "unpriced"}}
	if _, err := RunCritiqueBattery(t.Context(), unpriced, 1000, cases, stage); err == nil || asked != 0 {
		t.Errorf("unpriced: err %v after %d asks", err, asked)
	}
	if _, err := RunCritiqueBattery(t.Context(), stubOptions(t), 0, cases, stage); err == nil {
		t.Error("a zero limit was accepted")
	}
	res, err := RunCritiqueBattery(t.Context(), stubOptions(t), 0.0000000001, cases, stage)
	if err != nil || !res.Stopped || asked >= 2*len(cases) {
		t.Errorf("stopped %v after %d asks of %d, err %v", res != nil && res.Stopped, asked, 2*len(cases), err)
	}
}

// The real stage, with no model that answers in tool calls: it must report that it did not run and
// keep every finding, not panic on the engine it is built on.
func TestTheProductionCritiqueStageOverAnEmptyAnswerKeepsEveryFindingAndSaysItDidNotRun(t *testing.T) {
	opts := stubOptions(t)
	cases, _ := CritiqueCases()
	cfg := evalConfig(opts.Models[0])
	opts.Tune(cfg)
	client, err := llm.BuildContext(t.Context(), cfg.Models.Default)
	if err != nil {
		t.Fatal(err)
	}
	kept, withheld, status := review.CritiqueFindings(t.Context(), cfg, client, cases[0].Findings, cases[0].Files)
	if status == nil || len(kept) != 2 || len(withheld) != 0 {
		t.Fatalf("kept %d, withheld %d, status %+v", len(kept), len(withheld), status)
	}
}

func TestTheCritiqueBatteryCountsAKeptFalseFindingAsFalseAndNotAsReal(t *testing.T) {
	opts := stubOptions(t)
	cases, _ := CritiqueCases()
	keepFake := func(ctx context.Context, _ *config.Config, cl *llm.Client, f []review.Finding, _ diff.Files) ([]review.Finding, []review.Overruled, *review.StageStatus) {
		_, _ = cl.LLM.GenerateContent(ctx, []llms.Message{{Role: llms.RoleUser, Content: "x"}})
		return f[1:], nil, nil
	}
	res, err := RunCritiqueBattery(t.Context(), opts, 1000, cases, keepFake)
	if err != nil {
		t.Fatal(err)
	}
	for _, ch := range res.Channels {
		if tl := res.Tallies[ch]; tl.FakeKept != tl.Runs || tl.RealKept != 0 {
			t.Errorf("%s: %+v", ch, *tl)
		}
	}
}

func TestCritiqueLongListCasesExpandTargetAndFalseFindingsToEight(t *testing.T) {
	cases, err := CritiqueLongListCases()
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) != 3 {
		t.Fatalf("len(CritiqueLongListCases()) = %d, want 3", len(cases))
	}
	for _, c := range cases {
		if len(c.Findings) != 8 {
			t.Errorf("%s: len(Findings) = %d, want 8", c.Channel, len(c.Findings))
		}
		if !strings.HasPrefix(c.Channel, "long-") {
			t.Errorf("channel %q missing long- prefix", c.Channel)
		}
	}
}
