package review

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/vcs"
)

func TestRepoToolsReadRejectsDotDotAndUntrackedEnvAndOversizedFiles(t *testing.T) {
	provider := &lookupProvider{}
	remote := newRepoTools("", provider, vcs.Ref{})
	if got := remote.read(t.Context(), "..", 1, 1); got != "no such file: .." || provider.calls.Load() != 0 {
		t.Fatalf("parent path reached provider: read = %q, calls = %d", got, provider.calls.Load())
	}

	root := gitRepo(t, map[string]string{".env.example": "EXAMPLE=1\n", "sub/file.txt": "example\n"})
	for name, body := range map[string]string{".env": "PLACEHOLDER=1\n", "large.txt": strings.Repeat("x", toolReadBytes+10)} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	tools := newRepoTools(root, nil, vcs.Ref{Head: vcs.Worktree})
	for _, name := range []string{"..", "sub/../..", ".env", "sub"} {
		if got := tools.read(t.Context(), name, 1, 1); !strings.HasPrefix(got, "no such file: ") {
			t.Errorf("read(%q) = %q, want refusal", name, got)
		}
	}
	if got := tools.read(t.Context(), ".env.example", 1, 1); !strings.Contains(got, "EXAMPLE=1") {
		t.Errorf("tracked credential example was refused: %q", got)
	}
	if got := tools.read(t.Context(), "large.txt", 1, 1); !strings.Contains(got, "over the") {
		t.Errorf("oversized read did not report the limit: %q", got)
	}
	data, err := tools.loadFile(t.Context(), "large.txt")
	if err != nil || len(data) != toolReadBytes+1 {
		t.Fatalf("loaded %d bytes, err = %v; want limit plus one byte", len(data), err)
	}
}

func TestRepoToolsListDirHidesSymlinksToPrivateTargets(t *testing.T) {
	root := gitRepo(t, map[string]string{".gitignore": "ignored.txt\n", "public.txt": "example\n"})
	if err := os.WriteFile(filepath.Join(root, "ignored.txt"), []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"config-link": ".git/config", "ignored-link": "ignored.txt", "public-link": "public.txt"} {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	tools := newRepoTools(root, nil, vcs.Ref{Head: vcs.Worktree})
	got := tools.listFiles(t.Context(), ".")
	if !strings.Contains(got, "public-link") || strings.Contains(got, "config-link") || strings.Contains(got, "ignored-link") {
		t.Fatalf("listing did not retain only the public link: %q", got)
	}
}
