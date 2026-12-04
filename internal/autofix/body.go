package autofix

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"github.com/nitpick-oss/nitpick/internal/md"
)

// BranchKey names the set of findings a pass fixed, for the branch. The same findings
// give the same key, so asking again is recognised as a repeat and not as new work, and
// a different set gets its own branch.
func BranchKey(fixed []Item) string {
	keys := make([]string, 0, len(fixed))
	for _, it := range fixed {
		fp := it.Candidate.Finding.Fingerprint
		if fp == "" {
			fp = fmt.Sprintf("%s:%d", it.Candidate.Finding.Path, it.Candidate.Finding.Line)
		}
		keys = append(keys, fp)
	}
	sort.Strings(keys)
	sum := sha256.Sum256([]byte(strings.Join(keys, "\n")))
	return hex.EncodeToString(sum[:])[:8]
}

// Body is the pull request body for a proposal. It says that nobody asked for the
// change, what was fixed and how, what was left and why, and what the checks did. It
// claims no more than the checks showed.
func Body(rep Report, number int, base, checks string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Opened automatically for #%d. No one asked for this change: `review.autofix` is on.\n\n", number)
	if rep.Checked {
		b.WriteString(checks)
		b.WriteString("\nThe checks cover what is selected and do not prove a semantic repair. Read the diff.\n\n")
	} else {
		b.WriteString("**Not run against any check.** `review.autofix.require_checks` is off, so this change was proposed without one. The checks on this pull request are the only verification.\n\n")
	}
	fmt.Fprintf(&b, "Written against %s. Whole files were replaced, so anything pushed to #%d after that revision is reverted here, and the whole diff wants reading.\n\n", md.Code(base), number)

	b.WriteString("Fixed:\n")
	for _, it := range rep.Fixed {
		fmt.Fprintf(&b, "- %s (%s), by %s\n", md.Code(fmt.Sprintf("%s:%d", it.Candidate.Finding.Path, it.Candidate.Finding.Line)), md.Code(it.Candidate.Finding.Fingerprint), it.By)
	}
	b.WriteString("\n")
	if partial := partialFixed(rep.Fixed); len(partial) > 0 {
		b.WriteString("An expert confirmed these findings against part of the evidence only, because the rest was over its prompt limit. The files it did not see are the callers this change may affect, so check them:\n")
		for _, it := range partial {
			fmt.Fprintf(&b, "- %s\n", md.Code(fmt.Sprintf("%s:%d", it.Candidate.Finding.Path, it.Candidate.Finding.Line)))
		}
		b.WriteString("\n")
	}
	if len(rep.Unfixed) > 0 {
		b.WriteString("Not fixed:\n")
		for _, it := range rep.Unfixed {
			fmt.Fprintf(&b, "- %s: %s\n", md.Code(fmt.Sprintf("%s:%d", it.Candidate.Finding.Path, it.Candidate.Finding.Line)), oneLine(it.Reason))
		}
		b.WriteString("\n")
	}
	if len(rep.Trail) > 0 {
		b.WriteString("How it was validated:\n")
		for _, line := range rep.Trail {
			fmt.Fprintf(&b, "- %s\n", oneLine(line))
		}
		b.WriteString("\nThe reviewer, the implementer and the critic did not share a conversation. A model wrote each line above, and a model can be wrong. The diff is the thing to read.\n\n")
	}
	if len(rep.Skipped) > 0 {
		fmt.Fprintf(&b, "%d finding(s) were not selected by the policy.\n", len(rep.Skipped))
	}
	return b.String()
}

// partialFixed is the fixed findings whose confirmation covered only part of their evidence.
func partialFixed(fixed []Item) []Item {
	var out []Item
	for _, it := range fixed {
		if it.Candidate.Partial {
			out = append(out, it)
		}
	}
	return out
}

// oneLine keeps a reason, which can hold model or check text, on one line of the body.
// Backticks are replaced so it cannot open a code span that swallows the rest of the
// body, and an @ is followed by a zero-width space so that a name in check output does
// not notify a person or a team.
func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	s = strings.ReplaceAll(s, "`", "'")
	s = strings.ReplaceAll(s, "@", "@\u200b")
	if len(s) > 300 {
		s = s[:300] + "..."
	}
	return s
}
