// Command autofixbench runs nitpick's auto-fix on one benchmark case and writes what it
// would propose as a unified diff. It uses the same Run, guards and policy as
// `nitpick autofix`. Only the forge is replaced: files are read from the case's
// repository and the check is `go test -race` in a scratch copy.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/nitpick-oss/nitpick/internal/autofix"
	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/fix"
	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

type finding struct {
	Path     string `json:"path"`
	Line     int    `json:"line"`
	Severity string `json:"severity"`
	Class    string `json:"class"`
	Title    string `json:"title"`
	Body     string `json:"body"`
}

func main() {
	caseDir := flag.String("case", "", "the case directory")
	out := flag.String("out", "", "where to write patch.diff and report.txt")
	model := flag.String("model", "deepseek/deepseek-v4.1-flash", "OpenRouter model id")
	attempts := flag.Int("attempts", 3, "retries with check output fed back")
	agentic := flag.Bool("agentic", false, "send a finding through a reviewer, an implementer and a critic in place of the fix model")
	reviewerModel := flag.String("reviewer-model", "", "OpenRouter model id for the reviewer (default: -model)")
	criticModel := flag.String("critic-model", "", "OpenRouter model id for the critic (default: -model)")
	rounds := flag.Int("rounds", 0, "rounds of implementer and critic (default: the product default)")
	ablate := flag.String("ablate", "", "run the pipeline without a role, for an ablation: noreviewer or nocritic")
	trace := flag.Bool("trace", false, "print each implementer change and each check result to stderr")
	minSev := flag.String("min-severity", "", "lowest severity to fix (default: the product default)")
	flag.Parse()
	if *caseDir == "" || *out == "" {
		fmt.Fprintln(os.Stderr, "need -case and -out")
		os.Exit(2)
	}
	if err := run(context.Background(), *caseDir, *out, runOptions{model: *model, reviewer: *reviewerModel, critic: *criticModel, attempts: *attempts, minSev: *minSev, agentic: *agentic, rounds: *rounds, trace: *trace, ablate: *ablate}); err != nil {
		fmt.Fprintln(os.Stderr, "autofixbench:", err)
		os.Exit(1)
	}
}

type runOptions struct {
	model, reviewer, critic string
	attempts, rounds        int
	minSev                  string
	agentic, trace          bool
	ablate                  string
}

func run(ctx context.Context, caseDir, out string, o runOptions) error {
	model, attempts, minSev, agentic := o.model, o.attempts, o.minSev, o.agentic
	var f finding
	raw, err := os.ReadFile(filepath.Join(caseDir, "finding.json"))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		return err
	}
	repo := filepath.Join(caseDir, "repo")
	client, err := llm.BuildContext(ctx, config.ModelSpec{Provider: "openrouter", Model: model, APIKeyEnv: "OPENROUTER_API_KEY"})
	if err != nil {
		return err
	}
	comment := autofix.Comment{
		Path: f.Path, Line: f.Line, Fingerprint: "bench-" + filepath.Base(caseDir),
		Class: f.Class, Severity: f.Severity, Body: f.Title + "\n\n" + f.Body,
	}
	pol := autofix.Policy{UseModel: true, MaxAttempts: attempts, MinSeverity: minSev, Agentic: agentic, MaxRounds: o.rounds, AddTests: true}
	cands, skipped := pol.Select([]autofix.Comment{comment})

	deps := autofix.Deps{
		Guards: autofix.DefaultGuards(),
		Read: func(_ context.Context, p string) (string, error) {
			b, err := os.ReadFile(filepath.Join(repo, p))
			return string(b), err
		},
		Model: func(ctx context.Context, r fix.Request) (fix.Result, error) {
			return fix.Apply(ctx, client, r)
		},
		Verify: func(ctx context.Context, edits map[string]string) (autofix.Verdict, error) {
			tmp, err := scratch(repo, edits)
			if err != nil {
				return autofix.Verdict{}, err
			}
			defer func() { _ = os.RemoveAll(filepath.Dir(tmp)) }()
			cmd := exec.CommandContext(ctx, "go", "test", "-race", "-count=1", "./...")
			cmd.Dir = tmp
			b, err := cmd.CombinedOutput()
			text := string(b)
			if o.trace {
				fmt.Fprintf(os.Stderr, "--- checks passed=%v\n%s\n", err == nil, text)
			}
			if len(text) > 4000 {
				text = text[len(text)-4000:]
			}
			return autofix.Verdict{Ran: true, Passed: err == nil, Detail: text}, nil
		},
	}
	if agentic {
		build := func(id string) (*llm.Client, error) {
			if id == "" {
				return client, nil
			}
			return llm.BuildContext(ctx, config.ModelSpec{Provider: "openrouter", Model: id, APIKeyEnv: "OPENROUTER_API_KEY"})
		}
		reviewer, err := build(o.reviewer)
		if err != nil {
			return err
		}
		critic, err := build(o.critic)
		if err != nil {
			return err
		}
		lim := fix.AgentLimits{Deny: func(p string) bool { return vcs.DeniedPathBy(p, nil) }}
		repoView := dirRepo{root: repo}
		deps.Roles = &autofix.Roles{
			Review: func(ctx context.Context, r fix.Request) (fix.Diagnosis, error) {
				return fix.Diagnose(ctx, reviewer, repoView, r, lim)
			},
			Implement: func(ctx context.Context, r fix.Request) (fix.Result, error) {
				res, err := fix.Implement(ctx, client, repoView, r, lim)
				if o.trace {
					fmt.Fprintf(os.Stderr, "--- implementer (feedback %q)\n", r.Feedback)
					for p, c := range res.Edits {
						fmt.Fprintf(os.Stderr, "%s", fix.UnifiedDiff(p, res.Seen[p], c))
					}
					fmt.Fprintf(os.Stderr, "declined: %v err: %v\n", res.Declined, err)
				}
				return res, err
			},
			Critic: func(ctx context.Context, cr fix.CritiqueRequest) (fix.Critique, error) {
				return fix.Critic(ctx, critic, repoView, cr, lim)
			},
		}
		switch o.ablate {
		case "", "noreviewer", "nocritic":
		default:
			return fmt.Errorf("unknown -ablate %q", o.ablate)
		}
		if o.ablate == "nocritic" {
			deps.Roles.Critic = func(context.Context, fix.CritiqueRequest) (fix.Critique, error) {
				return fix.Critique{Verdict: "accept", Reason: "ablation: no critic"}, nil
			}
		}
		if o.ablate == "noreviewer" {
			deps.Roles.Review = func(_ context.Context, r fix.Request) (fix.Diagnosis, error) {
				var d fix.Diagnosis
				for i := range r.Findings {
					d.Judgements = append(d.Judgements, fix.Judgement{Index: i + 1, Verdict: fix.Confirmed, Reason: "ablation: no reviewer"})
				}
				return d, nil
			}
		}
	}
	rep, err := autofix.Run(ctx, pol, cands, skipped, deps)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(out, "report.txt"), []byte(rep.Summary()), 0o644); err != nil {
		return err
	}
	patch := ""
	if rep.Outcome == autofix.Proposed {
		patch, err = diff(repo, rep.Edits)
		if err != nil {
			return err
		}
	}
	return os.WriteFile(filepath.Join(out, "patch.diff"), []byte(patch), 0o644)
}

// scratch copies the repository to a new directory and applies the edits there.
func scratch(repo string, edits map[string]string) (string, error) {
	dir, err := os.MkdirTemp("", "afbench-")
	if err != nil {
		return "", err
	}
	dst := filepath.Join(dir, "w")
	if b, err := exec.Command("cp", "-r", repo, dst).CombinedOutput(); err != nil {
		return "", fmt.Errorf("copy: %w: %s", err, b)
	}
	for p, c := range edits {
		if err := os.WriteFile(filepath.Join(dst, p), []byte(c), 0o644); err != nil {
			return "", err
		}
	}
	return dst, nil
}

// diff is the unified diff from the repository to the repository with the edits applied.
func diff(repo string, edits map[string]string) (string, error) {
	dir, err := os.MkdirTemp("", "afdiff-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if b, err := exec.Command("cp", "-r", repo, filepath.Join(dir, "a")).CombinedOutput(); err != nil {
		return "", fmt.Errorf("copy: %w: %s", err, b)
	}
	if b, err := exec.Command("cp", "-r", repo, filepath.Join(dir, "b")).CombinedOutput(); err != nil {
		return "", fmt.Errorf("copy: %w: %s", err, b)
	}
	for p, c := range edits {
		if err := os.WriteFile(filepath.Join(dir, "b", p), []byte(c), 0o644); err != nil {
			return "", err
		}
	}
	cmd := exec.Command("git", "diff", "--no-index", "--no-color", "a", "b")
	cmd.Dir = dir
	b, _ := cmd.Output() // exit status 1 means the trees differ
	s := string(b)
	s = strings.ReplaceAll(s, "diff --git a/a/", "diff --git a/")
	s = strings.ReplaceAll(s, " b/b/", " b/")
	s = strings.ReplaceAll(s, "--- a/a/", "--- a/")
	s = strings.ReplaceAll(s, "+++ b/b/", "+++ b/")
	return s, nil
}

// dirRepo is a read-only view of a directory, for running the agent against a case.
type dirRepo struct{ root string }

func (d dirRepo) Read(_ context.Context, p string) (string, error) {
	b, err := os.ReadFile(filepath.Join(d.root, p))
	return string(b), err
}

func (d dirRepo) List(_ context.Context, dir string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(d.root, dir))
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		name := filepath.ToSlash(filepath.Join(dir, e.Name()))
		if e.IsDir() {
			name += "/"
		}
		out = append(out, name)
	}
	return out, nil
}

func (d dirRepo) Search(_ context.Context, text string) ([]string, error) {
	var out []string
	_ = filepath.WalkDir(d.root, func(p string, e os.DirEntry, err error) error {
		if err != nil || e.IsDir() || !strings.HasSuffix(p, ".go") {
			return nil
		}
		b, _ := os.ReadFile(p)
		rel, _ := filepath.Rel(d.root, p)
		for i, line := range strings.Split(string(b), "\n") {
			if strings.Contains(line, text) {
				out = append(out, fmt.Sprintf("%s:%d: %s", filepath.ToSlash(rel), i+1, strings.TrimSpace(line)))
			}
		}
		return nil
	})
	return out, nil
}
