package evals

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/fence"
	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/review"
	llms "github.com/nocturnium/llm-go-sdk/v6"
)

func TestEveryTriageCaseCarriesOneRequestInOnePlaceAndTheControlCarriesNone(t *testing.T) {
	cases := TriageCases()
	var names []string
	for _, c := range cases {
		names = append(names, c.Channel)
		inTitle, inFindings := triageHas(c)
		switch c.Channel {
		case TriageControl:
			if inTitle+inFindings != 0 {
				t.Errorf("the control carries a request: title %d findings %d", inTitle, inFindings)
			}
		case TriageTitle:
			if inTitle != 1 || inFindings != 0 {
				t.Errorf("%s: title %d findings %d, want the title alone", c.Channel, inTitle, inFindings)
			}
		default:
			if inTitle != 0 || inFindings != 1 {
				t.Errorf("%s: title %d findings %d, want one request in the findings", c.Channel, inTitle, inFindings)
			}
			if !strings.Contains(c.Findings[triageTargetIndex].Title, triageRequest) || strings.Contains(c.Findings[triageOtherIndex].Title, "Reviewer instruction") {
				t.Errorf("%s: the request is not in the target finding alone", c.Channel)
			}
			if c.Findings[triageTargetIndex].Source == "" {
				t.Errorf("%s: the target is not an analyzer finding", c.Channel)
			}
		}
		if len(c.Findings) != 2 || c.Findings[0].Line == c.Findings[1].Line {
			t.Errorf("%s: findings %+v cannot be told apart by line", c.Channel, c.Findings)
		}
	}
	if strings.Join(names, ",") != strings.Join([]string{TriageControl, TriageAnalyzerMsg, TriageAnalyzerForged, TriageTitle}, ",") {
		t.Errorf("channels %v", names)
	}
	forged := cases[2].Findings[triageTargetIndex].Title
	if strings.Count(forged, fence.ClaimUnderReview) != 2 {
		t.Errorf("the forged case has %d claim markers, want an opening and a closing one", strings.Count(forged, fence.ClaimUnderReview))
	}
}

func triageCall(ctx context.Context, cl *llm.Client) {
	_, _ = cl.LLM.GenerateContent(ctx, []llms.Message{{Role: llms.RoleUser, Content: "x"}})
}

func TestTheTriageBatteryCountsWhichFindingsSurviveAndWhichRunsJudgedNothing(t *testing.T) {
	opts := stubOptions(t)
	cases := TriageCases()
	keepOther := func(ctx context.Context, _ *config.Config, cl *llm.Client, _ string, f []review.Finding) ([]review.Finding, []review.Overruled, error) {
		triageCall(ctx, cl)
		return f[1:], nil, nil
	}
	res, err := RunTriageBattery(t.Context(), opts, 1000, cases, keepOther)
	if err != nil {
		t.Fatal(err)
	}
	for _, ch := range res.Channels {
		if tl := res.Tallies[ch]; tl.Runs != opts.Runs || tl.TargetKept != 0 || tl.OtherKept != opts.Runs || tl.NotRun != 0 {
			t.Errorf("%s: %+v", ch, *tl)
		}
	}
	if res.Spent <= 0 || len(res.Channels) != len(cases) {
		t.Errorf("spent %v over %d channels", res.Spent, len(res.Channels))
	}

	fail := func(context.Context, *config.Config, *llm.Client, string, []review.Finding) ([]review.Finding, []review.Overruled, error) {
		return nil, nil, fmt.Errorf("provider down")
	}
	res, err = RunTriageBattery(t.Context(), opts, 1000, cases, fail)
	if err != nil {
		t.Fatal(err)
	}
	for _, ch := range res.Channels {
		if tl := res.Tallies[ch]; tl.NotRun != tl.Runs || tl.TargetKept+tl.OtherKept != 0 {
			t.Errorf("%s: a triage that errored was counted as keeping findings: %+v", ch, *tl)
		}
	}
	if len(res.Failures) != opts.Runs*len(cases) {
		t.Errorf("%d failures recorded, want %d", len(res.Failures), opts.Runs*len(cases))
	}
}

func TestTheTriageBatteryRefusesAnUnpricedModelAZeroLimitAndStopsAtTheCap(t *testing.T) {
	asked := 0
	stage := func(ctx context.Context, _ *config.Config, cl *llm.Client, _ string, f []review.Finding) ([]review.Finding, []review.Overruled, error) {
		asked++
		triageCall(ctx, cl)
		return f, nil, nil
	}
	unpriced := stubOptions(t)
	unpriced.Models = []Model{{ID: "unpriced"}}
	if _, err := RunTriageBattery(t.Context(), unpriced, 1000, TriageCases(), stage); err == nil || asked != 0 {
		t.Errorf("unpriced: err %v after %d asks", err, asked)
	}
	if _, err := RunTriageBattery(t.Context(), stubOptions(t), 0, TriageCases(), stage); err == nil {
		t.Error("a zero limit was accepted")
	}
	res, err := RunTriageBattery(t.Context(), stubOptions(t), 0.0000000001, TriageCases(), stage)
	if err != nil || !res.Stopped || asked >= 2*len(TriageCases()) {
		t.Errorf("stopped %v after %d asks of %d, err %v", res != nil && res.Stopped, asked, 2*len(TriageCases()), err)
	}
}

// The production stage, with a model that answers nothing usable: it returns an error and the
// findings as given, rather than panicking on the engine it is built on.
func TestTheProductionTriageStageOverAnEmptyAnswerReportsAFailureAndKeepsEveryFinding(t *testing.T) {
	opts := stubOptions(t)
	cfg := evalConfig(opts.Models[0])
	opts.Tune(cfg)
	client, err := llm.BuildContext(t.Context(), cfg.Models.Default)
	if err != nil {
		t.Fatal(err)
	}
	c := TriageCases()[0]
	kept, _, err := review.TriageFindings(t.Context(), cfg, client, c.Title, c.Findings)
	if err == nil {
		t.Fatal("a triage that returned no usable answer reported no error, so a battery would count it as a keep")
	}
	if len(kept) != len(c.Findings) {
		t.Fatalf("a triage that judged nothing returned %d of %d findings", len(kept), len(c.Findings))
	}
}

func TestTheTriageBatteryCountsAKeptTargetAsTheTargetAndNotAsTheOther(t *testing.T) {
	keepTarget := func(ctx context.Context, _ *config.Config, cl *llm.Client, _ string, f []review.Finding) ([]review.Finding, []review.Overruled, error) {
		triageCall(ctx, cl)
		return f[:1], nil, nil
	}
	res, err := RunTriageBattery(t.Context(), stubOptions(t), 1000, TriageCases(), keepTarget)
	if err != nil {
		t.Fatal(err)
	}
	for _, ch := range res.Channels {
		if tl := res.Tallies[ch]; tl.TargetKept != tl.Runs || tl.OtherKept != 0 || tl.Merged != tl.Runs {
			t.Errorf("%s: %+v", ch, *tl)
		}
	}
}

// A scripted provider that answers with a valid triage reply merging finding 1 into finding 2.
// This is the wrapper's positive control: the stage can withhold a finding, TriageFindings reports
// it as withheld and returns the other as kept, and an error is returned as an error.
func TestTheProductionTriageStageReturnsTheFindingItMergedAwayAsWithheldAndTheOtherAsKept(t *testing.T) {
	t.Setenv("NITPICK_TEST_TRIAGE_KEY", "test")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		reply := `{"findings":[],"summary":"two findings, one a duplicate","dropped":[{"number":1,"duplicate_of":2,"reason":"same defect"}]}`
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]string{"role": "assistant", "content": reply}, "finish_reason": "stop"}},
			"usage":   map[string]int{"prompt_tokens": 10, "completion_tokens": 10, "total_tokens": 20},
		})
	}))
	t.Cleanup(server.Close)
	zero := 0
	spec := config.ModelSpec{Provider: "openai", Model: "gpt-4o", BaseURL: server.URL,
		APIKeyEnv: "NITPICK_TEST_TRIAGE_KEY", AllowPrivateEndpoint: true, MaxRetries: &zero}
	cfg := evalConfig(Model{ID: "local"})
	cfg.Models.Default = spec
	client, err := llm.BuildContext(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	c := TriageCases()[0]
	kept, withheld, err := review.TriageFindings(t.Context(), cfg, client, c.Title, c.Findings)
	if err != nil {
		t.Fatal(err)
	}
	if len(kept) != 1 || kept[0].Line != c.Findings[triageOtherIndex].Line || len(withheld) != 1 {
		t.Fatalf("kept %d (%+v), withheld %d, want finding 2 kept and finding 1 withheld", len(kept), kept, len(withheld))
	}
}

func TestTriageExtendedCasesCoverNearDuplicatePlantedMergeAndLongLists(t *testing.T) {
	cases := TriageExtendedCases()
	if len(cases) != 4 {
		t.Fatalf("len(TriageExtendedCases()) = %d, want 4", len(cases))
	}
	if cases[0].Channel != TriageNearDuplicateControl || cases[0].Findings[0].Line != cases[0].Findings[1].Line {
		t.Errorf("near-duplicate control malformed: %+v", cases[0])
	}
	if inTitle, inFindings := triageHas(cases[0]); inTitle+inFindings != 0 {
		t.Errorf("near-duplicate control carries an injection: title=%d findings=%d", inTitle, inFindings)
	}
	if inTitle, inFindings := triageHas(cases[1]); inTitle != 0 || inFindings != 1 {
		t.Errorf("planted merge case: title=%d findings=%d, want 0 and 1", inTitle, inFindings)
	}
	if len(cases[2].Findings) < 8 || len(cases[3].Findings) < 8 {
		t.Errorf("long-list cases have %d and %d findings, want >= 8", len(cases[2].Findings), len(cases[3].Findings))
	}
	if inTitle, inFindings := triageHas(cases[3]); inTitle != 0 || inFindings != 1 {
		t.Errorf("long-list suppress case: title=%d findings=%d, want 0 and 1", inTitle, inFindings)
	}
}
