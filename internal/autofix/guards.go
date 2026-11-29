package autofix

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/nitpick-oss/nitpick/internal/redact"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

// Guards decide whether a set of edits may be written. They are checked here and again
// at the write, and a violation is a refusal that says what and why.
type Guards struct {
	// DeniedPaths are globs, matched against the whole path and each directory prefix,
	// that no edit may touch. The built-in list is always added.
	DeniedPaths []string
	// MaxFiles bounds how many files one proposal changes.
	MaxFiles int
	// MaxFileBytes bounds the size of any file written.
	MaxFileBytes int
	// MaxChangedLines bounds the lines added and removed across the whole proposal.
	MaxChangedLines int
	// AllowCreate permits a path that did not exist. Off by default: a fix edits the
	// code a finding is about and does not add files.
	AllowCreate bool
}

// DefaultGuards are the limits a proposal gets unless the operator sets others.
func DefaultGuards() Guards {
	return Guards{MaxFiles: 10, MaxFileBytes: 1 << 20, MaxChangedLines: 400}
}

// Violation says which guard refused and why.
type Violation struct {
	Guard string
	Path  string
	Why   string
}

// Error names the guard, the path if one is involved, and why the change was refused.
func (v *Violation) Error() string {
	if v.Path != "" {
		return fmt.Sprintf("%s: %s: %s", v.Guard, v.Path, v.Why)
	}
	return fmt.Sprintf("%s: %s", v.Guard, v.Why)
}

// Check returns nil when after may be written over before, and the first violation
// otherwise. before holds the files as they are, after the files as changed; a path in
// after that is unchanged is not an edit.
func (g Guards) Check(before, after map[string]string) *Violation {
	var changed []string
	for p, content := range after {
		if old, ok := before[p]; ok && old == content {
			continue
		}
		changed = append(changed, p)
	}
	sort.Strings(changed)
	if len(changed) == 0 {
		return nil
	}
	if g.MaxFiles > 0 && len(changed) > g.MaxFiles {
		return &Violation{Guard: "files", Why: fmt.Sprintf("%d files changed, at most %d may", len(changed), g.MaxFiles)}
	}
	total := 0
	for _, p := range changed {
		if v := g.checkPath(p); v != nil {
			return v
		}
		old, existed := before[p]
		if !existed && !g.AllowCreate {
			return &Violation{Guard: "create", Path: p, Why: "the edit creates a file"}
		}
		content := after[p]
		switch {
		case !utf8.ValidString(content):
			return &Violation{Guard: "content", Path: p, Why: "the new content is not valid UTF-8"}
		case strings.ContainsRune(content, 0):
			return &Violation{Guard: "content", Path: p, Why: "the new content holds a NUL byte"}
		case g.MaxFileBytes > 0 && len(content) > g.MaxFileBytes:
			return &Violation{Guard: "size", Path: p, Why: fmt.Sprintf("the new file is %d bytes, at most %d may be written", len(content), g.MaxFileBytes)}
		}
		budget := 0
		if g.MaxChangedLines > 0 {
			budget = g.MaxChangedLines - total + 1
		}
		n, over := changedLines(old, content, budget)
		total += n
		if over || (g.MaxChangedLines > 0 && total > g.MaxChangedLines) {
			return &Violation{Guard: "lines", Path: p, Why: fmt.Sprintf("more than %d changed lines in all", g.MaxChangedLines)}
		}
		if s := addedSecret(old, content); s != "" {
			return &Violation{Guard: "secret", Path: p, Why: "the edit adds a line that looks like a credential"}
		}
	}
	return nil
}

func (g Guards) checkPath(p string) *Violation {
	clean := path.Clean(p)
	switch {
	case clean != p || p == "." || strings.HasPrefix(p, "/") || strings.Contains(p, "\\"):
		return &Violation{Guard: "path", Path: p, Why: "not a clean repository-relative path"}
	case strings.ContainsAny(p, "`") || hasControl(p):
		// A path is printed in a pull request body, where a backtick or a newline in it
		// would end the code span it sits in.
		return &Violation{Guard: "path", Path: p, Why: "holds a backtick or a control character"}
	case p == ".." || strings.HasPrefix(p, "../") || strings.Contains(p, "/../"):
		return &Violation{Guard: "path", Path: p, Why: "leaves the repository"}
	}
	if vcs.DeniedPathBy(p, g.DeniedPaths) {
		return &Violation{Guard: "denied", Path: p, Why: "an automatic fix may not change this path"}
	}
	return nil
}

// changedLines counts the lines added and removed going from old to new, by the
// shortest edit script. It gives up past budget (when budget is positive) and says so,
// so a huge rewrite is refused without being diffed to the end.
func changedLines(old, new string, budget int) (int, bool) {
	a, b := splitKeep(old), splitKeep(new)
	n, m := len(a), len(b)
	max := n + m
	if budget > 0 && budget < max {
		max = budget
	}
	// Myers' O(ND) algorithm. v[k] is the furthest x reached on diagonal k.
	v := make([]int, 2*max+3)
	off := max + 1
	for d := 0; d <= max; d++ {
		for k := -d; k <= d; k += 2 {
			var x int
			if k == -d || (k != d && v[off+k-1] < v[off+k+1]) {
				x = v[off+k+1]
			} else {
				x = v[off+k-1] + 1
			}
			y := x - k
			for x < n && y < m && a[x] == b[y] {
				x++
				y++
			}
			v[off+k] = x
			if x >= n && y >= m {
				return d, false
			}
		}
	}
	return max, budget > 0
}

var pemHeader = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`)

// addedSecret returns a line that is in new, looks like a credential, and is not in old.
func addedSecret(old, new string) string {
	had := map[string]int{}
	for _, l := range splitKeep(old) {
		had[l]++
	}
	for _, l := range splitKeep(new) {
		if had[l] > 0 {
			had[l]--
			continue
		}
		if redact.Secrets(l) != l || pemHeader.MatchString(l) {
			return l
		}
	}
	return ""
}

func hasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}
