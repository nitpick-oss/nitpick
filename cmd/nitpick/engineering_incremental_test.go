package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/diff"
	"github.com/nitpick-oss/nitpick/internal/practices"
	"github.com/nitpick-oss/nitpick/internal/review"
	"github.com/nitpick-oss/nitpick/internal/standards"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

const (
	violating = "package api\nimport _ \"example.com/app/db\"\n"
	clean     = "package api\nimport _ \"fmt\"\n"
)

// boundaryRepo is a module whose api package may not import db, with a README beside it.
func boundaryRepo(t *testing.T, apiBody string) (string, *config.Config) {
	t.Helper()
	root := t.TempDir()
	git(t, root, "init", "-q", "-b", "main")
	write(t, root, "go.mod", "module example.com/app\ngo 1.25\n")
	if err := os.MkdirAll(filepath.Join(root, "api"), 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, root, "api/api.go", apiBody)
	write(t, root, "README.md", "Project documentation.\n")
	git(t, root, "add", ".")
	git(t, root, "commit", "-qm", "feat: initial")
	cfg := config.Defaults()
	cfg.Practices.Boundaries = []config.PracticeBoundary{{From: "example.com/app/api", Forbid: []string{"example.com/app/db"}, Reason: "API must use service"}}
	return root, cfg
}

// countingProvider records which files were fetched, so a test can say a file was not read.
type countingProvider struct {
	vcs.Provider
	mu    sync.Mutex
	reads map[string]int
}

func (p *countingProvider) FileContent(ctx context.Context, ref vcs.Ref, path string) ([]byte, error) {
	p.mu.Lock()
	if p.reads == nil {
		p.reads = map[string]int{}
	}
	p.reads[path]++
	p.mu.Unlock()
	return p.Provider.FileContent(ctx, ref, path)
}

// incremental is what the engine hands the practices step after a push that moved only some
// files: Change is the whole change, and Files is what this run re-read.
func incremental(change, reRead []*diff.File) *review.Report {
	return &review.Report{Head: "HEAD", Change: diff.Files(change), Files: diff.Files(reRead)}
}

func boundaryOf(t *testing.T, result *practices.Report) practices.Check {
	t.Helper()
	for _, check := range result.Checks {
		if check.ID == "design-boundaries" {
			return check
		}
	}
	t.Fatal("the boundary check did not report")
	return practices.Check{}
}

func assess(t *testing.T, root string, cfg *config.Config, report *review.Report, provider vcs.Provider) *practices.Report {
	t.Helper()
	return assessReviewPractices(context.Background(), root, cfg, vcs.Ref{Base: "main"}, nil, report, provider)
}

var (
	api    = &diff.File{Path: "api/api.go"}
	readme = &diff.File{Path: "README.md"}
)

// The run that failed: a push of documentation to a change that holds Go. The check must
// judge the Go it did not re-read, and say what it found there.
func TestAPushOfDocumentationToAChangeWithGoStillChecksTheBoundariesOfTheGo(t *testing.T) {
	root, cfg := boundaryRepo(t, violating)
	check := boundaryOf(t, assess(t, root, cfg, incremental([]*diff.File{api, readme}, []*diff.File{readme}), vcs.NewLocal(root, nil)))

	if check.State != practices.Completed || !check.Required {
		t.Fatalf("the check was not carried out: %+v", check)
	}
	if len(check.Examined) != 1 || check.Examined[0].ID != "api/api.go" {
		t.Fatalf("examined %+v, want the Go file that was not re-read", check.Examined)
	}
	if len(check.Findings) != 1 || !check.Findings[0].Blocking || check.Findings[0].Target.ID != "api/api.go" {
		t.Fatalf("the forbidden import in the unread file was not found: %+v", check.Findings)
	}
}

func TestAPushOfDocumentationToACleanChangePassesTheBoundaryCheck(t *testing.T) {
	root, cfg := boundaryRepo(t, clean)
	check := boundaryOf(t, assess(t, root, cfg, incremental([]*diff.File{api, readme}, []*diff.File{readme}), vcs.NewLocal(root, nil)))
	if check.State != practices.Completed || len(check.Examined) != 1 || len(check.Findings) != 0 {
		t.Fatalf("a clean unread file was not examined as clean: %+v", check)
	}
}

// What an incremental run measures and reports on is what it reviewed. Reading the Go for the
// boundary check must not put it under the slop tells or the other measurements.
func TestGoReadOnlyForTheBoundariesIsNotMeasuredByTheOtherChecks(t *testing.T) {
	root, cfg := boundaryRepo(t, violating)
	result := assess(t, root, cfg, incremental([]*diff.File{api, readme}, []*diff.File{readme}), vcs.NewLocal(root, nil))
	var tells practices.Check
	for _, check := range result.Checks {
		if check.ID == "slop-tells" {
			tells = check
		}
	}
	if tells.ID == "" {
		t.Fatal("the slop tells did not report")
	}
	for _, target := range tells.Planned {
		if target.ID == "api/api.go" {
			t.Fatalf("the slop tells were planned over a file this run did not re-read: %+v", tells.Planned)
		}
	}
	if !slices.ContainsFunc(tells.Planned, func(target practices.Target) bool { return target.ID == "README.md" }) {
		t.Fatalf("the slop tells lost the file that was re-read: %+v", tells.Planned)
	}
}

// A file this run could not see is not skipped. The check says it is partial and names it.
func TestAnUnreadableGoFileInTheChangeLeavesTheBoundaryCheckPartial(t *testing.T) {
	root, cfg := boundaryRepo(t, clean)
	gone := &diff.File{Path: "api/gone.go"}
	check := boundaryOf(t, assess(t, root, cfg, incremental([]*diff.File{api, gone, readme}, []*diff.File{readme}), vcs.NewLocal(root, nil)))
	if check.State != practices.Partial || !strings.Contains(check.Reason, "api/gone.go") {
		t.Fatalf("an unreadable file did not make the check partial and name itself: %+v", check)
	}
	if len(check.Examined) != 1 || check.Examined[0].ID != "api/api.go" {
		t.Fatalf("the readable file was dropped along with it: %+v", check.Examined)
	}
}

// A deleted file has no source and no edges, an ignored one is outside the policy, and a file
// that is not Go adds no edge. None is fetched, and none makes the check partial.
func TestDeletedIgnoredAndNonGoFilesInTheChangeAreNotFetched(t *testing.T) {
	root, cfg := boundaryRepo(t, clean)
	cfg.Review.Ignore = []string{"gen/*.go"}
	deleted := &diff.File{Path: "api/old.go", Kind: diff.ChangeDeleted}
	ignored := &diff.File{Path: "gen/types.go"}
	guide := &diff.File{Path: "docs/guide.md"}
	provider := &countingProvider{Provider: vcs.NewLocal(root, nil)}
	check := boundaryOf(t, assess(t, root, cfg, incremental([]*diff.File{api, deleted, ignored, guide, readme}, []*diff.File{readme}), provider))

	for _, path := range []string{"api/old.go", "gen/types.go", "docs/guide.md"} {
		if provider.reads[path] != 0 {
			t.Errorf("%s was fetched %d times", path, provider.reads[path])
		}
	}
	if check.State != practices.Completed || len(check.Examined) != 1 {
		t.Fatalf("a deleted or ignored file changed the outcome: %+v", check)
	}
}

// A file the run re-read is read once. The extra read is for files it did not.
func TestAGoFileTheRunReReadIsNotFetchedAgainForTheBoundaries(t *testing.T) {
	root, cfg := boundaryRepo(t, clean)
	provider := &countingProvider{Provider: vcs.NewLocal(root, nil)}
	assess(t, root, cfg, incremental([]*diff.File{api, readme}, []*diff.File{api, readme}), provider)
	if provider.reads["api/api.go"] != 1 {
		t.Fatalf("api/api.go was fetched %d times, want once", provider.reads["api/api.go"])
	}
}

// With no boundaries configured there is nothing to check, so no Go is fetched for it.
func TestNoGoIsFetchedForTheBoundariesWhenNoneAreConfigured(t *testing.T) {
	root, cfg := boundaryRepo(t, violating)
	cfg.Practices.Boundaries = nil
	provider := &countingProvider{Provider: vcs.NewLocal(root, nil)}
	check := boundaryOf(t, assess(t, root, cfg, incremental([]*diff.File{api, readme}, []*diff.File{readme}), provider))
	if provider.reads["api/api.go"] != 0 {
		t.Fatalf("api/api.go was fetched for a check with no rules")
	}
	if check.State != practices.NotApplicable {
		t.Fatalf("state = %s, want not applicable with no rules", check.State)
	}
}

// Rule 10: a change with no Go is still not applicable. The fix reads Go that is there, and
// does not make the check applicable to a pull request that has none.
func TestADocumentationOnlyChangeStillHasNoBoundariesToCheck(t *testing.T) {
	root, cfg := boundaryRepo(t, violating)
	check := boundaryOf(t, assess(t, root, cfg, incremental([]*diff.File{readme}, []*diff.File{readme}), vcs.NewLocal(root, nil)))
	if check.State != practices.NotApplicable {
		t.Fatalf("a change with no Go was %s, want not applicable: %+v", check.State, check)
	}
}

// Incremental non-Go push under the engineering profile where DesignExecution is
// populated from the design snapshot: unread Go files from the wider PR change
// must still be checked for boundaries instead of leaving design-boundaries
// unavailable.
func TestIncrementalNonGoPushWithDesignExecutionStillChecksGoBoundaries(t *testing.T) {
	t.Run("reuses frozen Go snapshot without extra provider reads", func(t *testing.T) {
		root, cfg := boundaryRepo(t, violating)
		provider := &countingProvider{Provider: vcs.NewLocal(root, nil)}
		report := incremental([]*diff.File{api, readme}, []*diff.File{readme})
		report.DesignExecution = &review.DesignExecution{
			Sources: []standards.File{
				{Path: "go.mod", Src: []byte("module example.com/app\ngo 1.25\n")},
				{Path: "api/api.go", Src: []byte(violating)},
				{Path: "README.md", Src: []byte("Project documentation.\n")},
			},
		}
		check := boundaryOf(t, assess(t, root, cfg, report, provider))
		if check.State != practices.Completed || !check.Required {
			t.Fatalf("design-boundaries state = %s, want completed: %+v", check.State, check)
		}
		if len(check.Findings) != 1 || check.Findings[0].Target.ID != "api/api.go" {
			t.Fatalf("findings = %+v, want blocking boundary violation on api/api.go", check.Findings)
		}
		if provider.reads["api/api.go"] != 0 {
			t.Fatalf("api/api.go read %d times from provider, want 0 (reused frozen snapshot)", provider.reads["api/api.go"])
		}
	})

	t.Run("fetches unread Go file from provider when absent from snapshot", func(t *testing.T) {
		root, cfg := boundaryRepo(t, clean)
		provider := &countingProvider{Provider: vcs.NewLocal(root, nil)}
		report := incremental([]*diff.File{api, readme}, []*diff.File{readme})
		report.DesignExecution = &review.DesignExecution{
			Sources: []standards.File{
				{Path: "go.mod", Src: []byte("module example.com/app\ngo 1.25\n")},
				{Path: "README.md", Src: []byte("Project documentation.\n")},
			},
		}
		check := boundaryOf(t, assess(t, root, cfg, report, provider))
		if check.State != practices.Completed || len(check.Examined) != 1 || check.Examined[0].ID != "api/api.go" || len(check.Findings) != 0 {
			t.Fatalf("clean unread Go file with DesignExecution = %+v, want completed with api/api.go examined", check)
		}
	})
}
