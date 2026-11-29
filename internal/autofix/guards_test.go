package autofix

import (
	"fmt"
	"strings"
	"testing"
)

func guardFor(t *testing.T, g Guards, before, after map[string]string) *Violation {
	t.Helper()
	return g.Check(before, after)
}

func TestAnEditToAGuardedPathIsRefusedWhateverItSays(t *testing.T) {
	for _, p := range []string{
		".github/workflows/ci.yml", ".github/CODEOWNERS", ".git/config", ".nitpick.yaml", ".nitpick/learnings/x.md",
		".env", "config/.env", ".env.production", "certs/server.pem", "deploy/tls.key", "home/id_rsa", "id_ed25519.pub",
		".npmrc", "go.sum", "web/package-lock.json", "yarn.lock", "sub/Cargo.lock",
	} {
		before := map[string]string{p: "old\n"}
		v := guardFor(t, DefaultGuards(), before, map[string]string{p: "new\n"})
		if v == nil || v.Guard != "denied" {
			t.Errorf("%s: %v, want the denied guard", p, v)
		}
	}
	for _, p := range []string{"main.go", "internal/auth/session.go", "docs/github.md", "src/envelope.ts", "keys.go", "README.md"} {
		before := map[string]string{p: "old\n"}
		if v := guardFor(t, DefaultGuards(), before, map[string]string{p: "new\n"}); v != nil {
			t.Errorf("%s was refused: %v", p, v)
		}
	}
}

func TestTheOperatorsDeniedPathsAddToTheBuiltInOnes(t *testing.T) {
	g := DefaultGuards()
	g.DeniedPaths = []string{"migrations", "internal/billing/*.go"}
	for p, want := range map[string]bool{"db/migrations/001.sql": true, "internal/billing/charge.go": true, "internal/billing/sub/x.go": false, "main.go": false} {
		v := guardFor(t, g, map[string]string{p: "a\n"}, map[string]string{p: "b\n"})
		if (v != nil) != want {
			t.Errorf("%s refused = %v, want %v", p, v != nil, want)
		}
	}
	if v := guardFor(t, g, map[string]string{".github/x": "a"}, map[string]string{".github/x": "b"}); v == nil {
		t.Error("an operator list removed a built-in denial")
	}
}

func TestAPathThatIsNotACleanRelativeOneIsRefused(t *testing.T) {
	for _, p := range []string{"../x.go", "a/../../x.go", "/etc/passwd", "a//b.go", "a/./b.go", `a\b.go`, "./x.go", "a/"} {
		before := map[string]string{p: "a\n"}
		if v := guardFor(t, DefaultGuards(), before, map[string]string{p: "b\n"}); v == nil {
			t.Errorf("%q was accepted", p)
		}
	}
}

func TestAnEditThatCreatesAFileIsRefusedUnlessAllowed(t *testing.T) {
	after := map[string]string{"new.go": "package x\n"}
	if v := guardFor(t, DefaultGuards(), map[string]string{}, after); v == nil || v.Guard != "create" {
		t.Errorf("creating a file: %v, want the create guard", v)
	}
	g := DefaultGuards()
	g.AllowCreate = true
	if v := guardFor(t, g, map[string]string{}, after); v != nil {
		t.Errorf("creating with AllowCreate: %v", v)
	}
}

func TestAnUnchangedFileIsNotAnEdit(t *testing.T) {
	g := DefaultGuards()
	g.MaxFiles = 1
	before := map[string]string{"a.go": "x\n", "b.go": "y\n", ".github/w.yml": "z\n"}
	after := map[string]string{"a.go": "X\n", "b.go": "y\n", ".github/w.yml": "z\n"}
	if v := guardFor(t, g, before, after); v != nil {
		t.Errorf("only a.go changed, but %v", v)
	}
	if v := guardFor(t, g, before, before); v != nil {
		t.Errorf("no change at all: %v", v)
	}
}

func TestTooManyFilesTooBigAFileOrTooManyChangedLinesIsRefused(t *testing.T) {
	g := Guards{MaxFiles: 2, MaxFileBytes: 100, MaxChangedLines: 6}
	three := map[string]string{"a.go": "1\n", "b.go": "1\n", "c.go": "1\n"}
	changed := map[string]string{"a.go": "2\n", "b.go": "2\n", "c.go": "2\n"}
	if v := guardFor(t, g, three, changed); v == nil || v.Guard != "files" {
		t.Errorf("three files: %v", v)
	}
	if v := guardFor(t, g, map[string]string{"a.go": "1\n"}, map[string]string{"a.go": strings.Repeat("x", 101)}); v == nil || v.Guard != "size" {
		t.Errorf("a 101 byte file: %v", v)
	}
	many := func(n int) string {
		var b strings.Builder
		for i := 0; i < n; i++ {
			fmt.Fprintf(&b, "line %d\n", i)
		}
		return b.String()
	}
	g = Guards{MaxChangedLines: 6}
	if v := guardFor(t, g, map[string]string{"a.go": many(50)}, map[string]string{"a.go": strings.Replace(many(50), "line 7\n", "changed 7\n", 1)}); v != nil {
		t.Errorf("one line changed (2 in the diff): %v", v)
	}
	if v := guardFor(t, g, map[string]string{"a.go": many(50)}, map[string]string{"a.go": many(50) + many(10)}); v == nil || v.Guard != "lines" {
		t.Errorf("ten added lines past a limit of six: %v", v)
	}
	// The limit counts the whole proposal, not each file.
	two := map[string]string{"a.go": many(10), "b.go": many(10)}
	edited := map[string]string{"a.go": strings.Replace(many(10), "line 1\n", "x\n", 1) + "extra\n", "b.go": strings.Replace(many(10), "line 2\n", "y\n", 1) + "more\n"}
	if v := guardFor(t, Guards{MaxChangedLines: 5}, two, edited); v == nil || v.Guard != "lines" {
		t.Errorf("two files of three changed lines each, past a total of five: %v", v)
	}
}

func TestTheChangedLineCountIsTheRealEditDistance(t *testing.T) {
	for name, tc := range map[string]struct {
		a, b string
		want int
	}{
		"same":            {"a\nb\n", "a\nb\n", 0},
		"one replaced":    {"a\nb\nc\n", "a\nX\nc\n", 2},
		"one added":       {"a\nc\n", "a\nb\nc\n", 1},
		"one removed":     {"a\nb\nc\n", "a\nc\n", 1},
		"reordered":       {"a\nb\n", "b\na\n", 2},
		"all new":         {"a\nb\n", "x\ny\nz\n", 5},
		"empty to some":   {"", "a\nb\n", 2},
		"some to empty":   {"a\nb\n", "", 2},
		"a newline added": {"a\nb", "a\nb\n", 2},
	} {
		got, over := changedLines(tc.a, tc.b, 0)
		if got != tc.want || over {
			t.Errorf("%s: %d (over %v), want %d", name, got, over, tc.want)
		}
	}
	if _, over := changedLines(strings.Repeat("a\n", 1000), strings.Repeat("b\n", 1000), 10); !over {
		t.Error("a rewrite of a thousand lines was not stopped at a budget of ten")
	}
}

func TestAnEditThatAddsACredentialIsRefusedAndOneThatKeepsAnExistingOneIsNot(t *testing.T) {
	secret := `password = "Zq8!vN2$kT9#mR4@xL7&pW3^"` + "\n"
	before := map[string]string{"cfg.go": "x := 1\n"}
	after := map[string]string{"cfg.go": "x := 1\n" + secret}
	if v := guardFor(t, DefaultGuards(), before, after); v == nil || v.Guard != "secret" {
		t.Errorf("an added credential: %v", v)
	}
	// A credential that was already there and is left alone is not this edit's to refuse.
	had := map[string]string{"cfg.go": secret + "x := 1\n"}
	if v := guardFor(t, DefaultGuards(), had, map[string]string{"cfg.go": secret + "x := 2\n"}); v != nil {
		t.Errorf("an existing credential left in place: %v", v)
	}
	// A credential-looking string moved to another line is added again.
	if v := guardFor(t, DefaultGuards(), had, map[string]string{"cfg.go": "x := 1\n" + secret + secret}); v == nil {
		t.Error("a second copy of a credential was accepted")
	}
}

func TestContentThatIsNotTextIsRefused(t *testing.T) {
	before := map[string]string{"a.go": "x\n"}
	for name, after := range map[string]string{"nul": "a\x00b\n", "invalid utf-8": "a\xff\xfe\n"} {
		if v := guardFor(t, DefaultGuards(), before, map[string]string{"a.go": after}); v == nil || v.Guard != "content" {
			t.Errorf("%s: %v", name, v)
		}
	}
}
