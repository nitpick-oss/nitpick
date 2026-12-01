// Package autofix decides which published findings to fix without being asked, applies
// the fixes that need no model, checks the result against a set of write guards, and
// reports what became of every finding it was given.
//
// It never writes to a repository. It produces file contents and a report, and
// vcs.ChangeProposer publishes them, so the guards that decide whether a change may be
// written stay beside the write.
package autofix

import (
	"errors"
	"fmt"
	"strings"
)

// maxSpan is the most lines one suggestion may replace. A suggestion is a local edit.
const maxSpan = 200

// Suggestion returns the text of the first suggestion block in a comment body: a fenced
// block whose info string is "suggestion", as the forge renders as a one-click change.
// Fences are read as markdown reads them. A fence opened inside another fence is text,
// so a suggestion quoted in an outer code block is not one, and the forge shows no button
// for it. The first top-level fence that is not closed ends the search, since it holds
// everything after it.
//
// The text ends with a newline, so a block of one blank line (a suggestion to put a
// blank line there) is "\n" and an empty block (a suggestion to delete the lines) is "".
//
// The body is text a person may have edited, so what this returns is a claim and not a
// fact. Whatever applies it checks the result.
func Suggestion(body string) (string, bool) {
	// An HTML comment hides text from the rendered comment, so a block inside one is a
	// change no reader saw. The review's own marker closes before nothing follows it, so
	// only a comment still open where a fence begins is refused.
	open := false
	for _, ln := range strings.Split(body, "\n") {
		if _, ok := openFence(ln); ok && open {
			return "", false
		}
		if i := strings.LastIndex(ln, "<!--"); i >= 0 && !strings.Contains(ln[i:], "-->") {
			open = true
		}
		if strings.Contains(ln, "-->") && (!strings.Contains(ln, "<!--") || strings.LastIndex(ln, "-->") > strings.LastIndex(ln, "<!--")) {
			open = false
		}
	}
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	for i := 0; i < len(lines); i++ {
		f, ok := openFence(lines[i])
		if !ok {
			continue
		}
		end := -1
		for j := i + 1; j < len(lines); j++ {
			if closesFence(lines[j], f) {
				end = j
				break
			}
		}
		if end < 0 {
			return "", false
		}
		if f.info == "suggestion" {
			if end == i+1 {
				return "", true
			}
			return strings.Join(lines[i+1:end], "\n") + "\n", true
		}
		i = end
	}
	return "", false
}

type fence struct {
	char byte
	n    int
	info string
}

// openFence reads a line that opens a fenced block: up to three spaces, then three or
// more backticks or tildes, then an info string. A backtick fence's info has no backtick.
func openFence(line string) (fence, bool) {
	s := strings.TrimLeft(line, " ")
	if len(line)-len(s) > 3 || len(s) < 3 || (s[0] != '`' && s[0] != '~') {
		return fence{}, false
	}
	c := s[0]
	n := 0
	for n < len(s) && s[n] == c {
		n++
	}
	if n < 3 {
		return fence{}, false
	}
	info := strings.TrimSpace(s[n:])
	if c == '`' && strings.Contains(info, "`") {
		return fence{}, false
	}
	return fence{char: c, n: n, info: info}, true
}

// closesFence reports whether a line closes the fence: the same character, at least as
// many of it, and nothing else.
func closesFence(line string, f fence) bool {
	s := strings.TrimLeft(line, " ")
	if len(line)-len(s) > 3 {
		return false
	}
	n := 0
	for n < len(s) && s[n] == f.char {
		n++
	}
	return n >= f.n && strings.TrimSpace(s[n:]) == ""
}

// Splice replaces lines start through end (counted from 1, both included) of content
// with text, and keeps what surrounds them. An empty text deletes the lines. The line
// ending of the file is kept, and so is whether it ends with one.
func Splice(content string, start, end int, text string) (string, error) {
	if start < 1 || end <= start {
		return "", fmt.Errorf("lines %d to %d are not a range", start, end)
	}
	if end-start+1 > maxSpan {
		return "", fmt.Errorf("a suggestion may replace at most %d lines", maxSpan)
	}
	lines := splitKeep(content)
	if end > len(lines) {
		return "", fmt.Errorf("the file has %d lines and the suggestion replaces through %d", len(lines), end)
	}
	eol := "\n"
	if strings.Contains(content, "\r\n") && !strings.Contains(strings.ReplaceAll(content, "\r\n", ""), "\n") {
		eol = "\r\n"
	}
	last := lines[end-1]
	lastEOL := ""
	switch {
	case strings.HasSuffix(last, "\r\n"):
		lastEOL = "\r\n"
	case strings.HasSuffix(last, "\n"):
		lastEOL = "\n"
	}

	var repl []string
	if norm := strings.ReplaceAll(text, "\r\n", "\n"); norm != "" {
		repl = strings.Split(strings.TrimSuffix(norm, "\n"), "\n")
	}
	var out strings.Builder
	for _, l := range lines[:start-1] {
		out.WriteString(l)
	}
	for i, l := range repl {
		out.WriteString(l)
		if i < len(repl)-1 {
			out.WriteString(eol)
		}
	}
	if len(repl) > 0 {
		out.WriteString(lastEOL)
	}
	for _, l := range lines[end:] {
		out.WriteString(l)
	}
	return out.String(), nil
}

// splitKeep splits after each newline, so joining the parts gives the text back.
func splitKeep(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.SplitAfter(s, "\n")
	if parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	return parts
}

// ErrOverlap is returned when two suggestions want the same lines.
var ErrOverlap = errors.New("suggestions overlap")
