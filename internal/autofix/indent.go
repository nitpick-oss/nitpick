package autofix

import (
	"go/format"

	"github.com/nitpick-oss/nitpick/internal/indent"
)

// keepIndent gives a suggestion the indentation of the lines it replaces. See indent.Restore.
func keepIndent(content string, start, end int, text string) string {
	lines := splitKeep(content)
	if start < 1 || end < start || end > len(lines) {
		return text
	}
	return indent.Restore(lines[start-1:end], text)
}

// unformattedGo reports whether a Go file that was formatted before an edit is not
// formatted after it, or no longer parses. A file that was not formatted to begin with
// is not held to it: the edit did not make it so.
func unformattedGo(old, content string) (string, bool) {
	if before, err := format.Source([]byte(old)); err != nil || string(before) != old {
		return "", false
	}
	after, err := format.Source([]byte(content))
	switch {
	case err != nil:
		return "the new Go file does not parse", true
	case string(after) != content:
		return "the new Go file is not gofmt-formatted", true
	}
	return "", false
}
