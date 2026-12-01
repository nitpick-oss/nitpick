package review

import (
	"go/format"
	"strings"

	"github.com/nitpick-oss/nitpick/internal/diff"
)

// goFragmentFormatted says whether text, a run of Go statements or declarations, is what
// gofmt writes for it. decided is false when the text does not parse as a fragment, which
// is what a `case` clause or an `else` branch does, and which says nothing about whether it
// is formatted.
func goFragmentFormatted(text string) (formatted, decided bool) {
	out, err := format.Source([]byte(text))
	if err != nil {
		return false, false
	}
	return strings.TrimRight(string(out), "\n") == strings.TrimRight(text, "\n"), true
}

// holdUnformattedGo keeps a Go suggestion that gofmt would rewrite from being offered as a
// one-click change. The forge applies a block literally, so it commits code the
// repository's formatting check then fails, as it did for a suggestion on #320.
//
// A fragment is formatted relative to itself, so this cannot see a block at the wrong
// depth as a whole, which is restoreSuggestionIndent's job. It sees spacing, the
// indentation of a line against its neighbours, and blank lines.
//
// It holds only when the lines being replaced are formatted as a fragment and the
// replacement is not. The lines of an aligned struct literal or a run of trailing
// comments fail the same test as their own replacement, so those are left alone rather
// than held for what the file already looked like; the same rule keeps autofix from
// blaming an edit for a file that was unformatted before it. Lines the diff does not show
// are not guessed at.
func holdUnformattedGo(findings []Finding, files diff.Files) []Finding {
	for i := range findings {
		f := &findings[i]
		f.FormatHeld = false
		if !strings.HasSuffix(f.Path, ".go") || strings.TrimSpace(f.Suggestion) == "" {
			continue
		}
		current, ok := replacedLines(f, files)
		if !ok {
			continue
		}
		if before, decided := goFragmentFormatted(strings.Join(current, "\n")); !decided || !before {
			continue
		}
		if after, decided := goFragmentFormatted(f.Suggestion); decided && !after {
			f.FormatHeld = true
			f.FixValidated = false
		}
	}
	return findings
}
