package review

import (
	"context"

	"github.com/nitpick-oss/nitpick/internal/bundle"
	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/diff"
	"github.com/nitpick-oss/nitpick/internal/llm"
)

// CritiqueFindings runs the deep-review critique stage alone, the stage that can withhold a finding
// on the strength of a model's grade, so an evaluation can put text in front of it without the
// agents that precede it. It is the production stage over a plan built from the given files, and
// exists because the stage is unexported and an end-to-end review reaches it only in deep mode.
func CritiqueFindings(ctx context.Context, cfg *config.Config, client *llm.Client, findings []Finding, files diff.Files) (kept []Finding, withheld []Overruled, status *StageStatus) {
	e := NewEngine(cfg, nil, NoPolicy("a critique evaluation has no forge base"), nil, nil)
	e.Roles = &llm.Roles{Review: client}
	entries := make([]bundle.Entry, 0, len(files))
	for _, f := range files {
		entries = append(entries, bundle.Entry{File: f})
	}
	plan := &bundle.Plan{Batches: []bundle.Batch{{Entries: entries}}}
	return e.deepCritique(ctx, findings, plan)
}
