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
// of it, and the note under it says how many, so a reader is never told a review has fewer
// findings than it has. With no room for a list at all it is one line of counts.
func (g *GitHub) findingIndexBySeverity(ref Ref, comments []Comment, room int) string {
	if len(comments) == 0 {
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

	order := append(append([]string{}, severityOrder...), unknown...)
	if room <= leftOutNoteBytes {
		return severityCounts(groups, order, len(comments), room)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "\n\n**Findings (%d)**\n\n", len(comments))
	budget := room - b.Len() - leftOutNoteBytes
	left := 0
	for _, sev := range order {
		group := groups[sev]
		if len(group) == 0 {
			continue
		}
		head := fmt.Sprintf("<details><summary><b>%s</b> · %d</summary>\n\n", md.HTML(titleCase(sev)), len(group))
		const tail = "\n</details>\n\n"
		lines := make([]string, len(group))
		for i, c := range group {
			title := indexTitle(c.Title)
			if title == "" {
				title = "(untitled)"
			}
			lines[i] = fmt.Sprintf("%d. [%s](%s#%s) %s\n", i+1, title, base, diffAnchor(c.Path, c.Side, c.Line),
				md.Code(fmt.Sprintf("%s:%d", c.Path, c.Line)))
		}
		// A row that opens and shows nothing says a count and hides what it counts, so a group is
		// written only when its first finding fits beside its heading.
		if budget < len(head)+len(tail)+len(lines[0]) {
			left += len(group)
			continue
		}
		b.WriteString(head)
		budget -= len(head) + len(tail)
		for i, line := range lines {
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

// severityCounts is what the grouped index shrinks to when there is no room for a list: one
// line saying how many findings there are at each severity, which is the part of the index a
// reader most needs. Empty when even that does not fit.
func severityCounts(groups map[string][]Comment, order []string, total, room int) string {
	var parts []string
	for _, sev := range order {
		if n := len(groups[sev]); n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, md.HTML(sev)))
		}
	}
	line := fmt.Sprintf("\n\n**Findings (%d)**: %s\n", total, strings.Join(parts, ", "))
	if len(line) > room {
		return ""
	}
	return line
}
