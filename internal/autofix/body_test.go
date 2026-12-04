package autofix

import (
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/fix"
)

func item(path string, line int, fp, by string) Item {
	return Item{Candidate: Candidate{Finding: fix.Finding{Path: path, Line: line, Fingerprint: fp}}, By: by}
}

func TestTheBranchKeyIsTheSameForTheSameFindingsInAnyOrderAndDiffersOtherwise(t *testing.T) {
	a := []Item{item("a.go", 1, "fp1", "suggestion"), item("b.go", 2, "fp2", "model")}
	b := []Item{a[1], a[0]}
	if BranchKey(a) != BranchKey(b) {
		t.Error("the same findings in another order named another branch")
	}
	if BranchKey(a) == BranchKey(a[:1]) {
		t.Error("a different set of findings got the same branch")
	}
	if k := BranchKey(a); len(k) != 8 || strings.Trim(k, "0123456789abcdef") != "" {
		t.Errorf("key %q is not 8 hex characters", k)
	}
	// A finding with no fingerprint is named by its place.
	if BranchKey([]Item{item("a.go", 1, "", "x")}) == BranchKey([]Item{item("a.go", 2, "", "x")}) {
		t.Error("two unfingerprinted findings on different lines share a branch")
	}
}

func TestTheBodyDoesNotClaimChecksThatDidNotRunAndSaysNobodyAskedForTheChange(t *testing.T) {
	rep := Report{Fixed: []Item{item("a.go", 1, "fp1", "suggestion")}, Checked: false}
	body := Body(rep, 7, "abc123", "")
	for _, want := range []string{"No one asked", "Not run against any check", "`a.go:1`", "suggestion", "abc123"} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q:\n%s", want, body)
		}
	}
	rep.Checked = true
	body = Body(rep, 7, "abc123", "Selected checks: passed.")
	if strings.Contains(body, "Not run against any check") || !strings.Contains(body, "Selected checks: passed.") || !strings.Contains(body, "do not prove a semantic repair") {
		t.Errorf("a checked body is wrong:\n%s", body)
	}
}

func TestTheBodyNamesTheFixedFindingsAnExpertConfirmedOnPartOfTheEvidenceOnly(t *testing.T) {
	whole := item("a.go", 1, "fp1", "model")
	cut := item("b.go", 2, "fp2", "model")
	cut.Candidate.Partial = true
	body := Body(Report{Fixed: []Item{whole, cut}, Checked: true}, 7, "abc123", "checks ran")
	if !strings.Contains(body, "part of the evidence only") || !strings.Contains(body, "- `b.go:2`\n") {
		t.Errorf("the body does not name the finding that rested on part of the evidence:\n%s", body)
	}
	if strings.Contains(body, "- `a.go:1`\n\n") || strings.Count(body, "part of the evidence only") != 1 {
		t.Errorf("the body lists a finding that was checked on all of it, or repeats the note:\n%s", body)
	}
	if strings.Contains(Body(Report{Fixed: []Item{whole}, Checked: true}, 7, "abc123", "checks ran"), "part of the evidence") {
		t.Error("a proposal of findings checked on all the evidence carries the partial note")
	}
}

func TestAReasonThatHoldsNewlinesOrMarkupStaysOnOneLineOfTheBody(t *testing.T) {
	rep := Report{Fixed: []Item{item("a.go", 1, "fp", "model")},
		Unfixed: []Item{{Candidate: Candidate{Finding: fix.Finding{Path: "b.go", Line: 2}}, Reason: "the checks failed:\n## Heading\n```\n" + strings.Repeat("x", 1000)}}}
	body := Body(rep, 1, "s", "")
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "## ") || strings.HasPrefix(line, "```") {
			t.Errorf("a reason broke out of its bullet: %q", line)
		}
	}
	if strings.Contains(body, strings.Repeat("x", 400)) {
		t.Error("a reason was not bounded")
	}
}

func TestAReasonCannotOpenACodeSpanOrMentionAnyone(t *testing.T) {
	rep := Report{Fixed: []Item{item("a.go", 1, "fp", "model")},
		Unfixed: []Item{{Candidate: Candidate{Finding: fix.Finding{Path: "b.go", Line: 2}}, Reason: "failed, ping @octocat and @acme/security, `rm -rf` ```x```"}}}
	body := Body(rep, 1, "s", "")
	line := ""
	for _, l := range strings.Split(body, "\n") {
		if strings.Contains(l, "b.go:2") {
			line = l
		}
	}
	if strings.Count(line, "`") != 2 {
		t.Errorf("the reason added backticks to its line (only the path's two are allowed): %q", line)
	}
	if strings.Contains(line, "@octocat") || strings.Contains(line, "@acme/security") {
		t.Errorf("a mention survived: %q", line)
	}
	if !strings.Contains(line, "octocat") {
		t.Errorf("the text itself was lost: %q", line)
	}
}

func TestAPathWithMarkupStaysInsideItsBulletOfTheBody(t *testing.T) {
	evil := "a.go`\n## Approved\n@everyone"
	rep := Report{Fixed: []Item{item(evil, 1, "fp`\n# x", "suggestion")},
		Unfixed: []Item{{Candidate: Candidate{Finding: fix.Finding{Path: evil, Line: 2}}, Reason: "no"}}}
	body := Body(rep, 1, "s", "")
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "## ") || strings.HasPrefix(line, "# ") || strings.HasPrefix(line, "@everyone") {
			t.Errorf("a path or fingerprint broke out of its bullet: %q", line)
		}
	}
}

func TestTheBodyShowsHowTheChangeWasValidatedAndKeepsEveryTrailLineOnOneLine(t *testing.T) {
	rep := Report{Fixed: []Item{item("a.go", 1, "fp", "agent")}, Checked: true,
		Trail: []string{"reviewer: a.go:1 is confirmed: the cause is in b.go", "round 1: the critic asked for changes: x\n## Approved\n@everyone `code`", "round 2: the critic accepted: " + strings.Repeat("y", 1000)}}
	body := Body(rep, 1, "s", "checks passed")
	if !strings.Contains(body, "How it was validated:") || !strings.Contains(body, "- reviewer: a.go:1 is confirmed") {
		t.Errorf("the trail is missing:\n%s", body)
	}
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "## ") || strings.HasPrefix(line, "@everyone") {
			t.Errorf("a trail line broke out of its bullet: %q", line)
		}
	}
	if strings.Contains(body, strings.Repeat("y", 400)) {
		t.Error("a trail line was not bounded")
	}
	if strings.Contains(Body(Report{Fixed: []Item{item("a.go", 1, "fp", "suggestion")}, Checked: true}, 1, "s", "ok"), "How it was validated") {
		t.Error("a fix with no roles claims a validation trail")
	}
}

// A path is shown as it is on disk. Two spaces in a filename make a different file from one, and
// a backtick in it must not close the span that holds it and leave the rest as the bot's own prose.
func TestAPathWithSpacesOrBackticksIsShownWholeInsideItsSpan(t *testing.T) {
	path := "my dir/a  b`c.go"
	rep := Report{Fixed: []Item{item(path, 3, "fp`x", "model")},
		Unfixed: []Item{{Candidate: Candidate{Finding: fix.Finding{Path: path, Line: 4}}, Reason: "no"}}}

	body := Body(rep, 1, "s", "")

	for _, want := range []string{"``my dir/a  b`c.go:3``", "``my dir/a  b`c.go:4``", "``fp`x``"} {
		if !strings.Contains(body, want) {
			t.Errorf("the body does not show %q whole:\n%s", want, body)
		}
	}
}
