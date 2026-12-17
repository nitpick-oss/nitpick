package review

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	llms "github.com/nocturnium/llm-go-sdk/v6"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

func TestRepoToolsListFilesListsTrackedEntriesAndOmitsGitIgnoredAndEscapingSymlinks(t *testing.T) {
	root := gitRepo(t, map[string]string{
		".gitignore":     ".env\nsecret.key\n",
		"README.md":      "hi\n",
		"pkg/handler.go": "package pkg\n",
		"pkg/util.go":    "package pkg\n",
	})
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte("SECRET=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "leak.txt"), []byte("nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}

	tools := newRepoTools(root, nil, vcs.Ref{})
	gotRoot := tools.listFiles(context.Background(), "")
	lines := strings.Split(gotRoot, "\n")
	for _, want := range []string{"README.md", "pkg/"} {
		if !slices.Contains(lines, want) {
			t.Errorf("root listing = %v, want %q", lines, want)
		}
	}
	for _, forbid := range []string{".git", ".git/", ".env", "secret.key", "escape", "escape/"} {
		if slices.Contains(lines, forbid) {
			t.Errorf("root listing leaked %q: %v", forbid, lines)
		}
	}

	gotPkg := tools.listFiles(context.Background(), "pkg")
	if !strings.Contains(gotPkg, "pkg/handler.go") || !strings.Contains(gotPkg, "pkg/util.go") {
		t.Errorf("pkg listing = %q, want pkg/handler.go and pkg/util.go", gotPkg)
	}

	for _, bad := range []string{"../", "..", "/etc", ".git", "escape"} {
		got := tools.listFiles(context.Background(), bad)
		if !strings.HasPrefix(got, "no such directory:") {
			t.Errorf("listFiles(%q) = %q, want refusal", bad, got)
		}
	}
}

func TestRepoToolsListFilesReadsPinnedCommitTreeNotDirtyWorkingTree(t *testing.T) {
	root := gitRepo(t, map[string]string{
		"a.go":       "package a\n",
		"sub/one.go": "package sub\n",
	})
	gitRun := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	gitRun("config", "user.email", "test@example.com")
	gitRun("config", "user.name", "Test")
	gitRun("add", "-A")
	gitRun("commit", "-m", "initial")
	head := gitRun("rev-parse", "HEAD")

	// Create an untracked file in the working tree that is not in the pinned commit.
	if err := os.WriteFile(filepath.Join(root, "untracked.go"), []byte("package a\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	tools := newRepoTools(root, nil, vcs.Ref{Head: head})
	got := tools.listFiles(context.Background(), ".")
	if !strings.Contains(got, "a.go") || !strings.Contains(got, "sub/") {
		t.Errorf("pinned root listing = %q, want a.go and sub/", got)
	}
	if strings.Contains(got, "untracked.go") {
		t.Errorf("pinned root listing leaked working-tree untracked.go:\n%s", got)
	}
	gotSub := tools.listFiles(context.Background(), "sub")
	if !strings.Contains(gotSub, "sub/one.go") {
		t.Errorf("pinned sub listing = %q, want sub/one.go", gotSub)
	}
}

func TestVerifyOneDispatchesListFilesAndLookupTurnBatchesIt(t *testing.T) {
	root := gitRepo(t, map[string]string{
		"pkg/handler.go": "package pkg\n",
	})
	tools := newRepoTools(root, nil, vcs.Ref{})
	calls := []llms.ToolCall{
		{ID: "c1", Function: &llms.FunctionCall{Name: "list_files", Arguments: `{"path":"pkg"}`}},
		{ID: "c2", Function: &llms.FunctionCall{Name: "read_file", Arguments: `{"path":"pkg/handler.go","start_line":1,"end_line":5}`}},
	}
	answers := lookupTurn(context.Background(), tools, calls, 4)
	if len(answers) != 2 {
		t.Fatalf("lookupTurn returned %d answers, want 2 (list_files must not break the batch)", len(answers))
	}
	if !strings.Contains(answers[0], "pkg/handler.go") {
		t.Errorf("lookupTurn list_files answer = %q, want pkg/handler.go", answers[0])
	}

	checker := &toolLLM{script: map[string][]llms.Response{
		"Ignored error from http.Get": {
			{ToolCalls: []llms.ToolCall{{ID: "l1", Function: &llms.FunctionCall{Name: "list_files", Arguments: `{"path":"pkg"}`}}}},
			verdict("confirmed", "checked directory listing"),
		},
	}}
	e, _ := verifyEngine(t, checker, config.VerifyConfirmed)
	got := e.verifyOne(context.Background(), "system", tools, twoFindings()[0], nil)
	if got.verdict != verdictConfirmed {
		t.Fatalf("verdict = %q, want confirmed", got.verdict)
	}
	if len(checker.tools) == 0 || strings.Contains(checker.tools[0], "unknown tool") {
		t.Fatalf("checker tool response = %v, want directory listing rather than unknown tool", checker.tools)
	}
	if !strings.Contains(checker.tools[0], "pkg/handler.go") {
		t.Errorf("checker tool response = %q, want pkg/handler.go", checker.tools[0])
	}
}
