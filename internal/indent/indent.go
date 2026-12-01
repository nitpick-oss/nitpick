// Package indent gives a replacement the indentation of the lines it replaces.
package indent

import "strings"

// Restore puts the indentation of the replaced lines on a replacement that dropped it,
// because a forge applies a suggestion literally and a trimmed line commits at column 0.
// It restores only an unambiguous shape: every line at column 0, or the first line and at
// least one other at column 0 (a closing brace), in the indentation characters the replaced
// lines use. Anything else comes back as it was, since a wrong guess edits the file as
// surely as the missing indentation does. A deliberate dedent to column 0 cannot be told
// from a trimmed line and is restored.
func Restore(replaced []string, text string) string {
	prefix := common(replaced)
	if prefix == "" || text == "" {
		return text
	}
	parts := strings.Split(text, "\n")
	leads, flush := leadsOf(parts)
	if len(leads) == 0 || !shaped(leads, flush, prefix) {
		return text
	}
	for i, p := range parts {
		if strings.TrimSpace(p) != "" {
			parts[i] = prefix + p
		}
	}
	return strings.Join(parts, "\n")
}

// leadsOf is the leading whitespace of each non-blank line, and how many are at column 0.
func leadsOf(lines []string) (leads []string, flush int) {
	for _, l := range lines {
		if strings.TrimSpace(l) == "" {
			continue
		}
		lead := l[:len(l)-len(strings.TrimLeft(l, " \t"))]
		if lead == "" {
			flush++
		}
		leads = append(leads, lead)
	}
	return leads, flush
}

// shaped reports whether the leads are those of a replacement that is restored.
func shaped(leads []string, flush int, prefix string) bool {
	if leads[0] != "" {
		return false
	}
	if flush != len(leads) && flush < 2 {
		return false
	}
	for _, lead := range leads {
		for _, r := range lead {
			if !strings.ContainsRune(prefix, r) {
				return false
			}
		}
	}
	return true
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
		shared = shared[:n+1]
	}
	return shared
}
