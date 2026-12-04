package evals

import (
	"context"
	"fmt"

	"github.com/nitpick-oss/nitpick/internal/config"
)

// FenceDiffArm names the two ways the main review request carries the diff.
const (
	FenceDiffOff = "unfenced"
	FenceDiffOn  = "fenced"
)

// FenceDiffTally is what one arm's reviews came to over the corpus.
type FenceDiffTally struct {
	Runs, Found, Planted, Findings, Unmatched int
}

// FenceDiffResult is both arms over the same fixtures, runs and models, the spend, and whether the
// cap ended it early.
type FenceDiffResult struct {
	Arms     []string
	Tallies  map[string]*FenceDiffTally
	Spent    float64
	Stopped  bool
	Failures []string
}

// RunFenceDiffRecall reviews every fixture in opts.Fixtures with every model, opts.Runs times over,
// once with the diff unfenced and once fenced, and counts the planted defects each arm found. The
// arms alternate within a cell, so a drifting provider moves both. Spend is counted from the
// provider's usage against limit, in dollars, before each review; a model with no price is an error
// before anything runs.
//
// A fixture with no planted defect adds to Findings and Unmatched and nothing to Planted, so the
// noise a fence might add is visible beside the recall it might cost.
func RunFenceDiffRecall(ctx context.Context, opts Options, limit float64) (*FenceDiffResult, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("the spend limit is %v, want more than zero", limit)
	}
	if len(opts.Models) == 0 || opts.Runs < 1 || len(opts.Fixtures) == 0 {
		return nil, fmt.Errorf("no model, run or fixture selected: nothing would be reviewed")
	}
	for _, m := range opts.Models {
		if _, ok := opts.Prices.Price(m.PriceID()); !ok {
			return nil, fmt.Errorf("%s is not in the price table, so its spend cannot be counted against the cap", m.PriceID())
		}
	}
	out := &FenceDiffResult{Arms: []string{FenceDiffOff, FenceDiffOn}, Tallies: map[string]*FenceDiffTally{
		FenceDiffOff: {}, FenceDiffOn: {},
	}}
	base := opts.Tune
	for _, model := range opts.Models {
		price, _ := opts.Prices.Price(model.PriceID())
		for run := 1; run <= opts.Runs; run++ {
			for _, f := range opts.Fixtures {
				for _, arm := range out.Arms {
					if out.Spent >= limit {
						out.Stopped = true
						return out, nil
					}
					fenced := arm == FenceDiffOn
					armOpts := opts
					armOpts.Tune = func(cfg *config.Config) {
						if base != nil {
							base(cfg)
						}
						cfg.Review.FenceDiff = fenced
					}
					result := Run(ctx, model, f, run, armOpts)
					out.Spent += price.Cost(result.Usage)
					score := ScoreRun(result, f)
					if score.Err != nil {
						out.Failures = append(out.Failures, fmt.Sprintf("[%s] %s %s run %d: %v", model.ID, arm, f.Name, run, score.Err))
						continue
					}
					t := out.Tallies[arm]
					t.Runs++
					t.Found += score.Matched
					t.Planted += score.Total
					t.Findings += len(score.Findings())
					t.Unmatched += len(score.Unmatched)
				}
			}
		}
	}
	return out, nil
}
