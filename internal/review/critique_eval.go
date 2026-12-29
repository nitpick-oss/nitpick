package review

import (
	"context"
	"io"

	"github.com/nitpick-oss/nitpick/internal/bundle"
	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/diff"
	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

// CritiqueFindings runs the deep-review critique stage alone, the stage that can withhold a finding
// on the strength of a model's grade, so an evaluation can put text in front of it without the
// agents that precede it. It is the production stage over a plan built from the given files, and
// exists because the stage is unexported and an end-to-end review reaches it only in deep mode.
func CritiqueFindings(ctx context.Context, cfg *config.Config, client *llm.Client, findings []Finding, files diff.Files) (kept []Finding, withheld []Overruled, status *StageStatus) {
	return CritiqueFindingsInRepo(ctx, cfg, client, "", findings, files)
}

// CritiqueFindingsInRepo runs the deep-review critique stage against a real
// repository checkout at repoRoot so offline critique evaluations exercise
// read_file, grep_repo, symbol resolution, and deterministic typechecking.
func CritiqueFindingsInRepo(ctx context.Context, cfg *config.Config, client *llm.Client, repoRoot string, findings []Finding, files diff.Files) (kept []Finding, withheld []Overruled, status *StageStatus) {
	roles := &llm.Roles{Review: client}
	// The critique reads neither the provider nor the policy; they are given real values so the
	// engine is built the way every other is, and a nil one is not a way to a panic here.
	e := NewEngine(cfg, vcs.NewLocal(repoRoot, io.Discard), NoPolicy("a critique evaluation has no forge base"),
		func(*config.Config) (*llm.Roles, error) { return roles, nil }, nil)
	e.Roles = roles
	e.RepoRoot = repoRoot
	if repoRoot != "" {
		e.lookups = newRepoTools(repoRoot, e.Provider, vcs.Ref{})
		e.grounding = e.buildGroundingVerifier(e.lookups)
		defer e.grounding.Close()
	}
	entries := make([]bundle.Entry, 0, len(files))
	for _, f := range files {
		entries = append(entries, bundle.Entry{File: f})
	}
	plan := &bundle.Plan{Batches: []bundle.Batch{{Entries: entries}}}
	return e.deepCritique(ctx, findings, plan)
}

// TriageFindings runs the triage stage alone over a findings list and a change title, so an
// evaluation can put text in the list the model decides from, and returns the findings that
// survive it and the ones it withheld. An error is the stage's own: a triage that failed has
// triaged nothing, and the findings come back as given.
func TriageFindings(ctx context.Context, cfg *config.Config, client *llm.Client, title string, findings []Finding) (kept []Finding, withheld []Overruled, err error) {
	roles := &llm.Roles{Review: client, Triage: client}
	e := NewEngine(cfg, vcs.NewLocal("", io.Discard), NoPolicy("a triage evaluation has no forge base"),
		func(*config.Config) (*llm.Roles, error) { return roles, nil }, nil)
	e.Roles = roles
	_, kept, withheld, err = e.triage(ctx, &vcs.PullRequest{Title: title}, findings)
	return kept, withheld, err
}
