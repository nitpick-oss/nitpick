package fix

import (
	"fmt"
	"strings"
)

// maxLCSCells bounds the table that pairs up the lines between a file's unchanged head
// and tail. A rewrite larger than this is shown as everything removed and everything
// added, which is true and only less compact.
const maxLCSCells = 4_000_000

const diffContext = 3

// UnifiedDiff is the change from oldText to newText as a unified diff of one file, or ""
// when they are equal. The critic reads this and not the two whole files, so that what it
// grades is what changed.
func UnifiedDiff(path, oldText, newText string) string {
	if oldText == newText {
		return ""
	}
	a, b := splitLines(oldText), splitLines(newText)
	// A file whose last line has no newline ends in that state, and a change to it has to
	// say so or a reader takes the line as it is not.
	a, b = marked(a, oldText), marked(b, newText)
	ops := editScript(a, b)

	var out strings.Builder
	fmt.Fprintf(&out, "--- a/%s\n+++ b/%s\n", path, path)
	for _, h := range hunks(ops) {
		out.WriteString(h)
	}
	return out.String()
}

// noNewline is written after the last line of a text that does not end in a newline, as
// unified diff writes it. It is part of the line, so two texts that differ only in the
// final newline have a difference to show.
const noNewline = "\n\\ No newline at end of file"

// marked returns the lines, with the last one marked when the text does not end in a
// newline.
func marked(lines []string, text string) []string {
	if text == "" || strings.HasSuffix(text, "\n") || len(lines) == 0 {
		return lines
	}
	out := append([]string(nil), lines...)
	out[len(out)-1] += noNewline
	return out
}

// splitLines splits text into lines without their newline. A text that ends in a
// newline has no empty last line.
func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}

type op struct {
	kind byte // ' ' kept, '-' removed, '+' added
	text string
}

// editScript is the lines of a kept, removed or added, in order.
func editScript(a, b []string) []op {
	head := 0
	for head < len(a) && head < len(b) && a[head] == b[head] {
		head++
	}
	tail := 0
	for tail < len(a)-head && tail < len(b)-head && a[len(a)-1-tail] == b[len(b)-1-tail] {
		tail++
	}
	ma, mb := a[head:len(a)-tail], b[head:len(b)-tail]

	var ops []op
	for _, l := range a[:head] {
		ops = append(ops, op{' ', l})
	}
	ops = append(ops, middle(ma, mb)...)
	for _, l := range a[len(a)-tail:] {
		ops = append(ops, op{' ', l})
	}
	return ops
}

// middle pairs up the lines of the part that changed, by their longest common
// subsequence.
func middle(a, b []string) []op {
	if len(a) == 0 || len(b) == 0 || len(a)*len(b) > maxLCSCells {
		var ops []op
		for _, l := range a {
			ops = append(ops, op{'-', l})
		}
		for _, l := range b {
			ops = append(ops, op{'+', l})
		}
		return ops
	}
	n, m := len(a), len(b)
	lcs := make([][]int32, n+1)
	for i := range lcs {
		lcs[i] = make([]int32, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	var ops []op
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case a[i] == b[j]:
			ops = append(ops, op{' ', a[i]})
			i++
			j++
		case lcs[i+1][j] >= lcs[i][j+1]:
			ops = append(ops, op{'-', a[i]})
			i++
		default:
			ops = append(ops, op{'+', b[j]})
			j++
		}
	}
	for ; i < n; i++ {
		ops = append(ops, op{'-', a[i]})
	}
	for ; j < m; j++ {
		ops = append(ops, op{'+', b[j]})
	}
	return ops
}

// hunks groups the changed lines with diffContext lines of the unchanged text around
// them, merging hunks whose context meets.
func hunks(ops []op) []string {
	var changed []int
	for i, o := range ops {
		if o.kind != ' ' {
			changed = append(changed, i)
		}
	}
	if len(changed) == 0 {
		return nil
	}
	type span struct{ from, to int } // half open, into ops
	var spans []span
	for _, c := range changed {
		from, to := max(0, c-diffContext), min(len(ops), c+diffContext+1)
		if n := len(spans); n > 0 && from <= spans[n-1].to {
			spans[n-1].to = max(spans[n-1].to, to)
			continue
		}
		spans = append(spans, span{from, to})
	}

	// The line numbers each op starts at.
	oldAt, newAt := make([]int, len(ops)+1), make([]int, len(ops)+1)
	o, n := 1, 1
	for i, p := range ops {
		oldAt[i], newAt[i] = o, n
		if p.kind != '+' {
			o++
		}
		if p.kind != '-' {
			n++
		}
	}
	oldAt[len(ops)], newAt[len(ops)] = o, n

	var out []string
	for _, s := range spans {
		var b strings.Builder
		oldLen, newLen := 0, 0
		for _, p := range ops[s.from:s.to] {
			if p.kind != '+' {
				oldLen++
			}
			if p.kind != '-' {
				newLen++
			}
		}
		oldStart, newStart := oldAt[s.from], newAt[s.from]
		// A side with no lines starts at the line before, as every unified diff has it.
		if oldLen == 0 {
			oldStart--
		}
		if newLen == 0 {
			newStart--
		}
		fmt.Fprintf(&b, "@@ -%d,%d +%d,%d @@\n", oldStart, oldLen, newStart, newLen)
		for _, p := range ops[s.from:s.to] {
			b.WriteByte(p.kind)
			b.WriteString(p.text)
			b.WriteByte('\n')
		}
		out = append(out, b.String())
	}
	return out
}
