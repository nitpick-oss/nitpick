package review

import (
	"strings"
	"testing"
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
