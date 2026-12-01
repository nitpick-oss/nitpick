package autofix

import (
	"go/format"
	"strings"
)

// keepIndent gives a suggestion the indentation of the lines it replaces when the model
// that wrote it dropped all of its own. A model that is shown a line often answers with
// the line trimmed, and a forge applies a suggestion literally, so the change arrives
// with the code at column 0: in Go the file is no longer formatted, and in Python the
// change means something else. The replaced lines' shared indentation is put back on
// every non-blank line, so the relative indentation inside the block is kept.
//
// A suggestion that kept any indentation of its own, or that replaces lines with none,
// is returned as it was.
func keepIndent(content string, start, end int, text string) string {
	lines := splitKeep(content)
	if text == "" || start < 1 || end < start || end > len(lines) {
		return text
	}
	prefix := commonIndent(lines[start-1 : end])
	parts := strings.Split(text, "\n")
	if commonIndent(parts) != "" || !hasCode(parts) {
		return text
	}
	for i, p := range parts {
		if strings.TrimSpace(p) != "" {
			parts[i] = prefix + p
		}
	}
	return strings.Join(parts, "\n")
}

func hasCode(lines []string) bool {
	for _, l := range lines {
		if strings.TrimSpace(l) != "" {
			return true
		}
	}
	return false
}

// commonIndent is the leading spaces and tabs that every non-blank line starts with.
func commonIndent(lines []string) string {
	common, seen := "", false
	for _, l := range lines {
		if strings.TrimSpace(l) == "" {
			continue
		}
		lead := l[:len(l)-len(strings.TrimLeft(l, " \t"))]
		if !seen {
			common, seen = lead, true
			continue
		}
		n := 0
		for n < len(common) && n < len(lead) && common[n] == lead[n] {
			n++
		}
		common = common[:n]
	}
	return common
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
