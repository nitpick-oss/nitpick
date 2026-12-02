package review

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/bundle"
	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/flow"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

// huge is a field as long as the tree under review can make one. A bound that is missing shows
// as a notice many times its ceiling, whatever the backstop in fitSummary would have cut later.
var huge = strings.Repeat("y", 3000)

// hostileField is as long as huge and grows under every escaper: a quote and an ampersand
// become entities, a backtick lengthens a code fence, and a backslash and a bracket are
// doubled. A bound that cuts the raw text and escapes after publishes several times its limit.
const hostileField = "\"&<@`\\[|*"

// Each notice is rendered by itself, so a source bound that is removed cannot be hidden by the
// shared cut. The ceilings sit just above what the bounded notice measures with 3,000-byte fields, and an
// unbounded one is over them by tens of kilobytes.
func TestEachNoticeStopsGrowingWhereItIsWrittenWithoutHelpFromTheSharedCut(t *testing.T) {
	for name, field := range map[string]string{
		"plain":   strings.Repeat("y", 3000),
		"hostile": strings.Repeat(hostileField, 3000/len(hostileField)+1)[:3000],
	} {
		t.Run(name, func(t *testing.T) {
			huge = field
			t.Cleanup(func() { huge = strings.Repeat("y", 3000) })
			eachNoticeStopsGrowing(t)
		})
	}
}

func eachNoticeStopsGrowing(t *testing.T) {
	t.Helper()
	cases := []struct {
		name    string
		ceiling int
		render  func() string
	}{
		{"analyzer roster", 6500, func() string {
			r := &Report{}
			for range 3000 {
				r.Linters = append(r.Linters, LinterStatus{Linter: huge, Outcome: LinterFailed, State: huge})
			}
			return linterNotice(r)
		}},
		{"uncovered files", 6000, func() string {
			r := &Report{}
			for i := range 3000 {
				r.Uncovered = append(r.Uncovered, LinterUncovered{Linter: huge, Path: huge, Line: i + 1, Reason: UncoveredBuildExcluded})
			}
			return uncoveredNotice(r)
		}},
		{"discarded analyzer findings", 3600, func() string {
			r := &Report{}
			for i := range 3000 {
				r.Discarded = append(r.Discarded, LinterDiscard{Rule: huge, Path: huge, Line: i + 1, Reason: DiscardPathNotInCheckout})
			}
			return discardNotice(r)
		}},
		{"stages", 3000, func() string {
			r := &Report{}
			for range 3000 {
				r.Stages = append(r.Stages, StageStatus{Stage: huge, Reason: huge})
			}
			return stageNotice(r)
		}},
		{"escalations", 1600, func() string {
			r := &Report{}
			for i := range 3000 {
				r.Escalated = append(r.Escalated, Escalation{Files: []string{"a.go"}, From: huge + fmt.Sprint(i), To: huge})
			}
			return EscalationNotice(r)
		}},
		{"unknown config keys", 1800, func() string {
			cfg := config.Defaults()
			for i := range 3000 {
				cfg.Unknown = append(cfg.Unknown, huge+fmt.Sprint(i))
			}
			return unknownKeyNotice(&Report{Policy: Policy{Config: cfg}})
		}},
		{"flow diagram", 21000, func() string {
			d := &flow.Diagram{Mermaid: huge, Nodes: 30}
			for i := range 3000 {
				d.Calls = append(d.Calls, flow.Call{From: huge, To: huge, Kind: "call", Path: huge, Line: i + 1})
				d.Locations = append(d.Locations, flow.Location{Label: huge, Path: huge, Line: i + 1})
				d.Limits = append(d.Limits, huge)
				d.Changed = append(d.Changed, huge)
			}
			return flowNotice(&Report{Flow: d})
		}},
		{"policy replaced", 700, func() string {
			cfg := config.Defaults()
			cfg.Source = huge
			return policyNotice(&Report{Policy: Policy{Config: cfg, Replaced: true, Modified: huge}})
		}},
		{"repository learnings", 250, func() string {
			return LearningsStatus{State: "retrieved", Applicable: 3, Retrieved: 2, Revision: huge}.notice()
		}},
		{"files that could not be reviewed", 2800, func() string {
			r := &Report{}
			for range 3000 {
				r.Incomplete = append(r.Incomplete, huge)
			}
			return strings.Join(walkthroughParts(r, config.Defaults()), "")
		}},
		{"files not reviewed", 8000, func() string {
			r := &Report{Plan: &bundle.Plan{}}
			for i := range 3000 {
				r.Plan.Skipped = append(r.Plan.Skipped, bundle.Skip{Path: huge, Reason: huge + fmt.Sprint(i)})
			}
			return skipNotes(r)
		}},
		{"files reviewed from the diff only", 8000, func() string {
			r := &Report{Plan: &bundle.Plan{}}
			for i := range 3000 {
				r.Plan.Degraded = append(r.Plan.Degraded, bundle.Skip{Path: huge, Reason: huge + fmt.Sprint(i)})
			}
			return degradedNotes(r)
		}},
		{"files reviewed with reduced context", 8000, func() string {
			r := &Report{Plan: &bundle.Plan{}}
			for i := range 3000 {
				r.Plan.Windowed = append(r.Plan.Windowed, bundle.Skip{Path: huge, Reason: huge + fmt.Sprint(i)})
			}
			return windowedNotes(r)
		}},
		{"nothing was reviewed", 6200, func() string {
			r := &Report{Plan: &bundle.Plan{}}
			for i := range 3000 {
				r.Plan.Skipped = append(r.Plan.Skipped, bundle.Skip{Path: "a.go", Reason: huge + fmt.Sprint(i)})
			}
			return nothingReviewedNotice(r)
		}},
	}
	for _, c := range cases {
		got := c.render()
		if got == "" {
			t.Errorf("%s: the notice rendered nothing, so its size says nothing", c.name)
			continue
		}
		if len(got) > c.ceiling {
			t.Errorf("%s: %d bytes, over its %d: a field or a list in it is no longer bounded where it is written", c.name, len(got), c.ceiling)
		}
	}
}

// boundNotice promises a size, and the closing it adds is part of the size.
func TestBoundNoticeNeverReturnsMoreThanItsLimit(t *testing.T) {
	inputs := map[string]string{
		"details at line starts":  strings.Repeat("<details>\n", 3000),
		"details in a sentence":   strings.Repeat("<details", 3000),
		"one very long line":      strings.Repeat("x", 50000),
		"fences":                  strings.Repeat("```\nx\n", 2000) + "```\n",
		"a fence that never ends": "```mermaid\n" + strings.Repeat("A-->B\n", 3000),
		"tilde fence":             "~~~\n" + strings.Repeat("x\n", 3000),
		"long fence marker":       "`````\n" + strings.Repeat("x\n", 3000),
		"closers with no opener":  strings.Repeat("</details>\n", 3000),
		"ordinary lines":          strings.Repeat("- an entry in a list\n", 3000),
	}
	for name, in := range inputs {
		for _, limit := range []int{minNoticeBytes, 1000, 4000, 20000} {
			if got := boundNotice(in, limit); len(got) > limit {
				t.Errorf("%s at %d: returned %d bytes", name, limit, len(got))
			}
		}
	}
}

// A tag named in a sentence or a code span is not a block, so it is not closed.
func TestATagInProseIsNotCountedAsABlockThatWasLeftOpen(t *testing.T) {
	got := boundNotice("A <details> element in a sentence.\n"+strings.Repeat("filler line\n", 500), 1000)

	if strings.Contains(got, "</details>") {
		t.Errorf("a tag that was never a block was closed:\n%s", got)
	}
}

func TestAFenceOfFourBackticksIsClosedWithFourBackticks(t *testing.T) {
	got := boundNotice("````\n"+strings.Repeat("code\n", 500), 1000)

	if !strings.Contains(got, "\n````\n") {
		t.Errorf("the fence was not closed with the same marker:\n%s", got[len(got)-300:])
	}
}

// The prose is written by a model that read the diff, so a diff can ask for tags.
func TestTagsInAModelWalkthroughCannotPushThePracticesBlockOutOfTheSummary(t *testing.T) {
	report := reportWithPractices()
	report.Summary = strings.Repeat("<details", 3000)
	for _, grow := range growNotice {
		grow(report)
	}
	report.Summary = strings.Repeat("<details", 3000)
	cfg := config.Defaults()
	cfg.Review.SummaryStyle = config.SummaryProse

	body := renderSummary(report, cfg)

	if len(body) > vcs.SummaryBudget {
		t.Errorf("the summary is %d bytes, over the %d the forge keeps", len(body), vcs.SummaryBudget)
	}
	if !strings.Contains(body, "yamllint(truthy)") {
		t.Errorf("the practices block was lost")
	}
}

// The notice that files could not be reviewed is the one a partial review cannot go without, so
// it has to be there however the rest of the summary grows, in either summary style.
func TestTheIncompleteNoticeSurvivesEveryOtherNoticeGrowingInEitherSummaryStyle(t *testing.T) {
	for _, style := range []config.SummaryStyle{config.SummaryReceipt, config.SummaryProse} {
		report := reportWithPractices()
		for _, grow := range growNotice {
			grow(report)
		}
		cfg := config.Defaults()
		cfg.Review.SummaryStyle = style

		body := renderSummary(report, cfg)

		for _, want := range []string{"This review is incomplete", "yamllint(truthy)"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s style: the summary does not contain %q", style, want)
			}
		}
		if len(body) > vcs.SummaryBudget {
			t.Errorf("%s style: the summary is %d bytes, over %d", style, len(body), vcs.SummaryBudget)
		}
	}
}

// The notice that files could not be reviewed stands apart from the narration before it and the
// file notes after it, because each is bounded and shared on its own.
func TestTheIncompleteNoticeIsAPartOfItsOwnAndIsNeverLeftOut(t *testing.T) {
	report := &Report{Summary: "The change refactors the retry helper.", Incomplete: []string{"a.go"},
		Plan: &bundle.Plan{Skipped: []bundle.Skip{{Path: "b.go", Reason: "binary file"}}}}
	cfg := config.Defaults()
	cfg.Review.SummaryStyle = config.SummaryProse

	var own []summaryPart
	for _, p := range summaryParts(report, cfg) {
		if strings.Contains(p.text, "This review is incomplete") {
			own = append(own, p)
		}
	}

	if len(own) != 1 {
		t.Fatalf("%d part(s) carry the incomplete notice, want 1", len(own))
	}
	if own[0].optional {
		t.Errorf("the incomplete notice may be left out")
	}
	for _, other := range []string{"refactors the retry helper", "Files not reviewed"} {
		if strings.Contains(own[0].text, other) {
			t.Errorf("the incomplete notice shares a part with %q, so one cut would take both", other)
		}
	}
}

// With three names or fewer the headline joins them all, and each is clipped on its own.
func TestAFlowHeadlineNamingFewFunctionsClipsEachLongName(t *testing.T) {
	got := flowHeadline([]string{huge, huge})

	if len(got) > 2*2*maxNoticeText {
		t.Errorf("the headline is %d bytes for two names", len(got))
	}
}
