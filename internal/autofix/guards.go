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
		if s := addedSecret(old, content, isTestPath(p)); s != "" {
			return &Violation{Guard: "secret", Path: p, Why: "the edit adds a line that looks like a credential"}
		}
		if existed && strings.HasSuffix(p, ".go") {
			if why, bad := unformattedGo(old, content); bad {
				return &Violation{Guard: "format", Path: p, Why: why}
			}
		}
	}
	return nil
}

// CheckTestEdits is the rule for what the implementer may do to a test file: add to it,
// and never change or remove what is there. A fix that weakens a test to make it pass has
// fixed nothing. before is the files as they stood before the implementer, after as it
// left them. With additions off, any change to a test file is refused.
//
// It looks at the implementer's change only. A finding's own suggestion may edit a test
// line, since a person wrote it as the fix.
func (g Guards) CheckTestEdits(before, after map[string]string, additions bool) *Violation {
	var changed []string
	for p, content := range after {
		if old, ok := before[p]; ok && old != content && isTestPath(p) {
			changed = append(changed, p)
		}
	}
	sort.Strings(changed)
	for _, p := range changed {
		if !additions {
			return &Violation{Guard: "tests", Path: p, Why: "the change edits a test file, which this pass may not do"}
		}
		if !onlyAdditions(before[p], after[p]) {
			return &Violation{Guard: "tests", Path: p, Why: "the change alters or removes a line of a test file other than its imports. It may only add to one"}
		}
	}
	return nil
}

// isTestPath reports whether a path is a test file by the conventions of the common
// languages: a name with _test, test_, .test. or .spec., or a directory named for tests.
func isTestPath(p string) bool {
	lp := strings.ToLower(p)
	base := path.Base(lp)
	switch {
	case strings.Contains(base, "_test."), strings.HasPrefix(base, "test_"),
		strings.Contains(base, ".test."), strings.Contains(base, ".spec."), strings.Contains(base, "_spec."),
		strings.HasSuffix(strings.TrimSuffix(base, path.Ext(base)), "test") && strings.HasSuffix(base, ".java"),
		strings.HasSuffix(strings.TrimSuffix(base, path.Ext(base)), "tests") && strings.HasSuffix(base, ".cs"):
		return true
	}
	for _, part := range strings.Split(path.Dir(lp), "/") {
		switch part {
		case "test", "tests", "__tests__", "spec", "specs":
			return true
		}
	}
	return false
}

// onlyAdditions reports whether every significant line of old is still in new, in the same
// order, so that the change only inserts lines. Import lines are not significant: a test
// that needs a new import has to rewrite the import list, and every language keeps it at
// the top of the file. What counts is that no assertion, call or test is changed or removed.
func onlyAdditions(old, new string) bool {
	o, n := significant(old), significant(new)
	i := 0
	for _, line := range n {
		if i < len(o) && line == o[i] {
			i++
		}
	}
	return i == len(o)
}

// isImport reports whether a trimmed line brings a name into scope from elsewhere.
func isImport(t string) bool {
	for _, prefix := range []string{"import ", "import(", "import\t", "from ", "use "} {
		if strings.HasPrefix(t, prefix) {
			return true
		}
	}
	return strings.Contains(t, "require(")
}

// significant is the lines of text that a change must not touch: not blank and not an
// import. A line keeps its indentation, since in some languages that is meaning.
func significant(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimRight(line, " \t\r")
		t := strings.TrimSpace(line)
		if t == "" || isImport(t) {
			continue
		}
		out = append(out, line)
	}
	return out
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

// longIdentifier is a run of 32 or more letters, digits and underscores that starts with a
// letter or an underscore: how a language writes a name.
var longIdentifier = regexp.MustCompile(`\b[A-Za-z_][A-Za-z0-9_]{31,}\b`)

// nameLike reports whether a long token reads as words run together and not as a random
// string: at most 30% of its letters are capitals (a random mixed-case string has about half)
// and at most 10% of it is digits. Test names that say what they pin, as this repository asks,
// are this long and this shaped, with underscores between the parts as often as not.
func nameLike(tok string) bool {
	upper, letters, digits := 0, 0, 0
	for _, r := range tok {
		switch {
		case r >= 'A' && r <= 'Z':
			upper++
			letters++
		case r >= 'a' && r <= 'z':
			letters++
		case r >= '0' && r <= '9':
			digits++
		}
	}
	return letters > 0 && upper*10 <= letters*3 && digits*10 <= len(tok)
}

// withoutIdentifiers hides the long names of a line from the credential check.
func withoutIdentifiers(line string) string {
	return longIdentifier.ReplaceAllStringFunc(line, func(t string) string {
		if nameLike(t) {
			return "x"
		}
		return t
	})
}

// assignedCall matches a name given the result of a call, such as
// `secret := filepath.Join(root, ...)`, and captures the name. The credential check reads
// `secret` and the text after it as a label and a value, but the text is code: a path
// traversal test names its fixture this way. Only the name is hidden, so a key written inside
// the call is still matched by its own shape.
var assignedCall = regexp.MustCompile(`^(\s*)[A-Za-z_][A-Za-z0-9_]*(\s*:?=\s*[A-Za-z_][A-Za-z0-9_.]*\()`)

// addedSecret returns a line that is in new, looks like a credential, and is not in old.
// In a test file a long CamelCase identifier is a test name and not a credential, and a
// regression test is exactly what an implementer is asked to add.
func addedSecret(old, new string, testFile bool) string {
	had := map[string]int{}
	for _, l := range splitKeep(old) {
		had[l]++
	}
	for _, l := range splitKeep(new) {
		if had[l] > 0 {
			had[l]--
			continue
		}
		probe := l
		if testFile {
			probe = assignedCall.ReplaceAllString(withoutIdentifiers(l), "${1}x$2")
		}
		if redact.Secrets(probe) != probe || pemHeader.MatchString(l) {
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
