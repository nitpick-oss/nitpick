package main

import (
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/fix"
	"github.com/nitpick-oss/nitpick/internal/review"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

func TestFixAllLeavesOutAFindingNoCheckSettledAndCountsIt(t *testing.T) {
	comments := []vcs.PriorComment{
		{Path: "a.go", Line: 3, Fingerprint: "ok", Body: "A real finding"},
		{Path: "b.go", Line: 4, Fingerprint: "doubt", Body: "Another\n\n> [!NOTE]\n> " + review.NotSettled + " The validation check could not decide: expert validation did not run"},
		{Path: "", Line: 0, Fingerprint: "gone", Body: "No longer on the diff"},
	}
	got, leftOut := findingsToApply(comments)
	if len(got) != 1 || got[0].Path != "a.go" || leftOut != 1 {
		t.Errorf("findings = %+v, left out %d, want only a.go and one left out", got, leftOut)
	}
}

func TestTheReplyToAFixSaysWhenFindingsWereLeftOutOrTheOneAskedForWasUnsettled(t *testing.T) {
	settled := []fix.Finding{{Path: "a.go", Line: 1, Body: "fine"}}
	unsettled := []fix.Finding{{Path: "a.go", Line: 1, Body: "x\n> " + review.NotSettled + " could not decide"}}
	if got := unsettledNote(settled, 0); got != "" {
		t.Errorf("a settled finding got a note: %q", got)
	}
	if got := unsettledNote(settled, 2); !strings.Contains(got, "2 findings") || !strings.Contains(got, "left out") {
		t.Errorf("left-out findings are not counted: %q", got)
	}
	if got := unsettledNote(unsettled, 0); !strings.Contains(got, "no check settled") {
		t.Errorf("an unsettled finding applied on request was not flagged: %q", got)
	}
}
