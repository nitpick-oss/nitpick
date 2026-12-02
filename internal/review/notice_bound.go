package review

import (
	"fmt"
	"github.com/nitpick-oss/nitpick/internal/md"
	"sort"
	"strings"
	"unicode/utf8"
)

// The forge keeps the first 60,000 bytes of a summary and the engineering practices block is
// written last, so every notice that is kept whole has to stop growing somewhere. These are
// the places: a list names a few entries and counts the rest, a free-text field is cut where
// it is written, and fitSummary shares what is left among the notices that are still too big.
const (
	// maxNoticeItems is how many entries a notice lists before it counts the rest.
	maxNoticeItems = 10

	// maxRosterListed is how many analyzers the roster lists. It is longer because each line is
	// one analyzer and the headline above it already counts all of them.
	maxRosterListed = 20

	// maxNoticeText is the most one entry's free text may take. Analyzer errors, config keys
	// and model names come from the tree under review.
	maxNoticeText = 120

	// maxPathText is the most a path takes in a notice. Longer than free text, and still short
	// enough that a list of them is bounded.
	maxPathText = 100

	// maxProseBytes bounds the walkthrough a model wrote. A model can answer at its output
	// ceiling, which is many times what a summary holds.
	maxProseBytes = 8000

	// maxMermaidBytes bounds the flow diagram. A diagram cut in the middle does not render, so
	// one over the bound is not drawn at all.
	maxMermaidBytes = 8000

	// minNoticeBytes is the least a notice is cut to. Below it a headline and its first lines
	// do not fit, and a notice that says only that it was cut explains nothing.
	minNoticeBytes = 600
)

// clipText cuts s to at most n bytes on a rune boundary and marks the cut.
func clipText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	const mark = "…"
	cut := max(n-len(mark), 0)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + mark
}

// The three helpers below clip the raw value first and escape it second. Cutting escaped text
// can land inside an entity, a backslash pair or a code fence, and the cut then leaves markup
// that was never typed. The price is that the published length is a little over n; every
// ceiling here is a bound on a notice that is itself cut whole, so the margin is covered.

// textClipped is md.Text for prose that has to stay short.
func textClipped(s string, n int) string { return md.Text(clipText(md.Flat(s), n)) }

// literalClipped is md.Literal for text a diff supplied that has to stay short.
func literalClipped(s string, n int) string { return md.Literal(clipText(md.Flat(s), n)) }

// codeClipped is md.Code for a path or a name that has to stay short.
func codeClipped(s string, n int) string { return md.Code(clipText(md.Flat(s), n)) }

// cutLines keeps the whole lines of text that fit in limit bytes and returns how many it left
// out. When even the first line does not fit it keeps the start of that line instead, so a
// single huge line is shortened and not turned into nothing.
func cutLines(text string, limit int) (kept string, hidden int) {
	lines := strings.SplitAfter(text, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	used, shown := 0, 0
	for _, l := range lines {
		if used+len(l) > limit {
			break
		}
		used += len(l)
		shown++
	}
	if shown == 0 && len(lines) > 0 {
		return strings.TrimRight(clipText(lines[0], limit), "\n"), len(lines) - 1
	}
	return strings.Join(lines[:shown], ""), len(lines) - shown
}

// noticeCutNote is the room kept for what boundNotice appends after the cut.
const noticeCutNote = 220

// openBlocks reports what a cut text leaves open: the fence that has not been closed, and how
// many <details> blocks. Only a line that starts with the marker counts, which is where this
// renderer writes them, so prose that mentions a tag in a sentence or a code span does not.
func openBlocks(kept string) (fence string, details int) {
	for _, line := range strings.Split(kept, "\n") {
		t := strings.TrimLeft(line, " ")
		switch {
		case fence != "":
			if strings.HasPrefix(t, fence) {
				fence = ""
			}
		case strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~"):
			fence = strings.Repeat(t[:1], len(t)-len(strings.TrimLeft(t, t[:1])))
		case strings.HasPrefix(t, "</details>"):
			details = max(details-1, 0)
		case strings.HasPrefix(t, "<details"):
			details++
		}
	}
	return fence, details
}

// closeCut ends a cut text: what it left open is closed, and the note says how much was left out.
func closeCut(kept string, hidden int) string {
	var b strings.Builder
	b.WriteString(kept)
	if !strings.HasSuffix(kept, "\n") {
		b.WriteString("\n")
	}
	fence, details := openBlocks(kept)
	if fence != "" {
		b.WriteString(fence + "\n")
	}
	for ; details > 0; details-- {
		b.WriteString("</details>\n")
	}
	if hidden > 0 {
		fmt.Fprintf(&b, "\n%d more line(s) of this section are not shown, to keep the review within the size GitHub keeps.\n", hidden)
	} else {
		b.WriteString("\nThis section is cut here, to keep the review within the size GitHub keeps.\n")
	}
	return b.String()
}

// boundNotice shortens a notice to at most limit bytes at a line, closes what the cut left
// open, and says how much it left out. A <details> block or a fenced block that was cut would
// swallow the rest of the summary, so each is closed again, and the closing is counted in the
// limit: the text is cut again, shorter, until what is returned fits.
func boundNotice(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	budget := max(limit-noticeCutNote, 0)
	for {
		kept, hidden := cutLines(text, budget)
		out := closeCut(kept, hidden)
		if len(out) <= limit {
			return out
		}
		if budget == 0 {
			return clipText(out, limit)
		}
		budget = max(budget-(len(out)-limit), 0)
	}
}

// noticeShare is the size every notice may reach so that all of them together fit in
// capacity. A notice under the share keeps all of its own room, and the room it does not use
// goes to the larger ones, so a small notice is never cut to pay for a large one. It returns
// the largest int when everything already fits.
func noticeShare(sizes []int, capacity int) int {
	total := 0
	for _, s := range sizes {
		total += s
	}
	if total <= capacity {
		return int(^uint(0) >> 1)
	}
	sorted := append([]int(nil), sizes...)
	sort.Ints(sorted)
	left := capacity
	for i, s := range sorted {
		share := left / (len(sorted) - i)
		if s > share {
			return max(share, minNoticeBytes)
		}
		left -= s
	}
	return int(^uint(0) >> 1)
}

// moreItems says how many entries a bounded list stopped naming, so a short list is not read
// as a complete one.
func moreItems(rest int, what string) string {
	return fmt.Sprintf("and %d more %s", rest, what)
}
