package review

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/bundle"
	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/flow"
	"github.com/nitpick-oss/nitpick/internal/practices"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

const aLongPath = "internal/some/deeply/nested/package/directory/another/level/below/that/and/one/more/for/luck/file_with_a_long_name.go"

// growNotice fills one notice's source with entries as long as the tree under review can make
// them. Each is a notice renderSummary keeps whole, which is why each needs its own bound.
var growNotice = map[string]func(*Report){
	"analyzer roster": func(r *Report) {
		for i := range 3000 {
			r.Linters = append(r.Linters, LinterStatus{Linter: fmt.Sprintf("analyzer%d", i), Outcome: LinterFailed, State: strings.Repeat("typecheck error ", 40)})
		}
	},
	"uncovered files": func(r *Report) {
		reasons := []UncoveredReason{UncoveredBuildExcluded, UncoveredSuppressed, UncoveredNoModule, UncoveredCgoDisabled, UncoveredNotSelected, UncoveredLanguageVersion, UncoveredBinary}
		for i := range 3000 {
			r.Uncovered = append(r.Uncovered, LinterUncovered{Linter: "golangci-lint", Path: aLongPath, Line: i + 1, Reason: reasons[i%len(reasons)]})
		}
	},
	"discarded analyzer findings": func(r *Report) {
		for i := range 3000 {
			r.Discarded = append(r.Discarded, LinterDiscard{Rule: "govet(x)", Path: aLongPath, Line: i + 1, Reason: DiscardPathNotInCheckout})
		}
	},
	"stages": func(r *Report) {
		for i := range 3000 {
			r.Stages = append(r.Stages, StageStatus{Stage: fmt.Sprintf("deep-review agent %d", i), Reason: strings.Repeat("timed out ", 20)})
		}
	},
	"escalations": func(r *Report) {
		for i := range 3000 {
			r.Escalated = append(r.Escalated, Escalation{Files: []string{"a.go"}, From: fmt.Sprintf("vendor/from-model-%d", i), To: fmt.Sprintf("vendor/to-model-%d", i)})
		}
	},
	"unknown config keys": func(r *Report) {
		cfg := config.Defaults()
		for i := range 3000 {
			cfg.Unknown = append(cfg.Unknown, fmt.Sprintf("review.unknown_key_%d_%s", i, strings.Repeat("x", 80)))
		}
		r.Policy.Config = cfg
	},
	"flow diagram": func(r *Report) {
		d := &flow.Diagram{Mermaid: strings.Repeat("A-->B\n", 3000), Nodes: 3000}
		for i := range 3000 {
			d.Calls = append(d.Calls, flow.Call{From: "a", To: "b", Kind: "call", Path: aLongPath, Line: i + 1})
			d.Locations = append(d.Locations, flow.Location{Label: "f", Path: aLongPath, Line: i + 1})
			d.Limits = append(d.Limits, strings.Repeat("limit ", 20))
			d.Changed = append(d.Changed, aLongPath)
		}
		r.Flow = d
	},
	"model prose": func(r *Report) { r.Summary = strings.Repeat("The change refactors the retry helper. ", 8000) },
	"incomplete files": func(r *Report) {
		for range 3000 {
			r.Incomplete = append(r.Incomplete, aLongPath)
		}
	},
	"files not reviewed": func(r *Report) {
		for i := range 3000 {
			r.Plan.Skipped = append(r.Plan.Skipped, bundle.Skip{Path: aLongPath, Reason: fmt.Sprintf("too big for task %d: %s", i, strings.Repeat("because ", 40))})
		}
	},
	"policy replaced": func(r *Report) {
		r.Policy.Replaced, r.Policy.Modified = true, strings.Repeat("a/", 3000)
	},
}

func reportWithPractices() *Report {
	return &Report{Plan: &bundle.Plan{Batches: []bundle.Batch{{}}}, Practices: failingPractices()}
}

// Each notice is kept whole at any size, so each has to stop growing: the forge keeps the first
// 60,000 bytes and the practices block that says why a check failed is written last.
func TestEveryNoticeKeptWholeLeavesThePracticesBlockInsideTheBudgetAtThreeThousandEntries(t *testing.T) {
	for name, grow := range growNotice {
		report := reportWithPractices()
		grow(report)

		body := renderSummary(report, config.Defaults())

		if len(body) > vcs.SummaryBudget {
			t.Errorf("%s: the summary is %d bytes, over the %d the forge keeps", name, len(body), vcs.SummaryBudget)
		}
		for _, want := range []string{"Engineering practices", "yamllint(truthy)"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: the practices block lost %q", name, want)
			}
		}
		if strings.Count(body, "<details") != strings.Count(body, "</details>") {
			t.Errorf("%s: a block was cut in the middle, %d opened and %d closed", name, strings.Count(body, "<details"), strings.Count(body, "</details>"))
		}
		if strings.Count(body, "```")%2 != 0 {
			t.Errorf("%s: a fenced block was left open", name)
		}
	}
}

// All of them at once is the case a per-notice bound does not cover: each fits alone and the sum
// does not.
func TestEveryNoticeGrowingAtOnceStillLeavesThePracticesBlockInsideTheBudget(t *testing.T) {
	report := reportWithPractices()
	for _, grow := range growNotice {
		grow(report)
	}

	body := renderSummary(report, config.Defaults())

	if len(body) > vcs.SummaryBudget {
		t.Errorf("the summary is %d bytes, over the %d the forge keeps", len(body), vcs.SummaryBudget)
	}
	if !strings.Contains(body, "yamllint(truthy)") {
		t.Errorf("the practices block was lost")
	}
}

// The practices report at its own bound is the tightest the notices can be squeezed, and every
// notice still has to be present, with its headline, when they are.
func TestEveryNoticeGrowingBesideAPracticesReportAtItsBoundKeepsEachHeadline(t *testing.T) {
	var findings []practices.Finding
	for i := range 1500 {
		findings = append(findings, practices.Finding{Rule: "yamllint(truthy)", Target: practices.Target{Kind: practices.FileTarget, ID: "a.yml", Line: i + 1}, Title: strings.Repeat("title ", 8), Blocking: true})
	}
	report := &Report{Plan: &bundle.Plan{Batches: []bundle.Batch{{}}}, Practices: practicesReport(findings...)}
	for _, grow := range growNotice {
		grow(report)
	}

	body := renderSummary(report, config.Defaults())

	if len(body) > vcs.SummaryBudget {
		t.Errorf("the summary is %d bytes, over the %d the forge keeps", len(body), vcs.SummaryBudget)
	}
	for _, want := range []string{"Engineering practices", "more line(s) of this report are not shown",
		"Deterministic analyzers: 3000 did not run", "Analyzer findings not published: 3000", "Analyzed less than it ran over: 1 file(s)",
		"This review did not complete", "did not complete", "This nitpick does not have", "The configuration in this change was not applied",
		"reviewed by a fallback model", "Flow around", "could not be reviewed"} {
		if !strings.Contains(body, want) {
			t.Errorf("the summary does not contain %q", want)
		}
	}
}

// A list that stops naming entries says how many it did not, and its headline still counts all of
// them, so a short list is never read as a complete one.
func TestABoundedNoticeNamesFewEntriesAndCountsTheRest(t *testing.T) {
	cases := map[string]struct{ want []string }{
		"analyzer roster":             {want: []string{"and 2980 more analyzer(s) not listed", "Deterministic analyzers: 3000 did not run"}},
		"discarded analyzer findings": {want: []string{"and 2990 more not listed", "Analyzer findings not published: 3000"}},
		"stages":                      {want: []string{"and 2990 more stage(s) that did not complete"}},
		"unknown config keys":         {want: []string{"and 2990 more key(s)"}},
		"escalations":                 {want: []string{"and 2995 more pair(s) of models"}},
	}
	for name, c := range cases {
		report := reportWithPractices()
		growNotice[name](report)

		body := renderSummary(report, config.Defaults())

		for _, want := range c.want {
			if !strings.Contains(body, want) {
				t.Errorf("%s: the summary does not say %q", name, want)
			}
		}
	}
}

// A first line longer than the whole bound is shortened, not turned into nothing: an empty
// block would read as a check that found no fault.
func TestAPracticesReportWhoseFirstLineIsHugeIsShortenedAndNotDropped(t *testing.T) {
	text := "FAIL yamllint(truthy) " + strings.Repeat("x", 60000) + "\nsecond line\n"

	got := boundPracticesText(text, maxPracticesBytes)

	if len(got) > maxPracticesBytes+300 {
		t.Errorf("the bounded text is %d bytes, over its bound %d", len(got), maxPracticesBytes)
	}
	if !strings.HasPrefix(got, "FAIL yamllint(truthy) ") {
		t.Errorf("the start of the first line was dropped:\n%.120s", got)
	}
	if !strings.Contains(got, "1 more line(s) of this report are not shown") {
		t.Errorf("the lines that were left out are not counted:\n%s", got[len(got)-200:])
	}
}

func TestAReportOfOneHugeLineSaysItWasCutShort(t *testing.T) {
	got := boundPracticesText(strings.Repeat("x", 60000), maxPracticesBytes)

	if !strings.Contains(got, "the last line of this report is cut short") {
		t.Errorf("a cut line is not reported:\n%s", got[len(got)-200:])
	}
}

func TestAClippedTextEndsOnAWholeRuneAndMarksTheCut(t *testing.T) {
	for n := 4; n < 40; n++ {
		got := clipText(strings.Repeat("é", 50), n)
		if len(got) > n || !strings.HasSuffix(got, "…") || strings.ContainsRune(got, '\uFFFD') {
			t.Fatalf("clipText(…, %d) = %q (%d bytes)", n, got, len(got))
		}
	}
	if got := clipText("short", 10); got != "short" {
		t.Errorf("text under the bound was changed: %q", got)
	}
}

func TestACutNoticeKeepsItsHeadlineClosesWhatItOpenedAndCountsWhatItLeftOut(t *testing.T) {
	text := "\n<details>\n<summary>Headline</summary>\n\n```mermaid\n" + strings.Repeat("A-->B\n", 500) + "```\n\n</details>\n"

	got := boundNotice(text, 1000)

	if len(got) > 1000 {
		t.Errorf("the notice is %d bytes, over 1000", len(got))
	}
	for _, want := range []string{"<summary>Headline</summary>", "more line(s) of this section are not shown"} {
		if !strings.Contains(got, want) {
			t.Errorf("the cut notice does not contain %q:\n%s", want, got)
		}
	}
	if strings.Count(got, "<details") != strings.Count(got, "</details>") || strings.Count(got, "```")%2 != 0 {
		t.Errorf("the cut left a block open:\n%s", got)
	}
}

func TestANoticeUnderItsBoundIsReturnedUnchanged(t *testing.T) {
	text := "> **Fast review:** short.\n"
	if got := boundNotice(text, 1000); got != text {
		t.Errorf("a notice that fits was changed: %q", got)
	}
}

// A small notice never pays for a large one, and what the large ones are cut to adds up to what
// there is.
func TestTheRoomIsSharedSoSmallNoticesKeepAllOfTheirsAndTheSumFits(t *testing.T) {
	sizes := []int{300, 500, 900, 40000, 90000, 200000}
	const capacity = 30000

	limit := noticeShare(sizes, capacity)

	total := 0
	for _, s := range sizes {
		total += min(s, limit)
	}
	if total > capacity {
		t.Errorf("the notices add up to %d after the cut, over the %d they share", total, capacity)
	}
	// The three small notices take 1,700 of the 30,000 and the other three split the remaining 28,300.
	if want := (capacity - 300 - 500 - 900) / 3; limit != want {
		t.Errorf("the limit is %d, want %d: the room the small notices leave unused was not handed to the large ones", limit, want)
	}
	if got := noticeShare([]int{300, 500}, capacity); got < 1<<30 {
		t.Errorf("notices that already fit were given a limit of %d", got)
	}
}

func TestNoNoticeIsCutBelowTheLeastThatStillSaysWhatItIs(t *testing.T) {
	sizes := make([]int, 30)
	for i := range sizes {
		sizes[i] = 50000
	}
	if got := noticeShare(sizes, 1000); got != minNoticeBytes {
		t.Errorf("limit = %d, want the floor %d", got, minNoticeBytes)
	}
}

// The share is the last bound, behind the one each notice has. A part that has no bound of its
// own is the only way to see it work, so this goes through fitSummary and not renderSummary.
func TestAPartWithNoBoundOfItsOwnIsCutToWhatIsLeftAndStillSaysSo(t *testing.T) {
	parts := []summaryPart{
		{text: "> **Policy.**\n"},
		{text: "\n<details>\n<summary>Roster</summary>\n\n" + strings.Repeat("- an entry\n", 20000) + "\n</details>\n"},
	}

	got := fitSummary(parts, "BLOCK", 30000)

	if len(got) > 30000 {
		t.Errorf("the summary is %d bytes, over the 30000 it was given", len(got))
	}
	for _, want := range []string{"> **Policy.**", "<summary>Roster</summary>", "more line(s) of this section are not shown", "BLOCK"} {
		if !strings.Contains(got, want) {
			t.Errorf("the summary does not contain %q", want)
		}
	}
}

// A model's walkthrough is bounded where it is written, so it cannot take the share the notices
// need. With room for everything, only its own bound can be what cuts it.
func TestAModelWalkthroughOverItsBoundIsCutAtItsBoundAndNotAtTheSharedRoom(t *testing.T) {
	report := &Report{Summary: strings.Repeat("The change refactors the retry helper.\n", 2000)}
	cfg := config.Defaults()
	cfg.Review.SummaryStyle = config.SummaryProse

	got := walkthrough(report, cfg)

	if len(got) > maxProseBytes+200 {
		t.Errorf("the walkthrough is %d bytes, over its bound %d", len(got), maxProseBytes)
	}
	if !strings.Contains(got, "more line(s) of this section are not shown") {
		t.Errorf("the cut is not reported:\n%s", got[len(got)-200:])
	}
}

// A diagram cut in the middle does not render, so one over its bound is left out whole and the
// notice says why, with the lists below it still describing what it showed.
func TestAFlowDiagramOverItsBoundIsLeftOutWholeAndSaysWhy(t *testing.T) {
	report := &Report{Flow: &flow.Diagram{Mermaid: strings.Repeat("A-->B\n", 3000), Nodes: 30, Changed: []string{"f"},
		Calls: []flow.Call{{From: "a", To: "b", Kind: "call", Path: "a.go", Line: 1}}}}

	got := flowNotice(report)

	if strings.Contains(got, "```mermaid") {
		t.Errorf("a diagram over its bound was drawn")
	}
	for _, want := range []string{"so it is not drawn", "- a to b"} {
		if !strings.Contains(got, want) {
			t.Errorf("the notice does not contain %q:\n%.400s", want, got)
		}
	}
	small := flowNotice(&Report{Flow: &flow.Diagram{Mermaid: "graph TD\n  A-->B\n", Nodes: 2, Changed: []string{"f"}}})
	if !strings.Contains(small, "```mermaid") {
		t.Errorf("a diagram under its bound was not drawn")
	}
}

func TestANoticeUnderTheSharedLimitIsNotCutToPayForALargerOne(t *testing.T) {
	small := "> **Fast review:** " + strings.Repeat("s", 700) + "\n"
	parts := []summaryPart{{text: small}, {text: strings.Repeat("big line\n", 20000)}}

	got := fitSummary(parts, "BLOCK", 20000)

	if !strings.Contains(got, small) {
		t.Errorf("a notice under the shared limit was cut")
	}
}
