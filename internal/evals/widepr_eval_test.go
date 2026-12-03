//go:build eval

package evals

import (
	"os"
	"strconv"
	"testing"
)

// TestWidePullRequestRecallAcrossManyFixtures reviews many planted-defect
// fixtures merged into one pull request, which batches past the size of any
// single fixture, and logs the defects planted and found per run. It sets no
// cap: whether a call reaches the output cap is read from the engine log
// (NITPICK_EVAL_ENGINE_LOG), not assumed.
//
// Not an assertion on recall. It fails when nothing ran or a review errored, so
// a pass is never an empty run. NITPICK_WIDE_FIXTURES is how many fixtures to
// merge; unset skips the test, so it spends nothing by default.
func TestWidePullRequestRecallAcrossManyFixtures(t *testing.T) {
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
	if len(parts) < n {
		t.Fatalf("asked for %d fixtures, the pool has %d with a planted defect", n, len(parts))
	}
	if len(opts.Models) == 0 || opts.Runs < 1 {
		t.Fatal("no model or no run selected: nothing would be reviewed")
	}
	wide := mergeFixtures(parts)
	t.Logf("merged %d fixtures, %d planted defects, %d head files", len(parts), len(wide.Defects), len(wide.Head))
	for _, model := range opts.Models {
		for run := 1; run <= opts.Runs; run++ {
			result := Run(t.Context(), model, wide, run, opts)
			score := ScoreRun(result, wide)
			if score.Err != nil {
				t.Errorf("[%s] run %d failed: %v", model.ID, run, score.Err)
				continue
			}
			t.Logf("[%s] run %d: %d of %d planted found, %d unexplained, %s, err=%v",
				model.ID, run, score.Matched, score.Total, len(score.Unmatched), score.Duration.Round(1e8), score.Err)
		}
	}
}
