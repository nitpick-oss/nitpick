package review

import (
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/config"
)

// outsideCodeSpans returns s with every inline code span removed, by the CommonMark rule: a run of
// n backticks opens a span, and the next run of exactly n closes it. A run with no match is
// literal text. What is left is what a reader's browser would parse as markup, so a test that
// says hostile text cannot go live asserts on this and not on the escaped form of the text,
// which differs by where it sits.
func outsideCodeSpans(s string) string {
	var out strings.Builder
	for i := 0; i < len(s); {
		if s[i] != '`' {
			out.WriteByte(s[i])
			i++
			continue
		}
		j := i
		for j < len(s) && s[j] == '`' {
			j++
		}
		n, closed := j-i, -1
		for k := j; k < len(s); {
			if s[k] != '`' {
				k++
				continue
			}
			m := k
			for m < len(s) && s[m] == '`' {
				m++
			}
			if m-k == n {
				closed = m
				break
			}
			k = m
		}
		if closed < 0 {
			out.WriteString(s[i:j])
			i = j
			continue
		}
		out.WriteString(" ")
		i = closed
	}
	return out.String()
}

// Rule 9: the scanner has to see markup that is outside a span, and has to let it go that is inside.
func TestTheCodeSpanScannerSeesMarkupOutsideASpanAndLetsGoOfWhatIsInside(t *testing.T) {
	for name, tc := range map[string]struct {
		in            string
		outsideHolds  string
		outsideAbsent string
	}{
		"markup outside is seen":               {"a <img src=x> b", "<img", ""},
		"markup inside is not":                 {"a `<img src=x>` b", "", "<img"},
		"a longer fence holds a backtick":      {"a ``x`<img>y`` b", "", "<img"},
		"a span that is never closed":          {"a `<img> b", "<img", ""},
		"a run of the wrong length is text":    {"a ``<img>` b", "<img", ""},
		"markup after a closed span is seen":   {"`ok` then <img>", "<img", ""},
		"two spans, markup between them":       {"`a` <b> `c`", "<b>", ""},
		"a link inside a span is not a link":   {"`[x](https://evil.example)`", "", "evil.example"},
		"a link outside a span is":             {"[x](https://evil.example)", "evil.example", ""},
		"an unmatched fence leaves a backtick": {"a ` b", "`", ""},
	} {
		got := outsideCodeSpans(tc.in)
		if tc.outsideHolds != "" && !strings.Contains(got, tc.outsideHolds) {
			t.Errorf("%s: %q left %q, which should hold %q", name, tc.in, got, tc.outsideHolds)
		}
		if tc.outsideAbsent != "" && strings.Contains(got, tc.outsideAbsent) {
			t.Errorf("%s: %q left %q, which should not hold %q", name, tc.in, got, tc.outsideAbsent)
		}
	}
}

// unescaped is the text a reader sees once GitHub has taken the backslash off each escaped
// punctuation mark, so a test can ask whether a message says LLM_PROVIDER without caring whether the
// source wrote LLM\_PROVIDER.
func unescaped(s string) string { return escapedPunctuation.ReplaceAllString(s, "$1") }

var (
	escapedPunctuation = regexp.MustCompile("\\\\([\\\\`*_~\\[\\]|#+=.)-])")
	liveLink           = regexp.MustCompile(`(^|[^\\])\[[^\]]*\]\(`)
	liveMention        = regexp.MustCompile(`@[A-Za-z]`)
)

// liveMarkup names what a reader's browser would act on in text a diff supplied: a tag, a link, a
// mention. Code spans are removed first, because inside one none of it fires.
func liveMarkup(s string) string {
	out := outsideCodeSpans(s)
	switch {
	case strings.Contains(out, "<img") || strings.Contains(out, "<b>"):
		return "a tag"
	case liveLink.MatchString(out):
		return "a link"
	case liveMention.MatchString(out):
		return "a mention"
	}
	return ""
}

const hostile = "x [click](https://evil.example) <b>y</b> @octocat <img src=x>"

// Rule 9 for the scanner behind the call-site tests: it must see each thing it claims to, and
// let the escaped and code-span forms go.
func TestLiveMarkupSeesATagALinkAndAMentionAndNothingEscaped(t *testing.T) {
	for in, want := range map[string]string{
		"a <b>y</b>":                  "a tag",
		"a [x](https://e.example)":    "a link",
		"hi @octocat":                 "a mention",
		"a `<b>` `[x](y)` `@octocat`": "",
		`a \[x\]\(y\) &lt;b&gt;`:      "",
		"hi @\u200boctocat":           "",
	} {
		if got := liveMarkup(in); got != want {
			t.Errorf("liveMarkup(%q) = %q, want %q", in, got, want)
		}
	}
}

// Text a diff supplied cannot go live in any notice that prints it. Each case names the notice,
// because a notice that stopped escaping is a different bug in a different place.
func TestTextFromADiffCannotGoLiveInTheNoticesThatPrintIt(t *testing.T) {
	cfg := config.Defaults()
	for name, notice := range map[string]string{
		"linter state":   linterNotice(&Report{Linters: []LinterStatus{{Linter: "golangci-lint", Outcome: LinterRan, State: hostile}}}),
		"policy failure": policyFailureNotice(errors.New(hostile)),
		"policy edit":    policyNotice(&Report{Policy: Policy{Config: cfg, Replaced: true, Modified: hostile}}),
		"flow headline":  flowHeadline([]string{hostile, "b.go"}),
		"uncovered path": uncoveredNotice(&Report{Uncovered: []LinterUncovered{{Linter: "golangci-lint", Path: hostile, Reason: UncoveredBuildExcluded}}}),
	} {
		if strings.TrimSpace(notice) == "" {
			t.Errorf("%s printed nothing, so this case proves nothing", name)
			continue
		}
		if got := liveMarkup(notice); got != "" {
			t.Errorf("%s: %s is live:\n%s", name, got, notice)
		}
	}
}

// The scanner for what a reader sees has to take an escape off and leave a lone backslash alone.
func TestUnescapedTakesOffEscapesAndNothingElse(t *testing.T) {
	for in, want := range map[string]string{
		`set LLM\_PROVIDER`:           "set LLM_PROVIDER",
		`a\\b`:                        `a\b`,
		`C:\dir`:                      `C:\dir`,
		`\[x\]\|`:                     "[x]|",
		`\- a \# b 1\. c 2\) d \+ \=`: "- a # b 1. c 2) d + =",
	} {
		if got := unescaped(in); got != want {
			t.Errorf("unescaped(%q) = %q, want %q", in, got, want)
		}
	}
}

// An error that begins with a block marker would turn its line of the notice into a bullet or a
// heading and lose the marker. The cause of a policy failure comes from a revision the change
// can influence and is the first thing on its own line, so it is the site that can be hit.
func TestAPolicyFailureCauseCannotStartABlockOfItsOwn(t *testing.T) {
	for _, cause := range []string{"- injected", "# heading", "+ plus", "1. one", "12) twelve"} {
		notice := policyFailureNotice(errors.New(cause))

		var last string
		for _, line := range strings.Split(strings.TrimRight(notice, "\n"), "\n") {
			last = strings.TrimPrefix(line, "> ")
		}
		if blockMarker.MatchString(last) {
			t.Errorf("%q starts a block in the notice: %q", cause, last)
		}
		if got := unescaped(last); got != cause {
			t.Errorf("%q is shown as %q", cause, got)
		}
	}
}

var blockMarker = regexp.MustCompile(`^(#|[-+]\s|\d+[.)]\s)`)
