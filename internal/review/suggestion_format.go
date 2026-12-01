package review

import (
	"go/format"
	"regexp"
	"strings"

	"github.com/nitpick-oss/nitpick/internal/diff"
)

// goFragmentFormatted says whether text, a run of Go statements or declarations, is what
// gofmt writes for it. decided is false when gofmt cannot be asked, which is what a `case`
// clause or an `else` branch does by not parsing, and what a label does by being written one
// level out from the code around it, which a fragment cannot express.
//
// Runs of spaces inside a line are not compared. gofmt pads them to line up a block of
// constants, fields or trailing comments with the lines around it, a fragment does not
// have those lines, and the padding of a correct line looks like a mistake from here.
// Spacing around an operator is still compared, since it is one space or none.
func goFragmentFormatted(text string) (formatted, decided bool) {
	if hasLabel(text) {
		return false, false
	}
	out, err := format.Source([]byte(text))
	if err != nil {
		return false, false
	}
	return withoutPadding(string(out)) == withoutPadding(text), true
}

// labelLine matches a line that begins a label. A `case` or `default` clause also ends in a
// colon and is told apart by its keyword, and `:=` is a declaration, not a label.
var labelLine = regexp.MustCompile(`(?m)^[ \t]*([A-Za-z_][A-Za-z0-9_]*):($|[^=])`)

func hasLabel(text string) bool {
	for _, m := range labelLine.FindAllStringSubmatch(text, -1) {
		if m[1] != "case" && m[1] != "default" {
			return true
		}
	}
	return false
}

// withoutPadding trims trailing newlines and collapses each run of spaces that follows the
// first non-blank character of a line to one space. A line's own indentation is kept.
func withoutPadding(text string) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	for i, l := range lines {
		body := strings.TrimLeft(l, " \t")
		lead := l[:len(l)-len(body)]
		lines[i] = lead + padding.ReplaceAllString(body, " ")
	}
	return strings.Join(lines, "\n")
}

var padding = regexp.MustCompile(` {2,}`)

// holdUnformattedGo keeps a Go suggestion that gofmt would rewrite from being offered as a
// one-click change. The forge applies a block literally, so it commits code the
// repository's formatting check then fails, as it did for a suggestion on #320.
//
// A fragment is formatted relative to itself, so this cannot see a block at the wrong
// depth as a whole, which is restoreSuggestionIndent's job. It sees spacing, the
// indentation of a line against its neighbours, and blank lines.
//
// It holds only when the lines being replaced are formatted as a fragment and the
// replacement is not, so an edit is not blamed for what the file looked like before it, which
// is also the rule autofix applies. Lines the diff does not show are not guessed at. It cannot
// tell a correct suggestion from a wrong one where gofmt needs the neighbouring lines, and in
// those cases it says nothing: a suggestion it lets through is still caught by the
// repository's own formatting check, and one it holds wrongly would be a false statement.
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
