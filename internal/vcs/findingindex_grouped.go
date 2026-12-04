package vcs

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/nitpick-oss/nitpick/internal/md"
)

// severityOrder is the order the groups are listed in, most severe first. A severity this list
// does not know is listed last, under its own name, rather than dropped.
var severityOrder = []string{"critical", "error", "warning", "info", "nit"}

// leftOutNoteBytes is kept free for the note that says how many findings were not listed.
const leftOutNoteBytes = 200

// findingIndexBySeverity lists the inline comments being published under one collapsed row per
// severity, each with its count, every finding a numbered link to its line. Empty when there is
// nothing to list.
//
// The counts are of every finding. When the list would not fit in room, findings are left out
// of it from the end, and the note under it says how many, so a reader is never told a review
// has fewer findings than it has.
func (g *GitHub) findingIndexBySeverity(ref Ref, comments []Comment, room int) string {
	if len(comments) == 0 || room <= leftOutNoteBytes {
		return ""
	}
	base := fmt.Sprintf("%s/%s/%s/pull/%d/files", g.webBase(),
		url.PathEscape(ref.Owner), url.PathEscape(ref.Repo), ref.Number)

	groups := map[string][]Comment{}
	var unknown []string
	for _, c := range comments {
		sev := strings.ToLower(strings.TrimSpace(c.Severity))
		if sev == "" {
			sev = "unspecified"
		}
		if _, ok := groups[sev]; !ok && !knownSeverity(sev) {
			unknown = append(unknown, sev)
		}
		groups[sev] = append(groups[sev], c)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "\n\n**Findings (%d)**\n\n", len(comments))
	budget := room - b.Len() - leftOutNoteBytes
	left := 0
	for _, sev := range append(append([]string{}, severityOrder...), unknown...) {
		group := groups[sev]
		if len(group) == 0 {
			continue
		}
		head := fmt.Sprintf("<details><summary><b>%s</b> · %d</summary>\n\n", titleCase(sev), len(group))
		const tail = "\n</details>\n\n"
		if budget < len(head)+len(tail) {
			left += len(group)
			continue
		}
		b.WriteString(head)
		budget -= len(head) + len(tail)
		for i, c := range group {
			title := indexTitle(c.Title)
			if title == "" {
				title = "(untitled)"
			}
			line := fmt.Sprintf("%d. [%s](%s#%s) %s\n", i+1, title, base, diffAnchor(c.Path, c.Side, c.Line),
				md.CodeCell(fmt.Sprintf("%s:%d", c.Path, c.Line)))
			if budget < len(line) {
				left += len(group) - i
				break
			}
			b.WriteString(line)
			budget -= len(line)
		}
		b.WriteString(tail)
	}
	if left > 0 {
		fmt.Fprintf(&b, "_%d finding(s) are in their threads and not listed here._\n", left)
	}
	return b.String()
}

func knownSeverity(s string) bool {
	for _, k := range severityOrder {
		if s == k {
			return true
		}
	}
	return false
}

func titleCase(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
