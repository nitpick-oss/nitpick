package review

import (
	"regexp"
	"strings"
	"testing"
)

// A cut that lands inside an escape leaves markup nobody typed: half an entity, a backslash that
// escapes the next character on the page, a code fence with no partner. The three helpers cut the
// raw value so that cannot happen, and this is what fails if one escapes first and cuts after.
func TestAClippedFieldNeverEndsInsideItsOwnEscape(t *testing.T) {
	halfEntity := regexp.MustCompile(`&[a-z#0-9]*…`)
	danglingBackslash := regexp.MustCompile(`(^|[^\\])(\\\\)*\\…`)

	helpers := map[string]func(string, int) string{
		"textClipped": textClipped, "literalClipped": literalClipped, "codeClipped": codeClipped,
	}
	fields := map[string]string{
		"entities":   strings.Repeat("<", 400),
		"ampersands": strings.Repeat("&", 400),
		"quotes":     strings.Repeat(`"`, 400),
		"backslash":  strings.Repeat(`\`, 400),
		"brackets":   strings.Repeat("[", 400),
		"backticks":  strings.Repeat("`", 400),
	}
	for hn, helper := range helpers {
		for fn, field := range fields {
			for n := 20; n <= 41; n++ {
				got := helper(field, n)
				if len(got) > n+1 {
					t.Errorf("%s(%s, %d) published %d bytes", hn, fn, n, len(got))
				}
				if halfEntity.MatchString(got) && hn != "codeClipped" {
					t.Errorf("%s(%s, %d) cut inside an entity: %q", hn, fn, n, got)
				}
				if hn == "literalClipped" && danglingBackslash.MatchString(got) {
					t.Errorf("%s(%s, %d) left a backslash that escapes the cut mark: %q", hn, fn, n, got)
				}
				if hn == "codeClipped" {
					if open := leadingTicks(got); open == 0 || !strings.HasSuffix(got, strings.Repeat("`", open)) {
						t.Errorf("%s(%s, %d) left an unclosed code span: %q", hn, fn, n, got)
					}
				}
			}
		}
	}
}

func leadingTicks(s string) int { return len(s) - len(strings.TrimLeft(s, "`")) }

// The published text is within its bound for any field, not within five times it. The bound is
// the one the per-notice ceilings are written against.
func TestAClippedFieldIsNoLongerThanItsBound(t *testing.T) {
	for _, field := range []string{
		strings.Repeat("&", 3000), strings.Repeat("`", 3000), strings.Repeat(`\`, 3000),
		strings.Repeat(`"<@|*`, 600), strings.Repeat("ü", 3000),
	} {
		for name, helper := range map[string]func(string, int) string{
			"textClipped": textClipped, "literalClipped": literalClipped, "codeClipped": codeClipped,
		} {
			if got := helper(field, maxNoticeText); len(got) > maxNoticeText {
				t.Errorf("%s published %d bytes for a bound of %d", name, len(got), maxNoticeText)
			}
		}
	}
}

// Short text passes through whole and unmarked, so the bound costs nothing where it is not hit.
func TestAFieldWithinItsBoundIsNotCut(t *testing.T) {
	if got := literalClipped("a_b <c>", 120); got != `a\_b &lt;c&gt;` {
		t.Errorf("literalClipped altered a short field: %q", got)
	}
	if got := codeClipped("a/b.go", 120); got != "`a/b.go`" {
		t.Errorf("codeClipped altered a short path: %q", got)
	}
}
