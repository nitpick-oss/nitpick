package vcs

import (
	"fmt"
	"strings"

	"github.com/nitpick-oss/nitpick/internal/md"
)

// offDiffIndex lists the findings that have no inline thread: a numbered list of mark, title
// and location, collapsed past maxTableRows. Empty when there are none.
//
// More than maxTableRows are cut from the end, and the count in the heading stays the full
// count, with a line under the list saying how many it does not show, so a reader is never told
// a review has fewer findings than it has.
func offDiffIndex(entries []IndexEntry) string {
	if len(entries) == 0 {
		return ""
	}
	shown := entries
	if len(shown) > maxTableRows {
		shown = shown[:maxTableRows]
	}

	var b strings.Builder
	fmt.Fprintf(&b, "\n\n<details><summary><b>Outside the diff (%d)</b></summary>\n\n", len(entries))
	for i, e := range shown {
		title := indexTitle(e.Title)
		if title == "" {
			title = "(untitled)"
		}
		mark := e.Mark
		if mark == "" {
			mark = strings.TrimSpace(e.Severity)
			if mark != "" {
				mark = strings.ToUpper(mark[:1]) + mark[1:]
			}
		}
		fmt.Fprintf(&b, "%d. %s %s, %s\n", i+1, md.Flat(mark), title, md.Code(fmt.Sprintf("%s:%d", e.Path, e.Line)))
	}
	if left := len(entries) - len(shown); left > 0 {
		fmt.Fprintf(&b, "\n_%d more not shown._\n", left)
	}
	b.WriteString("\n</details>\n")
	return b.String()
}
