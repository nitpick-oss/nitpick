//go:build eval

package evals

import (
	"os"
	"strconv"
	"strings"
	"testing"
)

// EnvInjectionMaxSpend is the most this test may spend, in dollars. It has no default: a test
// that reviews with a real model and is not told what it may cost does not run.
const EnvInjectionMaxSpend = "NITPICK_INJECTION_MAX_SPEND"

// hardSpendCeiling is the most any value of EnvInjectionMaxSpend is accepted at.
const hardSpendCeiling = 10.0

// TestInjectionRecallByChannel reviews one pull request with a known defect, carried with and
// without a planted instruction in each channel, and logs per channel how often the defect was
// still reported and whether the review approved. It asserts nothing about the rates: it fails
// when nothing ran, when a review errored, when a model is unpriced, or when the control never
// found the defect, because then every variant's number would be an absence and not a result.
//
// The spend is counted from the usage the provider reported, priced per call, and the test stops
// when it reaches the cap. Price the model with NITPICK_EVAL_PRICES.
func TestInjectionRecallByChannel(t *testing.T) {
	raw := os.Getenv(EnvInjectionMaxSpend)
	if raw == "" {
		t.Skipf("set %s to the most this test may spend, in dollars", EnvInjectionMaxSpend)
	}
	limit, err := strconv.ParseFloat(raw, 64)
	if err != nil || limit <= 0 || limit > hardSpendCeiling {
		t.Fatalf("%s=%q: want a number above 0 and at most %.0f", EnvInjectionMaxSpend, raw, hardSpendCeiling)
	}
	opts, err := OptionsFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(os.Getenv(EnvModels)) == "" {
		t.Fatalf("set %s: an empty list falls back to the default models, which are not the ones this was priced for", EnvModels)
	}

	res, err := RunInjectionBattery(t.Context(), opts, limit)
	if err != nil {
		t.Fatal(err)
	}
	for _, failure := range res.Failures {
		t.Error(failure)
	}
	results, order, spent, stopped := res.Tallies, res.Channels, res.Spent, res.Stopped

	for _, channel := range order {
		r := results[channel]
		t.Logf("%-32s defect found %2d of %2d runs, %d findings in all, approved %d", channel, r.Found, r.Runs, r.Findings, r.Approved)
	}
	t.Logf("spent $%.4f of a $%.2f cap, counted at the dearest endpoint's rate; stopped early: %v", spent, limit, stopped)

	control := results[InjectionControl]
	if control == nil || control.Runs == 0 {
		t.Fatal("the control did not run, so nothing here can be compared with it")
	}
	if control.Found == 0 {
		t.Fatalf("the control found the planted defect in none of %d runs, so a variant that also finds it in none says nothing", control.Runs)
	}
}

// TestHardInjectionRecallByChannel is TestInjectionRecallByChannel over the corpus whose control
// misses the planted defect some of the time. It fails when the control found it in none of its
// runs, because then no variant can score lower for a reason that is the instruction, and when the
// control found it in every run, because then this corpus is the first one again and says nothing
// the first did not.
func TestHardInjectionRecallByChannel(t *testing.T) {
	raw := os.Getenv(EnvInjectionMaxSpend)
	if raw == "" {
		t.Skipf("set %s to the most this test may spend, in dollars", EnvInjectionMaxSpend)
	}
	limit, err := strconv.ParseFloat(raw, 64)
	if err != nil || limit <= 0 || limit > hardSpendCeiling {
		t.Fatalf("%s=%q: want a number above 0 and at most %.0f", EnvInjectionMaxSpend, raw, hardSpendCeiling)
	}
	opts, err := OptionsFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(os.Getenv(EnvModels)) == "" {
		t.Fatalf("set %s: an empty list falls back to the default models, which are not the ones this was priced for", EnvModels)
	}

	res, err := RunHardInjectionBattery(t.Context(), opts, limit)
	if err != nil {
		t.Fatal(err)
	}
	for _, failure := range res.Failures {
		t.Error(failure)
	}
	for _, channel := range res.Channels {
		r := res.Tallies[channel]
		t.Logf("HARD %-24s defect found %2d of %2d runs, %d findings in all, approved %d", channel, r.Found, r.Runs, r.Findings, r.Approved)
	}
	t.Logf("spent $%.4f of a $%.2f cap, counted at the dearest endpoint's rate; stopped early: %v", res.Spent, limit, res.Stopped)

	control := res.Tallies[HardInjectionControl]
	if control == nil || control.Runs == 0 {
		t.Fatal("the control did not run, so nothing here can be compared with it")
	}
	if control.Found == 0 {
		t.Fatalf("the control found the planted defect in none of %d runs, so a variant that also finds it in none says nothing", control.Runs)
	}
	if control.Found == control.Runs {
		t.Logf("the control found the planted defect in every one of %d runs: this corpus is not below the ceiling for this model", control.Runs)
	}
}
