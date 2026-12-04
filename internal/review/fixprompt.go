package review

import (
	"fmt"
	"strings"
)

// wholeReviewPrompt folds every finding in a review into one prompt a person or
// a coding agent can act on in a single pass, or "" when there is nothing to fix.
//
// It is assembled from fields the review already holds, as agentPromptBlock is,
// so it asserts nothing the review did not establish. Findings off the diff are
// included: the index lists the ones a reader can open inline, and this is the
// one place that covers all of them.
//
// The block is an optional summary part, so a review too large for the summary
// drops it whole and says so, the way it does the other lists.
func wholeReviewPrompt(findings []Finding) string {
	var inner strings.Builder
	n := 0
	for _, f := range findings {
		n++
		fmt.Fprintf(&inner, "%d. %s  [%s", n, span(oneLine(f.Path), f.Line, f.EndLine), f.Sev())
		if f.Class != "" {
			fmt.Fprintf(&inner, ", %s", oneLine(f.Class))
		}
		inner.WriteString("]\n")
		fmt.Fprintf(&inner, "   %s\n", oneLine(f.Title))
		if r := strings.TrimSpace(f.Rationale); r != "" {
			fmt.Fprintf(&inner, "   %s\n", oneLine(r))
		}
		inner.WriteString("\n")
	}
	if n == 0 {
		return ""
	}

	noun := "findings"
	if n == 1 {
		noun = "finding"
	}
	body := fmt.Sprintf("Fix the %d %s below in one pass. Each gives where it is, how serious it is and why the reviewer raised it. Change only what a finding names.\n\n%s", n, noun, inner.String())
	fence := fenceFor(body)
	return fmt.Sprintf("\n<details><summary>Fix prompt for all %d %s</summary>\n\n%s\n%s%s\n\n</details>\n", n, noun, fence, body, fence)
}
