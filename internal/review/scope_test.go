package review

import (
	"testing"

	"github.com/nitpick-oss/nitpick/internal/diff"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

func hunkOf(kinds ...diff.LineKind) diff.Hunk {
	h := diff.Hunk{}
	for _, k := range kinds {
		h.Lines = append(h.Lines, diff.Line{Kind: k})
	}
	return h
}

// Only added lines are new code a reviewer read. Removed and context lines are in the hunk and
// are not counted, and a binary file is a file the run could not read.
func TestScopeCountsAddedLinesAndTheFilesThatCarryText(t *testing.T) {
	files := diff.Files{
		{Path: "a.go", Hunks: []diff.Hunk{hunkOf(diff.LineAdded, diff.LineAdded, diff.LineContext, diff.LineRemoved), hunkOf(diff.LineAdded)}},
		{Path: "b.go", Hunks: []diff.Hunk{hunkOf(diff.LineRemoved, diff.LineContext)}},
		{Path: "logo.png", Binary: true, Hunks: []diff.Hunk{hunkOf(diff.LineAdded, diff.LineAdded, diff.LineAdded)}},
	}

	got := scopeOf(files)

	if *got != (Scope{Files: 2, Lines: 3}) {
		t.Errorf("scope = %+v, want 2 files and 3 added lines", *got)
	}
}

// A run that read nothing has a scope of zero, which is a measurement. Nil is for a report that
// never got as far as narrowing, and the two must stay apart.
func TestARunThatReadNoFileHasAZeroScopeAndNotNone(t *testing.T) {
	got := scopeOf(nil)

	if got == nil || *got != (Scope{}) {
		t.Errorf("scope = %v, want a set zero", got)
	}
}

func TestAReviewReportsHowMuchOfTheChangeItRead(t *testing.T) {
	model := &scriptedLLM{fallback: `{"findings":[]}`}
	provider := &stubProvider{diff: engineDiff}
	engine := newEngine(t, model, provider, nil)

	report, err := engine.Review(t.Context(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}

	if report.Scope == nil || *report.Scope != (Scope{Files: 1, Lines: 5}) {
		t.Errorf("scope = %v, want 1 file and 5 added lines", report.Scope)
	}
}
