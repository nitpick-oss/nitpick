package config

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/vcs"
)

// The two files name different models, so a review that read the wrong one is visible. The
// fixtures in policy_test.go give both the same model, which cannot tell them apart.
const (
	acceptedModels = "models:\n  default: {provider: openai, model: accepted-model}\n"
	changedModels  = "models:\n  default: {provider: openrouter, model: changed-model}\n"
)

func modelOf(cfg *Config) string { return cfg.Models.Default.Provider + "/" + cfg.Models.Default.Model }

// The residual risk the trust model once described was a change choosing the model that reads
// it. Policy is read from the base revision, so the change's own choice must not be in force.
func TestAChangeThatEditsTheConfigIsReviewedUnderTheBaseRevisionsModel(t *testing.T) {
	root, cfg := loadAt(t, FileName, changedModels)

	got, err := ResolvePolicy(context.Background(), cfg, PolicyRequest{
		RepoRoot: root, Changed: []string{FileName}, BaseRev: "3f2a1b", ReadBase: staticBase(acceptedModels),
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := "openai/accepted-model"; modelOf(got) != want {
		t.Fatalf("reviewed by %s, want the base revision's %s", modelOf(got), want)
	}
	if got.Policy.Origin != OriginBase {
		t.Errorf("origin = %q, want %q", got.Policy.Origin, OriginBase)
	}
}

// Rule 10: where no base revision can be had the change's model is still not in force. The
// environment is what supplies one, and that is the only way a defaults review can run.
func TestWithNoBaseRevisionTheModelComesFromTheEnvironmentAndNotFromTheChange(t *testing.T) {
	t.Setenv(EnvProvider, "anthropic")
	t.Setenv(EnvModel, "operator-model")
	root, cfg := loadAt(t, FileName, changedModels)

	for name, req := range map[string]PolicyRequest{
		"a forge that cannot name a base": {RepoRoot: root, Changed: []string{FileName}, BaseUnavailable: vcs.ErrNoBaseRevision},
		"a base that cannot be read": {
			RepoRoot: root, Changed: []string{FileName}, BaseRev: "3f2a1b",
			ReadBase: func(context.Context, string) ([]byte, error) { return nil, io.ErrUnexpectedEOF },
		},
		"a base the change adds the file to": {
			RepoRoot: root, Changed: []string{FileName}, BaseRev: "3f2a1b",
			ReadBase: func(context.Context, string) ([]byte, error) { return nil, vcs.ErrNotFound },
		},
	} {
		got, err := ResolvePolicy(context.Background(), cfg, req)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got.Policy.Origin != OriginDefaults {
			t.Errorf("%s: origin = %q, want %q", name, got.Policy.Origin, OriginDefaults)
		}
		if want := "anthropic/operator-model"; modelOf(got) != want {
			t.Errorf("%s: reviewed by %s, want the environment's %s", name, modelOf(got), want)
		}
	}
}

// A change that leaves the config alone is reviewed under the checkout's copy, which is the
// accepted one, so this is the control for the tests above: the checkout's model does apply here.
func TestAChangeThatLeavesTheConfigAloneIsReviewedUnderTheCheckoutsModel(t *testing.T) {
	root, cfg := loadAt(t, FileName, acceptedModels)

	got, err := ResolvePolicy(context.Background(), cfg, PolicyRequest{RepoRoot: root, Changed: []string{"src/app.go"}})
	if err != nil {
		t.Fatal(err)
	}
	if modelOf(got) != "openai/accepted-model" || got.Policy.Origin != OriginCheckout {
		t.Fatalf("reviewed by %s under %q", modelOf(got), got.Policy.Origin)
	}
}

// A run on a developer's own machine goes through the same resolution when the diff edits the
// config: the Local provider names a base revision, so the edit in the working tree is set aside.
func TestALocalRunThatEditsTheConfigIsReviewedUnderTheCommittedModel(t *testing.T) {
	root := t.TempDir()
	practiceGit(t, root, "init", "-q")
	path := filepath.Join(root, FileName)
	if err := os.WriteFile(path, []byte(acceptedModels), 0o600); err != nil {
		t.Fatal(err)
	}
	practiceGit(t, root, "add", ".")
	practiceGit(t, root, "commit", "-qm", "chore: config")
	if err := os.WriteFile(path, []byte(changedModels), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	got, modified, err := (&BasePolicy{RepoRoot: root, Loaded: cfg, Provider: vcs.NewLocal(root, io.Discard)}).
		ResolvePolicy(context.Background(), vcs.Ref{Head: vcs.Worktree}, nil, []string{FileName})
	if err != nil || !modified {
		t.Fatalf("modified %v, err %v", modified, err)
	}
	if want := "openai/accepted-model"; modelOf(got) != want || got.Policy.Origin != OriginBase {
		t.Fatalf("reviewed by %s under %q, want %s under the base revision", modelOf(got), got.Policy.Origin, want)
	}
}

// Rule 10: a local run that does not touch the config is not substituted, and reads the file as
// it is on disk, uncommitted edits to other files included.
func TestALocalRunThatLeavesTheConfigAloneReadsTheCheckoutAsWritten(t *testing.T) {
	root, cfg := loadAt(t, FileName, acceptedModels)
	practiceGit(t, root, "init", "-q")

	got, modified, err := (&BasePolicy{RepoRoot: root, Loaded: cfg, Provider: vcs.NewLocal(root, io.Discard)}).
		ResolvePolicy(context.Background(), vcs.Ref{Head: vcs.Worktree}, nil, []string{"src/app.go"})
	if err != nil || modified || got != nil {
		t.Fatalf("modified %v, cfg %v, err %v: a change that leaves the config alone needs no substitution", modified, got, err)
	}
}

// The engineering profile reads the config at -base, or at HEAD when none is given, whatever the
// diff holds, so a working-tree edit is never what reviews. docs/trust-model.md says to pass -base
// on a runner, where HEAD is the pull request's own merge commit.
func TestTheEngineeringProfileReadsTheConfigAtTheBaseAndAtHEADWhenNoneIsGiven(t *testing.T) {
	root := t.TempDir()
	practiceGit(t, root, "init", "-q")
	path := filepath.Join(root, FileName)
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(acceptedModels)
	practiceGit(t, root, "add", ".")
	practiceGit(t, root, "commit", "-qm", "chore: accepted")
	accepted := practiceGit(t, root, "rev-parse", "HEAD")
	write(changedModels)
	practiceGit(t, root, "commit", "-qam", "chore: changed")
	write("models:\n  default: {provider: openai, model: uncommitted-model}\n")

	for name, tc := range map[string]struct{ base, want string }{
		"no base reads HEAD, which is the change's own commit": {"", "openrouter/changed-model"},
		"a base reads that revision":                           {accepted, "openai/accepted-model"},
	} {
		got, err := LoadPracticeModels(context.Background(), root, "", tc.base)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if modelOf(got) != tc.want {
			t.Errorf("%s: reviewed by %s, want %s", name, modelOf(got), tc.want)
		}
	}
}
