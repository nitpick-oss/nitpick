package review

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	llms "github.com/nocturnium/llm-go-sdk/v6"

	"github.com/nitpick-oss/nitpick/internal/bundle"
	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/diff"
	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

type scriptedGroundingLLM struct {
	mu      sync.Mutex
	calls   int
	seen    [][]llms.Message
	handler func(turn int, msgs []llms.Message) (*llms.Response, error)
}

func (s *scriptedGroundingLLM) GenerateContent(_ context.Context, msgs []llms.Message, _ ...llms.CallOption) (*llms.Response, error) {
	s.mu.Lock()
	turn := s.calls
	s.calls++
	cloned := append([]llms.Message(nil), msgs...)
	s.seen = append(s.seen, cloned)
	s.mu.Unlock()
	return s.handler(turn, cloned)
}

func (s *scriptedGroundingLLM) Stream(context.Context, []llms.Message, ...llms.CallOption) (<-chan llms.StreamChunk, error) {
	return nil, errors.New("not supported")
}

func (s *scriptedGroundingLLM) Provider() llms.Provider { return "test" }
func (s *scriptedGroundingLLM) Model() string           { return "test-model" }

func scriptedClient(mock *scriptedGroundingLLM) *llm.Client {
	return &llm.Client{LLM: mock, Spec: config.ModelSpec{Model: "test-model"}}
}

func initTestGitRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for rel, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", full, err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", full, err)
		}
	}
	runGit := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init")
	runGit("add", ".")
	runGit("commit", "-m", "init")
	return dir
}

func submitGradesResp(t *testing.T, id string, grades []critiqueGrade) *llms.Response {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"grades": grades})
	if err != nil {
		t.Fatalf("marshal grades: %v", err)
	}
	return &llms.Response{
		ToolCalls: []llms.ToolCall{{
			ID:       id,
			Type:     "function",
			Function: &llms.FunctionCall{Name: submitGrades, Arguments: string(raw)},
		}},
	}
}

func toolCallResp(t *testing.T, id, name string, args map[string]any) *llms.Response {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	return &llms.Response{
		ToolCalls: []llms.ToolCall{{
			ID:       id,
			Type:     "function",
			Function: &llms.FunctionCall{Name: name, Arguments: string(raw)},
		}},
	}
}

func TestDeepCritiqueSoftRejectsPrematureUnsupportedWithoutLookup(t *testing.T) {
	// Mutation guard (Rule 9): disable inline soft-reject in gradeCritiqueChunkWith
	// and turn 0's premature unsupported grade drops the finding in 1 call.
	repo := initTestGitRepo(t, map[string]string{
		"lib/upload.rb": "class Uploader\n  def save(data)\n    f = Tempfile.new('up')\n    f.write(data)\n    f.size\n  end\nend\n",
	})
	cfg := config.Defaults()
	cfg.Review.Grounding.LSP = config.GroundingOff
	cfg.Review.Grounding.Typecheck = config.GroundingOff

	mock := &scriptedGroundingLLM{
		handler: func(turn int, msgs []llms.Message) (*llms.Response, error) {
			switch turn {
			case 0:
				return submitGradesResp(t, "c1", []critiqueGrade{{
					Number:   1,
					Evidence: "unsupported",
					Impact:   "high",
					Reason:   "Tempfile#size works without flush",
				}}), nil
			case 1:
				last := msgs[len(msgs)-1]
				if !strings.Contains(last.Content, "Verification required") || !strings.Contains(last.Content, "[1]") {
					t.Errorf("expected soft-reject tool message naming [1], got %q", last.Content)
				}
				return toolCallResp(t, "c2", "read_file", map[string]any{"path": "lib/upload.rb", "start_line": 1, "end_line": 10}), nil
			default:
				return submitGradesResp(t, "c3", []critiqueGrade{{
					Number:      1,
					Evidence:    "proven",
					Impact:      "high",
					Reason:      "lib/upload.rb:4-5 calls Tempfile#size without flush",
					VerifiedVia: "lib/upload.rb:5",
				}}), nil
			}
		},
	}

	client := scriptedClient(mock)
	e := NewEngine(cfg, vcs.NewLocal(repo, io.Discard), NoPolicy("test"), nil, nil)
	e.Roles = &llm.Roles{Review: client}
	e.RepoRoot = repo
	e.lookups = newRepoTools(repo, e.Provider, vcs.Ref{})

	conf := 0.85
	fs := []Finding{{
		Path:       "lib/upload.rb",
		Line:       5,
		Severity:   "error",
		Class:      "correctness",
		Title:      "Tempfile#size may return 0 before flush",
		Rationale:  "Calling `Tempfile#size` after write without flush reads unbuffered OS file size.",
		Confidence: &conf,
	}}
	kept, withheld, failed := e.deepCritique(context.Background(), fs, nil)
	if failed != nil {
		t.Fatalf("unexpected critique failure: %+v", failed)
	}
	if mock.calls != 3 {
		t.Fatalf("calls = %d, want 3 (premature reject -> lookup -> verified resubmit)", mock.calls)
	}
	if len(kept) != 1 || len(withheld) != 0 {
		t.Fatalf("kept=%d withheld=%d, want 1 kept and 0 withheld", len(kept), len(withheld))
	}
}

func TestDeepCritiqueSoftRejectsUnverifiedCrossFileApprovalPerFinding(t *testing.T) {
	// Mutation guard (Rule 9): switch from per-finding tracking to global
	// lookups == 0 and reading sentry/other.py for [1] would allow [2] to be
	// falsely approved without inspecting safe_urlopen.
	repo := initTestGitRepo(t, map[string]string{
		"sentry/other.py":   "def helper(x):\n    return x + 1\n",
		"sentry/webhook.py": "from sentry.net import safe_urlopen\n\ndef send(url):\n    return safe_urlopen(url)\n",
		"sentry/net.py":     "def safe_urlopen(url):\n    validate_ip(url)\n    return fetch(url)\n",
	})
	cfg := config.Defaults()
	cfg.Review.Grounding.LSP = config.GroundingOff
	cfg.Review.Grounding.Typecheck = config.GroundingOff
	// Disable tree-sitter prepass here so safe_urlopen is not pre-resolved and
	// must be verified via critique tool calls.
	off := false
	cfg.Review.Grounding.TreeSitter = &off

	mock := &scriptedGroundingLLM{
		handler: func(turn int, msgs []llms.Message) (*llms.Response, error) {
			switch turn {
			case 0:
				return toolCallResp(t, "c1", "read_file", map[string]any{"path": "sentry/other.py", "start_line": 1, "end_line": 10}), nil
			case 1:
				// Global lookups == 1 (from sentry/other.py), while [2]'s external symbol
				// safe_urlopen has not been inspected yet.
				return submitGradesResp(t, "c2", []critiqueGrade{
					{Number: 1, Evidence: "proven", Impact: "medium", Reason: "verified in sentry/other.py", VerifiedVia: "sentry/other.py:2"},
					{Number: 2, Evidence: "proven", Impact: "high", Reason: "unvalidated URL passed to safe_urlopen"},
				}), nil
			case 2:
				last := msgs[len(msgs)-1]
				if !strings.Contains(last.Content, "[2]") || !strings.Contains(last.Content, "safe_urlopen") {
					t.Errorf("expected per-finding soft-reject naming [2] and safe_urlopen, got %q", last.Content)
				}
				return toolCallResp(t, "c3", "grep_repo", map[string]any{"pattern": "def safe_urlopen"}), nil
			default:
				return submitGradesResp(t, "c4", []critiqueGrade{
					{Number: 1, Evidence: "proven", Impact: "medium", Reason: "verified in sentry/other.py", VerifiedVia: "sentry/other.py:2"},
					{Number: 2, Evidence: "unsupported", Impact: "high", Reason: "safe_urlopen validates IP in sentry/net.py:2", VerifiedVia: "sentry/net.py:2"},
				}), nil
			}
		},
	}

	client := scriptedClient(mock)
	e := NewEngine(cfg, vcs.NewLocal(repo, io.Discard), NoPolicy("test"), nil, nil)
	e.Roles = &llm.Roles{Review: client}
	e.RepoRoot = repo
	e.lookups = newRepoTools(repo, e.Provider, vcs.Ref{})

	conf := 0.85
	fs := []Finding{
		{Path: "sentry/other.py", Line: 2, Severity: "warning", Class: "correctness", Title: "Off-by-one in helper", Rationale: "Adds 1 unconditionally.", Confidence: &conf},
		{Path: "sentry/webhook.py", Line: 4, Severity: "error", Class: "security", Title: "SSRF in webhook send", Rationale: "Calls `safe_urlopen` on user URL without IP validation.", Confidence: &conf},
	}
	kept, withheld, failed := e.deepCritique(context.Background(), fs, nil)
	if failed != nil {
		t.Fatalf("unexpected critique failure: %+v", failed)
	}
	if mock.calls != 4 {
		t.Fatalf("calls = %d, want 4", mock.calls)
	}
	if len(kept) != 1 || kept[0].Path != "sentry/other.py" || len(withheld) != 1 || withheld[0].Finding.Path != "sentry/webhook.py" {
		t.Fatalf("kept=%+v withheld=%+v, want only sentry/other.py kept and safe_urlopen FP withheld", kept, withheld)
	}
}

func TestDeepCritiqueAppliesPositiveCompileOverridesAndRespectsRuleTen(t *testing.T) {
	repo := initTestGitRepo(t, map[string]string{
		"go.mod":    "module example.com/demo\n\ngo 1.24\n",
		"calc.go":   "package demo\n\nfunc Add(a, b int) int { return a + b }\n",
		"broken.go": "package demo\n\nimport \"fmt\"\n\nfunc Bad() {\n\tfmt.Printf(\"%d\", \"oops\")\n}\n",
		"script.py": "def run():\n    return missing_fn()\n",
	})
	cfg := config.Defaults()
	cfg.Review.Grounding.LSP = config.GroundingOff
	// Keep VerifyTurns=0 here so we isolate deterministic overrides cleanly.
	cfg.Review.Grounding.VerifyTurns = 0

	mock := &scriptedGroundingLLM{
		handler: func(turn int, msgs []llms.Message) (*llms.Response, error) {
			if turn == 0 {
				return toolCallResp(t, "t0", "check_types", map[string]any{"paths": []string{"broken.go", "calc.go"}}), nil
			}
			// Intentionally submit the opposite of ground truth for [1] and [2],
			// and approve [3] on Python (where pyright is absent, yielding CoverageUnavailable).
			return submitGradesResp(t, "t1", []critiqueGrade{
				{Number: 1, Evidence: "unsupported", Impact: "low", Reason: "model missed printf mismatch"},
				{Number: 2, Evidence: "proven", Impact: "high", Reason: "model hallucinated missing Add"},
				{Number: 3, Evidence: "proven", Impact: "high", Reason: "missing_fn does not exist"},
			}), nil
		},
	}

	client := scriptedClient(mock)
	e := NewEngine(cfg, vcs.NewLocal(repo, io.Discard), NoPolicy("test"), nil, nil)
	e.Roles = &llm.Roles{Review: client}
	e.RepoRoot = repo
	e.lookups = newRepoTools(repo, e.Provider, vcs.Ref{})

	conf := 0.90
	fs := []Finding{
		{Path: "broken.go", Line: 6, Severity: "error", Class: "correctness", Title: "Format type mismatch in fmt.Printf", Rationale: "Type mismatch passing string to %d causes vet/compile error.", Confidence: &conf},
		{Path: "calc.go", Line: 3, Severity: "error", Class: "correctness", Title: "`Add` does not exist", Rationale: "Calling `Add` will cause a compile error because no such method exists.", Confidence: &conf},
		{Path: "script.py", Line: 2, Severity: "error", Class: "correctness", Title: "`missing_fn` does not exist", Rationale: "Calling `missing_fn` is an undefined symbol error.", Confidence: &conf},
	}
	// Run calc.go separately from broken.go so calc.go's package isn't tainted by broken.go.
	// Here both are in the same package, so test broken.go floor-proven first, then calc.go in a clean repo.
	kept, _, failed := e.deepCritique(context.Background(), []Finding{fs[0], fs[2]}, nil)
	if failed != nil {
		t.Fatalf("unexpected critique failure: %+v", failed)
	}
	if len(kept) != 2 {
		t.Fatalf("kept = %d (%+v), want 2 (broken.go floored to proven + script.py NOT auto-refuted under unavailable pyright)", len(kept), keptTitles(kept))
	}

	// Clean Go module repo: go vet passes with CoverageComplete and 0 diagnostics,
	// so the hallucinated "`Add` does not exist" claim is deterministically refuted.
	cleanRepo := initTestGitRepo(t, map[string]string{
		"go.mod":  "module example.com/clean\n\ngo 1.24\n",
		"calc.go": "package clean\n\nfunc Add(a, b int) int { return a + b }\n",
	})
	cleanMock := &scriptedGroundingLLM{
		handler: func(turn int, _ []llms.Message) (*llms.Response, error) {
			return submitGradesResp(t, "c1", []critiqueGrade{
				{Number: 1, Evidence: "proven", Impact: "high", Reason: "model hallucinated missing Add"},
			}), nil
		},
	}
	cleanEngine := NewEngine(cfg, vcs.NewLocal(cleanRepo, io.Discard), NoPolicy("test"), nil, nil)
	cleanEngine.Roles = &llm.Roles{Review: scriptedClient(cleanMock)}
	cleanEngine.RepoRoot = cleanRepo
	cleanEngine.lookups = newRepoTools(cleanRepo, cleanEngine.Provider, vcs.Ref{})

	keptClean, withheldClean, failedClean := cleanEngine.deepCritique(context.Background(), []Finding{fs[1]}, nil)
	if failedClean != nil {
		t.Fatalf("unexpected clean critique failure: %+v", failedClean)
	}
	if len(keptClean) != 0 || len(withheldClean) != 1 {
		t.Fatalf("kept=%d withheld=%d, want 0 kept and 1 deterministically refuted", len(keptClean), len(withheldClean))
	}
	if !strings.Contains(withheldClean[0].Reason, "complete go typecheck passed") {
		t.Fatalf("withheld reason = %q, want deterministic complete go typecheck refutation", withheldClean[0].Reason)
	}
}

func TestDeepCritiqueDispatchesResolveSymbolAndCheckTypesTools(t *testing.T) {
	repo := initTestGitRepo(t, map[string]string{
		"go.mod":                     "module example.com/tools\n\ngo 1.24\n",
		"calc.go":                    "package tools\n\nfunc Add(a, b int) int { return a + b }\n",
		"crypto/KeyStore.java":       "public class KeyStore {\n  public final Provider getProvider() { return null; }\n}\n",
		"common/CryptoProvider.java": "public interface CryptoProvider {\n  int order();\n}\n",
		"client/OldProvider.java":    "public class OldProvider implements CryptoProvider {}\n",
	})
	cfg := config.Defaults()
	cfg.Review.Grounding.LSP = config.GroundingOff

	var gotoResult, implResult, typesResult string
	mock := &scriptedGroundingLLM{
		handler: func(turn int, msgs []llms.Message) (*llms.Response, error) {
			switch turn {
			case 0:
				return &llms.Response{
					ToolCalls: []llms.ToolCall{
						{ID: "r1", Type: "function", Function: &llms.FunctionCall{Name: "goto_definition", Arguments: `{"symbol":"KeyStore.getProvider","path":"crypto/KeyStore.java"}`}},
						{ID: "r2", Type: "function", Function: &llms.FunctionCall{Name: "find_implementations", Arguments: `{"type_name":"CryptoProvider","path":"common/CryptoProvider.java"}`}},
						{ID: "r3", Type: "function", Function: &llms.FunctionCall{Name: "check_types", Arguments: `{"paths":["calc.go"]}`}},
					},
				}, nil
			default:
				for _, m := range msgs {
					switch m.ToolCallID {
					case "r1":
						gotoResult = m.Content
					case "r2":
						implResult = m.Content
					case "r3":
						typesResult = m.Content
					}
				}
				return submitGradesResp(t, "s1", []critiqueGrade{{
					Number: 1, Evidence: "proven", Impact: "high", Reason: "verified", VerifiedVia: "crypto/KeyStore.java:2",
				}}), nil
			}
		},
	}

	e := NewEngine(cfg, vcs.NewLocal(repo, io.Discard), NoPolicy("test"), nil, nil)
	e.Roles = &llm.Roles{Review: scriptedClient(mock)}
	e.RepoRoot = repo
	e.lookups = newRepoTools(repo, e.Provider, vcs.Ref{})

	conf := 0.90
	_, _, failed := e.deepCritique(context.Background(), []Finding{{
		Path: "crypto/KeyStore.java", Line: 2, Severity: "warning", Class: "correctness",
		Title: "Check KeyStore.getProvider", Rationale: "Inspect `KeyStore.getProvider()`.", Confidence: &conf,
	}}, nil)
	if failed != nil {
		t.Fatalf("unexpected failure: %+v", failed)
	}
	if !strings.Contains(gotoResult, "crypto/KeyStore.java:2") || !strings.Contains(gotoResult, "return null") {
		t.Fatalf("goto_definition output = %q, want crypto/KeyStore.java:2 and body", gotoResult)
	}
	if !strings.Contains(implResult, "OldProvider") || !strings.Contains(implResult, "MISSING required method(s): order") {
		t.Fatalf("find_implementations output = %q, want OldProvider missing order", implResult)
	}
	if !strings.Contains(typesResult, "coverage=complete") {
		t.Fatalf("check_types output = %q, want coverage=complete", typesResult)
	}
}

func TestCritiqueFindingsInRepoUsesBuiltInLSPAndOmitsPassiveTestSpam(t *testing.T) {
	repo := initTestGitRepo(t, map[string]string{
		"tests/test_auth.py": "from unittest.mock import patch\n\ndef test_login_handles_expired():\n    with patch('auth.verify'):\n        assert True\n",
	})
	cfg := config.Defaults()
	cfg.Review.Grounding.LSP = config.GroundingOff
	cfg.Review.Grounding.Typecheck = config.GroundingOff

	var seenUser string
	mock := &scriptedGroundingLLM{
		handler: func(turn int, msgs []llms.Message) (*llms.Response, error) {
			if turn == 0 {
				seenUser = msgs[1].Content
				return toolCallResp(t, "t1", "goto_definition", map[string]any{"symbol": "test_login_handles_expired", "path": "tests/test_auth.py"}), nil
			}
			return submitGradesResp(t, "t2", []critiqueGrade{{
				Number: 1, Evidence: "proven", Impact: "medium", Reason: "vacuous assert True", VerifiedVia: "tests/test_auth.py:5",
			}}), nil
		},
	}

	conf := 0.85
	files := diff.Files{{Path: "tests/test_auth.py"}}
	kept, _, failed := CritiqueFindingsInRepo(context.Background(), cfg, scriptedClient(mock), repo, []Finding{{
		Path: "tests/test_auth.py", Line: 5, Severity: "warning", Class: "correctness",
		Title: "Vacuous test assertion", Rationale: "Test asserts literal True.", Confidence: &conf,
	}}, files)
	if failed != nil {
		t.Fatalf("unexpected failure: %+v", failed)
	}
	if strings.Contains(seenUser, "Test file context") {
		t.Fatalf("critique prompt should not inject passive Test file context spam: %q", seenUser)
	}
	if len(kept) != 1 {
		t.Fatalf("kept = %d, want 1", len(kept))
	}
}

func TestDeepReviewAgentReceivesImpactBriefAndDispatchesLSPTools(t *testing.T) {
	repo := initTestGitRepo(t, map[string]string{
		"app/models/optimized_image.rb": "class OptimizedImage\n  def self.downsize(a, b)\n    true\n  end\n  def self.downsize(a, b, c)\n    false\n  end\nend\n",
	})
	cfg := config.Defaults()
	cfg.Review.Deep.Agents = []string{config.DeepAgentGeneral}
	cfg.Review.Deep.CoverageSweep = false
	cfg.Review.Grounding.LSP = config.GroundingOff
	cfg.Review.Grounding.Typecheck = config.GroundingOff

	var userPrompt, gotoOut string
	mock := &scriptedGroundingLLM{
		handler: func(turn int, msgs []llms.Message) (*llms.Response, error) {
			switch turn {
			case 0:
				userPrompt = msgs[1].Content
				return toolCallResp(t, "g1", "goto_definition", map[string]any{"symbol": "OptimizedImage.downsize", "path": "app/models/optimized_image.rb"}), nil
			default:
				for _, m := range msgs {
					if m.ToolCallID == "g1" {
						gotoOut = m.Content
					}
				}
				return toolCallResp(t, "s1", submitFindings, map[string]any{"findings": []any{}}), nil
			}
		},
	}

	e := NewEngine(cfg, vcs.NewLocal(repo, io.Discard), NoPolicy("test"), nil, nil)
	client := scriptedClient(mock)
	e.Roles = &llm.Roles{Review: client}
	e.RepoRoot = repo
	e.lookups = newRepoTools(repo, e.Provider, vcs.Ref{})

	b := bundle.Batch{
		Entries: []bundle.Entry{{
			File:    &diff.File{Path: "app/models/optimized_image.rb"},
			Content: "class OptimizedImage\n  def self.downsize(a, b)\n    true\n  end\n  def self.downsize(a, b, c)\n    false\n  end\nend\n",
		}},
	}
	msgs := []llms.Message{
		{Role: llms.RoleSystem, Content: "system"},
		{Role: llms.RoleUser, Content: "Review this change."},
	}
	_, out := e.deepReviewBatch(context.Background(), client, msgs, "", b, "", "", false, []string{"correctness"})
	if !out.reviewed || out.degraded {
		t.Fatalf("unexpected outcome: %+v", out)
	}
	if !strings.Contains(userPrompt, "Semantic Impact Brief") || !strings.Contains(userPrompt, "duplicate_definition") {
		t.Fatalf("general agent prompt missing Semantic Impact Brief:\n%s", userPrompt)
	}
	if !strings.Contains(gotoOut, "app/models/optimized_image.rb:2") {
		t.Fatalf("agent goto_definition output = %q, want optimized_image.rb:2", gotoOut)
	}
}

func TestVerifyFindingsExposesGroundingToolsAndAppliesOverride(t *testing.T) {
	repo := initTestGitRepo(t, map[string]string{
		"go.mod":  "module example.com/vdemo\n\ngo 1.24\n",
		"calc.go": "package vdemo\n\nfunc Add(a, b int) int { return a + b }\n",
	})
	cfg := config.Defaults()
	cfg.Review.Verify = config.VerifyNotRefuted
	cfg.Review.Grounding.LSP = config.GroundingOff

	var resolveOut string
	mock := &scriptedGroundingLLM{
		handler: func(turn int, msgs []llms.Message) (*llms.Response, error) {
			if turn == 0 {
				return toolCallResp(t, "v1", "resolve_symbol", map[string]any{"symbol": "Add", "path_hint": "calc.go"}), nil
			}
			for _, m := range msgs {
				if m.ToolCallID == "v1" {
					resolveOut = m.Content
				}
			}
			// Model erroneously confirms a hallucinated missing-symbol compile error;
			// complete go vet + tree-sitter resolution must override to refuted.
			return toolCallResp(t, "v2", "submit_verdict", map[string]any{
				"verdict": "confirmed",
				"reason":  "model hallucinated missing Add",
			}), nil
		},
	}

	client := scriptedClient(mock)
	e := NewEngine(cfg, vcs.NewLocal(repo, io.Discard), NoPolicy("test"), nil, nil)
	e.Roles = &llm.Roles{Review: client, Validate: client}
	e.RepoRoot = repo
	e.lookups = newRepoTools(repo, e.Provider, vcs.Ref{})

	plan := &bundle.Plan{Batches: []bundle.Batch{{Entries: []bundle.Entry{{File: &diff.File{Path: "calc.go"}}}}}}
	kept, withheld, _, stages := e.verifyFindings(context.Background(), vcs.Ref{}, []Finding{{
		Path: "calc.go", Line: 3, Severity: "error", Class: "correctness",
		Title: "`Add` does not exist", Rationale: "Calling `Add` will cause a compile error because no such method exists.",
	}}, plan)
	if len(stages) != 0 {
		t.Fatalf("unexpected verify stages: %+v", stages)
	}
	if !strings.Contains(resolveOut, "calc.go:3") {
		t.Fatalf("verify resolve_symbol output = %q, want calc.go:3", resolveOut)
	}
	if len(kept) != 0 || len(withheld) != 1 {
		t.Fatalf("kept=%d withheld=%d, want 0 kept and 1 refuted by complete go vet override", len(kept), len(withheld))
	}
}

func TestDeepCritiqueCheckpointInvalidatesWhenGroundingDigestChanges(t *testing.T) {
	repo := initTestGitRepo(t, map[string]string{
		"go.mod":  "module example.com/ckpt\n\ngo 1.24\n",
		"calc.go": "package ckpt\n\nfunc Add(a, b int) int { return a + b }\n",
	})
	cfg := config.Defaults()
	cfg.Review.Grounding.LSP = config.GroundingOff

	mock := &scriptedGroundingLLM{
		handler: func(turn int, _ []llms.Message) (*llms.Response, error) {
			return submitGradesResp(t, "k1", []critiqueGrade{{
				Number: 1, Evidence: "proven", Impact: "high", Reason: "ok", VerifiedVia: "calc.go:3",
			}}), nil
		},
	}

	e := NewEngine(cfg, vcs.NewLocal(repo, io.Discard), NoPolicy("test"), nil, nil)
	e.Roles = &llm.Roles{Review: scriptedClient(mock)}
	e.RepoRoot = repo
	e.lookups = newRepoTools(repo, e.Provider, vcs.Ref{})
	e.progress = &reviewProgress{current: map[string]json.RawMessage{}}

	conf := 0.90
	fs := []Finding{{
		Path: "calc.go", Line: 3, Severity: "warning", Class: "correctness",
		Title: "Check Add overflow", Rationale: "Inspect `Add`.", Confidence: &conf,
	}}
	if _, _, failed := e.deepCritique(context.Background(), fs, nil); failed != nil {
		t.Fatalf("first critique failed: %+v", failed)
	}
	e.progress = &reviewProgress{prior: e.progress.current, current: map[string]json.RawMessage{}}
	if _, _, failed := e.deepCritique(context.Background(), fs, nil); failed != nil {
		t.Fatalf("second critique failed: %+v", failed)
	}
	if mock.calls != 1 || e.progress.reused != 1 {
		t.Fatalf("calls=%d reused=%d, want 1 live call and 1 checkpoint reuse", mock.calls, e.progress.reused)
	}

	// Disabling grounding changes the grounding digest, invalidating the checkpoint.
	off := false
	e.Config.Review.Grounding.Enabled = &off
	e.progress = &reviewProgress{prior: e.progress.current, current: map[string]json.RawMessage{}}
	if _, _, failed := e.deepCritique(context.Background(), fs, nil); failed != nil {
		t.Fatalf("third critique failed: %+v", failed)
	}
	if mock.calls != 2 {
		t.Fatalf("calls = %d after grounding digest changed, want 2 (cache invalidated)", mock.calls)
	}
}
