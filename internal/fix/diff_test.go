package fix

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestADiffOfEqualTextsIsEmpty(t *testing.T) {
	if got := UnifiedDiff("a.go", "x\ny\n", "x\ny\n"); got != "" {
		t.Fatalf("diff = %q, want none", got)
	}
}

func TestADiffNamesTheLinesRemovedAndAddedWithContextAndPositions(t *testing.T) {
	old := "a\nb\nc\nd\ne\nf\ng\nh\n"
	new := "a\nb\nc\nD\ne\nf\ng\nh\n"
	got := UnifiedDiff("p/x.go", old, new)
	want := "--- a/p/x.go\n+++ b/p/x.go\n@@ -1,7 +1,7 @@\n a\n b\n c\n-d\n+D\n e\n f\n g\n"
	if got != want {
		t.Fatalf("diff:\n%s\nwant:\n%s", got, want)
	}
}

func TestAddedLinesAtTheEndAndAnEmptyOldFileAreShown(t *testing.T) {
	got := UnifiedDiff("x", "a\n", "a\nb\nc\n")
	if !strings.Contains(got, "@@ -1,1 +1,3 @@") || !strings.Contains(got, "+b\n+c\n") {
		t.Errorf("diff = %q", got)
	}
	got = UnifiedDiff("x", "", "new\n")
	if want := "--- a/x\n+++ b/x\n@@ -0,0 +1,1 @@\n+new\n"; got != want {
		t.Errorf("diff of a new file = %q, want %q", got, want)
	}
}

func TestChangesFarApartMakeTwoHunksAndChangesCloseTogetherMakeOne(t *testing.T) {
	var a, b []string
	for i := 0; i < 40; i++ {
		a = append(a, "line"+string(rune('A'+i%26))+string(rune('a'+i/26)))
	}
	b = append([]string(nil), a...)
	b[2], b[30] = "CHANGED1", "CHANGED2"
	far := UnifiedDiff("x", strings.Join(a, "\n")+"\n", strings.Join(b, "\n")+"\n")
	if n := strings.Count(far, "@@ -"); n != 2 {
		t.Errorf("far apart changes made %d hunks, want 2:\n%s", n, far)
	}
	b[30] = a[30]
	b[5] = "CHANGED3"
	near := UnifiedDiff("x", strings.Join(a, "\n")+"\n", strings.Join(b, "\n")+"\n")
	if n := strings.Count(near, "@@ -"); n != 1 {
		t.Errorf("close changes made %d hunks, want 1:\n%s", n, near)
	}
}

func TestADiffAppliesWithGitAndGivesTheNewText(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	old := "package p\n\nfunc A() int {\n\treturn 1\n}\n\nfunc B() int {\n\treturn 2\n}\n\nfunc C() int {\n\treturn 3\n}\n"
	new := "package p\n\nimport \"fmt\"\n\nfunc A() int {\n\treturn 10\n}\n\nfunc B() int {\n\treturn 2\n}\n\nfunc C() int {\n\tfmt.Println()\n\treturn 3\n}\n"
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "p.go"), []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "apply", "--whitespace=nowarn", "-")
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(UnifiedDiff("p.go", old, new))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git apply: %v\n%s", err, out)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "p.go"))
	if string(got) != new {
		t.Fatalf("applied diff gave:\n%s\nwant:\n%s", got, new)
	}
}

func TestARewriteTooLargeToPairUpIsShownAsEverythingRemovedAndAdded(t *testing.T) {
	// Every other line is shared, so pairing would keep half of them as context. Past the
	// size limit the middle is shown whole, which is longer and is still the same change.
	var a, b []string
	a = append(a, "first")
	b = append(b, "FIRST")
	for i := 0; i < 2100; i++ {
		keep := "keep" + string(rune('a'+i%26)) + string(rune('a'+i/26%26))
		a = append(a, keep, "old"+string(rune('a'+i%26)))
		b = append(b, keep, "new"+string(rune('a'+i%26)))
	}
	got := UnifiedDiff("x", strings.Join(a, "\n"), strings.Join(b, "\n"))
	if n := strings.Count(got, "\n keep"); n != 0 {
		t.Errorf("%d shared lines were paired as context in a rewrite over the size limit", n)
	}
	if strings.Count(got, "\n-") < 4200 || strings.Count(got, "\n+") < 4200 {
		t.Errorf("a large rewrite lost lines: %d removed, %d added", strings.Count(got, "\n-"), strings.Count(got, "\n+"))
	}
}

func TestASmallRewriteKeepsTheLinesItSharesAsContext(t *testing.T) {
	got := UnifiedDiff("x", "first\nkeep\nold\n", "FIRST\nkeep\nnew\n")
	if !strings.Contains(got, "\n keep\n") {
		t.Errorf("a shared line was not kept as context:\n%s", got)
	}
}

func TestAChangeOnlyToTheFinalNewlineIsShownAndSaysSo(t *testing.T) {
	got := UnifiedDiff("x", "a\nb\n", "a\nb")
	if got == "" {
		t.Fatal("removing the final newline produced no diff, so the critic would see nothing")
	}
	if !strings.Contains(got, "-b") || !strings.Contains(got, "+b\n\\ No newline at end of file") {
		t.Errorf("diff = %q, want the last line marked as having no newline", got)
	}
	back := UnifiedDiff("x", "a\nb", "a\nb\n")
	if !strings.Contains(back, "\\ No newline at end of file") {
		t.Errorf("adding the final newline: %q", back)
	}
}

func TestALineAddedAfterOneWithNoFinalNewlineIsNotShownAsKept(t *testing.T) {
	got := UnifiedDiff("x", "a\nb", "a\nb\nc\n")
	if strings.Contains(got, "\n b\n") {
		t.Errorf("the line without a newline was shown as kept: %q", got)
	}
	if !strings.Contains(got, "-b\n\\ No newline at end of file") || !strings.Contains(got, "+b\n+c") {
		t.Errorf("diff = %q", got)
	}
}

func TestADiffThatAddsTheFinalNewlineAppliesWithGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "p.go"), []byte("package p"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "apply", "--whitespace=nowarn", "-")
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(UnifiedDiff("p.go", "package p", "package p\n"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git apply: %v\n%s", err, out)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "p.go"))
	if string(got) != "package p\n" {
		t.Fatalf("applied = %q, want a final newline", got)
	}
}
