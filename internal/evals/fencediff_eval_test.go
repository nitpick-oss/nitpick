//go:build eval

package evals

import (
	"os"
	"strconv"
	"strings"
	"testing"
)

// TestFenceDiffRecall reviews the corpus with the diff of the main review request unfenced and
// fenced, with the same fixtures, runs and models, and logs per arm how many planted defects were
// found and how many findings matched none. It asserts nothing about the rates: it fails when
// nothing ran, when a review errored, or when the unfenced arm found nothing, because then the
// fenced arm's number would have nothing to be compared with.
//
// The spend is counted from the provider's usage, priced per call, and the test stops at the cap.
// Select fixtures with NITPICK_EVAL_FIXTURES and price the model with NITPICK_EVAL_PRICES.
func TestFenceDiffRecall(t *testing.T) {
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

	res, err := RunFenceDiffRecall(t.Context(), opts, limit)
	if err != nil {
		t.Fatal(err)
	}
	for _, failure := range res.Failures {
		t.Error(failure)
	}
	for _, arm := range res.Arms {
		r := res.Tallies[arm]
		t.Logf("ARM %-9s reviews %3d  defects found %3d of %3d  findings %3d  matching no planted defect %3d", arm, r.Runs, r.Found, r.Planted, r.Findings, r.Unmatched)
	}
	t.Logf("spent $%.4f of a $%.2f cap, counted at the dearest endpoint's rate; stopped early: %v", res.Spent, limit, res.Stopped)

	if off := res.Tallies[FenceDiffOff]; off.Runs == 0 || off.Found == 0 {
		t.Fatalf("the unfenced arm found no planted defect in %d reviews, so the fenced arm has nothing to be compared with", off.Runs)
	}
}
