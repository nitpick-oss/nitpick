//go:build eval

package evals

import (
	"os"
	"strconv"
	"testing"
)

// TestWidePullRequestRecallAtTheShippedCap reviews many planted-defect fixtures
// merged into one pull request, which batches far past the size of any single
// fixture. Run on a model that reasons at length, a batch this size is where the
// first call reaches the output cap and the retry with reasoning off answers.
// The per-fixture battery never gets there.
//
// Not an assertion: it logs the defects planted, found and the engine's
// retry lines (set NITPICK_EVAL_ENGINE_LOG). NITPICK_WIDE_FIXTURES is how many
// fixtures to merge; unset skips the test, so it spends nothing by default.
func TestWidePullRequestRecallAtTheShippedCap(t *testing.T) {
	raw := os.Getenv("NITPICK_WIDE_FIXTURES")
	if raw == "" {
		t.Skip("set NITPICK_WIDE_FIXTURES to the number of fixtures to merge")
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 2 {
		t.Fatalf("NITPICK_WIDE_FIXTURES=%q: want an integer of at least 2", raw)
	}
	opts, err := OptionsFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	var parts []Fixture
	for _, f := range capPool() {
		if len(f.Defects) > 0 && len(parts) < n {
			parts = append(parts, f)
		}
	}
	wide := mergeFixtures(parts)
	t.Logf("merged %d fixtures, %d planted defects, %d head files", len(parts), len(wide.Defects), len(wide.Head))
	for _, model := range opts.Models {
		for run := 1; run <= opts.Runs; run++ {
			result := Run(t.Context(), model, wide, run, opts)
			score := ScoreRun(result, wide)
			t.Logf("[%s] run %d: %d of %d planted found, %d unexplained, %s, err=%v",
				model.ID, run, score.Matched, score.Total, len(score.Unmatched), score.Duration.Round(1e8), score.Err)
		}
	}
}
