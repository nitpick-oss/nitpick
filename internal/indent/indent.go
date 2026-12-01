// Package indent gives a replacement the indentation of the lines it replaces.
package indent

import "strings"

// Restore puts the indentation of the replaced lines back on a replacement that dropped
// all of its own. A model that is shown a line often answers with the line trimmed, and a
// forge applies a suggestion literally, so the change arrives at column 0: in Go the file
// is no longer formatted, and in Python the change means something else. The replaced
// lines' shared indentation is put on every non-blank line, so the nesting inside the
// replacement is kept.
//
// A replacement that kept any indentation of its own, or one with nothing to restore
// because the replaced lines are not indented or are not known, is returned as it was.
func Restore(replaced []string, text string) string {
	prefix := common(replaced)
	if text == "" {
		return text
	}
	parts := strings.Split(text, "\n")
	if common(parts) != "" || !hasCode(parts) {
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

// common is the leading spaces and tabs that every non-blank line starts with.
func common(lines []string) string {
	shared, seen := "", false
	for _, l := range lines {
		if strings.TrimSpace(l) == "" {
			continue
		}
		lead := l[:len(l)-len(strings.TrimLeft(l, " \t"))]
		if !seen {
			shared, seen = lead, true
			continue
		}
		n := 0
		for n < len(shared) && n < len(lead) && shared[n] == lead[n] {
			n++
		}
		shared = shared[:n]
	}
	return shared
}
