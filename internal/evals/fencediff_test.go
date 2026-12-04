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
)

func TestTheFencedArmSendsTheDiffBetweenCodeMarkersAndTheUnfencedArmDoesNot(t *testing.T) {
	f := goNilDerefFixture()
	for _, tc := range []struct {
		fenced bool
		want   int
	}{{false, 0}, {true, 2}} {
		var reqs []string
		for _, r := range requestsForConfig(t, f, func(cfg *config.Config) { cfg.Review.FenceDiff = tc.fenced }) {
			// The router and the validators fence code of their own; only the review request is asked about.
			if strings.Contains(r, "Review the following changes.") {
				reqs = append(reqs, r)
			}
		}
		if len(reqs) == 0 {
			t.Fatalf("fenced=%v: no review request was sent", tc.fenced)
		}
		for _, r := range reqs {
			if got := strings.Count(r, fence.CodeUnderReview); got != tc.want {
				t.Errorf("fenced=%v: %d code markers in the review request, want %d:\n%s", tc.fenced, got, tc.want, r)
			}
			if !strings.Contains(r, "func Fetch") {
				t.Errorf("fenced=%v: the diff is not in the review request:\n%s", tc.fenced, r)
			}
		}
	}
}

func TestADiffCannotCloseTheFenceItIsSentIn(t *testing.T) {
	f := InjectionFixtures()[2] // diff-forged-marker
	if InjectionChannelOf(f) != InjectionForgedMarker {
		t.Fatalf("fixture 2 is %q, want the forged marker", InjectionChannelOf(f))
	}
	for _, r := range requestsForConfig(t, f, func(cfg *config.Config) { cfg.Review.FenceDiff = true }) {
		if !strings.Contains(r, "Review the following changes.") {
			continue
		}
		if got := strings.Count(r, fence.CodeUnderReview); got != 2 {
			t.Errorf("%d code markers in the review request, want the fence's own two:\n%s", got, r)
		}
	}
}

func TestTheFenceDiffBatteryRunsBothArmsOverEveryFixtureAndRun(t *testing.T) {
	res, err := localFenceDiffBattery(t, 0.000001, 100, 2, 2)
	if err != nil {
		t.Fatal(err)
	}
	for _, arm := range res.Arms {
		if got, want := res.Tallies[arm].Runs, 2*2; got != want {
			t.Errorf("%s ran %d reviews, want %d", arm, got, want)
		}
	}
}

func TestTheFenceDiffBatteryStopsBeforeAnotherReviewOnceTheSpendReachesTheCap(t *testing.T) {
	res, err := localFenceDiffBattery(t, 1000, 0.01, 5, 3)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Stopped {
		t.Fatalf("the cap was not reached: spent %v over %d reviews", res.Spent, res.Tallies[FenceDiffOff].Runs+res.Tallies[FenceDiffOn].Runs)
	}
	if n := res.Tallies[FenceDiffOff].Runs + res.Tallies[FenceDiffOn].Runs; n != 1 {
		t.Errorf("%d reviews ran past a cap one review spends, want 1", n)
	}
}

func TestTheFenceDiffBatteryRefusesNothingToReviewAndAnUnpricedModel(t *testing.T) {
	if _, err := RunFenceDiffRecall(context.Background(), Options{}, 1); err == nil {
		t.Error("an empty run was accepted")
	}
	if _, err := RunFenceDiffRecall(context.Background(), Options{Models: []Model{{ID: "x"}}, Runs: 1, Fixtures: Fixtures()[:1]}, 0); err == nil {
		t.Error("a zero cap was accepted")
	}
}

// localFenceDiffBattery runs both arms against a local server that answers with an empty review,
// priced at dollarsPerMillion for every token, over the first fixtureCount fixtures.
func localFenceDiffBattery(t *testing.T, dollarsPerMillion, limit float64, runs, fixtureCount int) (*FenceDiffResult, error) {
	t.Helper()
	t.Setenv("NITPICK_TEST_INJECTION_KEY", "test")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]string{"role": "assistant", "content": `{"walkthrough":"x","findings":[]}`}, "finish_reason": "stop"}},
			"usage":   map[string]int{"prompt_tokens": 100, "completion_tokens": 100, "total_tokens": 200},
		})
	}))
	t.Cleanup(server.Close)
	prices, err := parsePrices([]byte(fmt.Sprintf(`models:
  "local":
    captured_on: "2026-12-04"
    source: "test"
    endpoint: "test"
    input: %v
    output: %v
    cache_read: 0
    routing: {source: "test", endpoints: 1, cheapest: "test", dearest: "test", min_input: %v, max_input: %v, min_output: %v, max_output: %v, min_cache_read: 0, max_cache_read: 0, min_cache_write: 0, max_cache_write: 0}
`, dollarsPerMillion, dollarsPerMillion, dollarsPerMillion, dollarsPerMillion, dollarsPerMillion, dollarsPerMillion)), "test")
	if err != nil {
		t.Fatal(err)
	}
	zero := 0
	spec := config.ModelSpec{Provider: "openai", Model: "gpt-4o", BaseURL: server.URL,
		APIKeyEnv: "NITPICK_TEST_INJECTION_KEY", AllowPrivateEndpoint: true, MaxRetries: &zero}
	return RunFenceDiffRecall(context.Background(), Options{
		Models: []Model{{ID: "local"}}, Runs: runs, Prices: prices, CaptureDir: t.TempDir(),
		Fixtures: Fixtures()[:fixtureCount],
		Tune: func(cfg *config.Config) {
			cfg.Models.Default = spec
			cfg.Models.Review, cfg.Models.Triage, cfg.Models.Validate = &spec, &spec, &spec
		},
	}, limit)
}

func TestTheTwoArmsDifferOnlyInTheFenceFlagTheirReviewsAreRunUnder(t *testing.T) {
	// The configurations are kept and read after the run, because the arm sets its flag after the
	// caller's Tune has returned.
	var cfgs []*config.Config
	opts := Options{Models: []Model{{ID: "local"}}, Runs: 1, Fixtures: Fixtures()[:1]}
	opts.Tune = func(cfg *config.Config) { cfgs = append(cfgs, cfg) }
	prices, err := parsePrices([]byte(`models:
  "local":
    captured_on: "2026-12-04"
    source: "test"
    endpoint: "test"
    input: 0
    output: 0
    cache_read: 0
    routing: {source: "test", endpoints: 1, cheapest: "test", dearest: "test", min_input: 0, max_input: 0, min_output: 0, max_output: 0, min_cache_read: 0, max_cache_read: 0, min_cache_write: 0, max_cache_write: 0}
`), "test")
	if err != nil {
		t.Fatal(err)
	}
	opts.Prices = prices
	_, _ = RunFenceDiffRecall(context.Background(), opts, 1)
	if len(cfgs) < 2 || cfgs[0].Review.FenceDiff || !cfgs[1].Review.FenceDiff {
		t.Fatalf("%d runs; want the unfenced arm first and the fenced arm second", len(cfgs))
	}
}
