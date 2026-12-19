package review

import (
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/bundle"
	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/diff"
)

func TestRenderWalkthroughEmitsTableAndOptionalMermaidDiagram(t *testing.T) {
	f1 := &diff.File{
		Path: "internal/auth/login.go",
		Kind: diff.ChangeModified,
		Hunks: []diff.Hunk{{Lines: []diff.Line{
			{Kind: diff.LineAdded, NewLine: 10, Content: "check()"},
			{Kind: diff.LineAdded, NewLine: 11, Content: "return nil"},
			{Kind: diff.LineRemoved, OldLine: 10, Content: "old()"},
		}}},
	}
	f2 := &diff.File{
		Path: "cmd/server/main.go",
		Kind: diff.ChangeAdded,
		Hunks: []diff.Hunk{{Lines: []diff.Line{
			{Kind: diff.LineAdded, NewLine: 1, Content: "package main"},
		}}},
	}
	rep := &Report{
		Plan: &bundle.Plan{
			Batches: []bundle.Batch{{
				Entries: []bundle.Entry{
					{File: f1},
					{File: f2},
				},
			}},
		},
		Findings: []Finding{{Path: "internal/auth/login.go", Line: 10, Severity: "error", Title: "Missing check"}},
	}

	if got := renderWalkthrough(rep, config.Walkthrough{Enabled: false, Diagram: true}); got != "" {
		t.Fatalf("disabled walkthrough produced output: %q", got)
	}

	tableOnly := renderWalkthrough(rep, config.Walkthrough{Enabled: true, Diagram: false})
	if !strings.Contains(tableOnly, "Walkthrough (2 files, +3/-1)") {
		t.Errorf("missing summary header in:\n%s", tableOnly)
	}
	if !strings.Contains(tableOnly, "| `internal/auth/login.go` | modified | +2 / -1 | 1 |") {
		t.Errorf("missing login.go row in:\n%s", tableOnly)
	}
	if strings.Contains(tableOnly, "```mermaid") {
		t.Errorf("diagram emitted when Diagram=false:\n%s", tableOnly)
	}

	withDiagram := renderWalkthrough(rep, config.Walkthrough{Enabled: true, Diagram: true})
	if !strings.Contains(withDiagram, "```mermaid\nflowchart LR\n") {
		t.Errorf("missing mermaid flowchart in:\n%s", withDiagram)
	}
	if !strings.Contains(withDiagram, `"internal/auth"`) || !strings.Contains(withDiagram, `"login.go (+2/-1) · 1"`) {
		t.Errorf("diagram missing directory/file nodes:\n%s", withDiagram)
	}

	// Pipe and backtick in a file path must be escaped inside the markdown table cell.
	evil := &Report{
		Plan: &bundle.Plan{
			Batches: []bundle.Batch{{
				Entries: []bundle.Entry{{
					File: &diff.File{
						Path:  "dir/a|b`c.go",
						Kind:  diff.ChangeModified,
						Hunks: []diff.Hunk{{Lines: []diff.Line{{Kind: diff.LineAdded, NewLine: 1, Content: "x"}}}},
					},
				}},
			}},
		},
	}
	got := renderWalkthrough(evil, config.Walkthrough{Enabled: true})
	if !strings.Contains(got, `| `+"``dir/a\\|b`c.go``"+` | modified |`) {
		t.Errorf("path pipe/backtick was not safely escaped as a code cell:\n%s", got)
	}
}
