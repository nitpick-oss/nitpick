package grounding

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nitpick-oss/nitpick/internal/config"
)

type memReader struct {
	files map[string]string
}

func (m memReader) ReadFile(_ context.Context, path string) ([]byte, error) {
	if s, ok := m.files[path]; ok {
		return []byte(s), nil
	}
	return nil, os.ErrNotExist
}

func (m memReader) Grep(_ context.Context, pattern, _ string) ([]GrepMatch, error) {
	needle := pattern
	needle = strings.TrimPrefix(needle, `(^|[^[:alnum:]_])`)
	needle = strings.TrimSuffix(needle, `([^[:alnum:]_]|$)`)
	needle = strings.TrimPrefix(strings.TrimSuffix(needle, `\b`), `\b`)
	var out []GrepMatch
	for p, content := range m.files {
		for idx, line := range strings.Split(content, "\n") {
			if strings.Contains(line, needle) {
				out = append(out, GrepMatch{Path: p, Line: idx + 1, Text: line})
			}
		}
	}
	return out, nil
}

func (m memReader) CanSearch() bool { return true }

func TestExtractSymbolsCoversAllSixCoreLanguages(t *testing.T) {
	cases := []struct {
		name     string
		path     string
		src      string
		wantName string
		wantRecv string
	}{
		{
			name:     "go method with pointer receiver",
			path:     "pkg/store.go",
			src:      "package pkg\ntype Store struct{}\nfunc (s *Store) Fetch(id string) error { return nil }\n",
			wantName: "Fetch",
			wantRecv: "Store",
		},
		{
			name:     "typescript class method",
			path:     "web/client.ts",
			src:      "export class ApiClient {\n  async fetchUser(id: string): Promise<void> {}\n}\n",
			wantName: "fetchUser",
			wantRecv: "ApiClient",
		},
		{
			name:     "tsx component arrow function",
			path:     "web/Button.tsx",
			src:      "export const SubmitButton = (props: { label: string }) => <button>{props.label}</button>;\n",
			wantName: "SubmitButton",
		},
		{
			name:     "javascript function declaration",
			path:     "web/util.js",
			src:      "function safeParse(input) { return JSON.parse(input); }\n",
			wantName: "safeParse",
		},
		{
			name:     "python top-level function",
			path:     "sentry/net.py",
			src:      "def safe_urlopen(url, allow_redirects=False):\n    return url\n",
			wantName: "safe_urlopen",
		},
		{
			name:     "java class method",
			path:     "crypto/KeyStore.java",
			src:      "public class KeyStore {\n  public Provider getProvider() { return null; }\n}\n",
			wantName: "getProvider",
			wantRecv: "KeyStore",
		},
		{
			name:     "ruby class method",
			path:     "lib/upload.rb",
			src:      "class TempfileHelper\n  def size\n    @io.size\n  end\nend\n",
			wantName: "size",
			wantRecv: "TempfileHelper",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			syms, err := ExtractSymbols(tc.path, []byte(tc.src))
			if err != nil {
				t.Fatalf("ExtractSymbols(%s): %v", tc.path, err)
			}
			found := false
			for _, s := range syms {
				if s.Name == tc.wantName && (tc.wantRecv == "" || s.Receiver == tc.wantRecv) {
					found = true
					if s.Line <= 0 || s.Signature == "" || s.Source != "tree-sitter" {
						t.Fatalf("malformed SymbolDef: %+v", s)
					}
					break
				}
			}
			if !found {
				t.Fatalf("symbol %s (receiver=%q) not found in %+v", tc.wantName, tc.wantRecv, syms)
			}
		})
	}
}

func TestSymbolIndexResolvesQualifiedCrossFileSymbols(t *testing.T) {
	reader := memReader{
		files: map[string]string{
			"sentry/net/http.py":   "def safe_urlopen(url, timeout=30):\n    return fetch(url)\n",
			"crypto/KeyStore.java": "public class KeyStore {\n  public final Provider getProvider() { return provider; }\n}\n",
		},
	}
	idx := NewSymbolIndex(reader)
	defs := idx.ResolveSymbol(context.Background(), "KeyStore.getProvider()", "auth/CertLoader.java")
	if len(defs) == 0 {
		t.Fatal("expected KeyStore.getProvider() to resolve via tree-sitter")
	}
	if defs[0].Path != "crypto/KeyStore.java" || defs[0].Name != "getProvider" {
		t.Fatalf("unexpected resolution: %+v", defs[0])
	}

	pyDefs := idx.ResolveSymbol(context.Background(), "safe_urlopen", "sentry/webhook.py")
	if len(pyDefs) == 0 || pyDefs[0].Path != "sentry/net/http.py" {
		t.Fatalf("expected safe_urlopen resolution, got %+v", pyDefs)
	}
}

func TestExtractTestContextCapturesMocksAndAssertions(t *testing.T) {
	src := `package auth

import "testing"

type mockProvider struct{}

func TestLoginRejectsExpiredToken(t *testing.T) {
	if false {
		t.Fatal("expired")
	}
}
`
	tc := ExtractTestContext("auth/login_test.go", []byte(src))
	if len(tc.Tests) == 0 || tc.Tests[0] != "TestLoginRejectsExpiredToken" {
		t.Fatalf("Tests = %v, want TestLoginRejectsExpiredToken", tc.Tests)
	}
	if len(tc.Mocks) == 0 {
		t.Fatalf("Mocks = %v, want mockProvider", tc.Mocks)
	}
	if tc.Assertion == 0 {
		t.Fatal("Assertion = 0, want >= 1")
	}
}

func TestTypecheckRunnerRunsRealGoVetAndReportsCompileError(t *testing.T) {
	dir := t.TempDir()
	writeTempFile(t, dir, "go.mod", "module example.com/sample\n\ngo 1.24\n")
	writeTempFile(t, dir, "broken.go", "package sample\n\nimport \"fmt\"\n\nfunc Bad() {\n\tfmt.Printf(\"%d\", \"not-an-int\")\n}\n")

	runner := NewTypecheckRunner(dir, 30*time.Second, exec.LookPath)
	reports := runner.CheckFiles(context.Background(), []string{"broken.go"})
	if len(reports) != 1 {
		t.Fatalf("reports = %d, want 1", len(reports))
	}
	rep := reports[0]
	if rep.Tool != "go vet" || rep.Language != LangGo {
		t.Fatalf("unexpected report header: %+v", rep)
	}
	if len(rep.Diagnostics) == 0 {
		t.Fatalf("expected go vet printf diagnostic, got %+v", rep)
	}
	if rep.Diagnostics[0].Path != "broken.go" || rep.Diagnostics[0].Line != 6 {
		t.Fatalf("diagnostic = %+v, want broken.go:6", rep.Diagnostics[0])
	}
}

func TestTypecheckRunnerMarksPartialCoverageWhenDepsMissing(t *testing.T) {
	dir := t.TempDir()
	writeTempFile(t, dir, "tsconfig.json", `{"compilerOptions":{"strict":true}}`)
	writeTempFile(t, dir, "app.ts", "import x from 'missing-pkg';\nexport const n: number = 1;\n")
	fakeTSC := writeFakeScript(t, dir, "tsc", `#!/bin/sh
echo "app.ts(1,15): error TS2307: Cannot find module 'missing-pkg'."
exit 2
`)

	runner := NewTypecheckRunner(dir, 10*time.Second, func(name string) (string, error) {
		if name == "tsc" {
			return fakeTSC, nil
		}
		return "", errors.New("not found")
	})
	reports := runner.CheckFiles(context.Background(), []string{"app.ts"})
	if len(reports) != 1 {
		t.Fatalf("reports = %d, want 1", len(reports))
	}
	if reports[0].Coverage != CoveragePartial {
		t.Fatalf("Coverage = %q, want %q when node_modules absent / TS2307", reports[0].Coverage, CoveragePartial)
	}
	if len(reports[0].Diagnostics) != 1 || reports[0].Diagnostics[0].Code != "TS2307" {
		t.Fatalf("Diagnostics = %+v, want TS2307", reports[0].Diagnostics)
	}
}

func TestTypecheckRunnerParsesPyrightJSONAndMissingImports(t *testing.T) {
	dir := t.TempDir()
	writeTempFile(t, dir, "worker.py", "import missing_dep\n")
	fakePyright := writeFakeScript(t, dir, "pyright", `#!/bin/sh
cat <<'JSON'
{"generalDiagnostics":[{"file":"`+filepath.Join(dir, "worker.py")+`","severity":"error","message":"Import \"missing_dep\" could not be resolved","rule":"reportMissingImports","range":{"start":{"line":0,"character":7},"end":{"line":0,"character":18}}}]}
JSON
exit 1
`)
	runner := NewTypecheckRunner(dir, 10*time.Second, func(name string) (string, error) {
		if name == "pyright" {
			return fakePyright, nil
		}
		return "", errors.New("not found")
	})
	reports := runner.CheckFiles(context.Background(), []string{"worker.py"})
	if len(reports) != 1 {
		t.Fatalf("reports = %d, want 1", len(reports))
	}
	if reports[0].Coverage != CoveragePartial {
		t.Fatalf("Coverage = %q, want %q on reportMissingImports", reports[0].Coverage, CoveragePartial)
	}
	if len(reports[0].Diagnostics) != 1 || reports[0].Diagnostics[0].Line != 1 {
		t.Fatalf("Diagnostics = %+v, want worker.py:1", reports[0].Diagnostics)
	}
}

func TestTypecheckRunnerSilenceOnAbsentBinaryIsUnavailableNotComplete(t *testing.T) {
	dir := t.TempDir()
	writeTempFile(t, dir, "worker.py", "def ok(): return 1\n")
	runner := NewTypecheckRunner(dir, 10*time.Second, func(string) (string, error) {
		return "", errors.New("not installed")
	})
	reports := runner.CheckFiles(context.Background(), []string{"worker.py"})
	if len(reports) != 1 {
		t.Fatalf("reports = %d, want 1", len(reports))
	}
	// Rule 10 guard: 0 diagnostics from an absent binary must be marked
	// CoverageUnavailable and Absent=true, never CoverageComplete.
	if reports[0].Coverage != CoverageUnavailable || !reports[0].Absent || reports[0].Degraded {
		t.Fatalf("unexpected absent report: %+v", reports[0])
	}
}

func TestEvaluateOverridesRespectsRuleTenCoverageGuard(t *testing.T) {
	claim := ClaimInput{
		Path:      "crypto/Auth.java",
		Line:      12,
		Title:     "KeyStore.getProvider() does not exist",
		Rationale: "Calling KeyStore.getProvider() will cause a compile error because no such method exists.",
	}
	sym := SymbolDef{
		Name:      "getProvider",
		Receiver:  "KeyStore",
		Signature: "public final Provider getProvider()",
		Path:      "crypto/KeyStore.java",
		Line:      44,
		Source:    "tree-sitter",
	}

	// Partial coverage must not auto-refute (Rule 10).
	partialSnap := &Snapshot{
		CoverageBy:  map[Language]Coverage{LangJava: CoveragePartial},
		Diagnostics: map[string][]Diagnostic{},
		Symbols:     map[string][]SymbolDef{"KeyStore.getProvider": {sym}},
	}
	if dec := EvaluateOverrides(partialSnap, claim); dec.Kind != OverrideNone {
		t.Fatalf("partial coverage produced override %+v, want none", dec)
	}

	// Complete coverage + 0 diagnostics + resolved symbol refutes deterministically.
	completeSnap := &Snapshot{
		CoverageBy:  map[Language]Coverage{LangJava: CoverageComplete},
		Diagnostics: map[string][]Diagnostic{},
		Symbols:     map[string][]SymbolDef{"KeyStore.getProvider": {sym}},
	}
	dec := EvaluateOverrides(completeSnap, claim)
	if dec.Kind != OverrideRefute {
		t.Fatalf("complete coverage decision = %+v, want OverrideRefute", dec)
	}

	// Positive compiler diagnostic within +/-3 lines floors evidence=proven.
	diagSnap := &Snapshot{
		CoverageBy: map[Language]Coverage{LangJava: CoveragePartial},
		Diagnostics: map[string][]Diagnostic{
			"crypto/Auth.java": {{Tool: "jdtls", Path: "crypto/Auth.java", Line: 13, Severity: "error", Message: "cannot find symbol"}},
		},
	}
	floorDec := EvaluateOverrides(diagSnap, claim)
	if floorDec.Kind != OverrideFloorProven {
		t.Fatalf("diagnostic match decision = %+v, want OverrideFloorProven", floorDec)
	}
}

func TestLSPPoolSkipsUntrustedJavaServerAndRunsFakeStdioLSP(t *testing.T) {
	dir := t.TempDir()
	writeTempFile(t, dir, "main.py", "def safe_urlopen(url):\n    return url\nsafe_urlopen('https://example.com')\n")

	// Untrusted jdtls must be skipped without invoking LookPath or starting a process.
	untrusted := NewLSPPool(dir, 2*time.Second, 2*time.Second, false, func(name string) (string, error) {
		if name == "jdtls" {
			t.Fatal("jdtls LookPath should not be called on untrusted checkout")
		}
		return "", errors.New("absent")
	})
	defer untrusted.Close()
	if _, ok := untrusted.Hover(context.Background(), "Auth.java", 1, 1, "class Auth {}"); ok {
		t.Fatal("expected untrusted jdtls hover to be skipped")
	}

	// Exercise the full JSON-RPC stdio lifecycle using this test binary as a fake LSP server.
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	t.Setenv("NITPICK_FAKE_LSP_ROOT", dir)
	specs := map[Language]LSPServerSpec{
		LangPython: {
			Name:   "fake-pyright-lsp",
			Binary: exe,
			Args:   []string{"-test.run=TestFakeLSPServerHelperProcess", "--"},
		},
	}
	pool := NewLSPPoolWithSpecs(dir, 5*time.Second, 5*time.Second, true, func(name string) (string, error) {
		return name, nil
	}, specs)
	defer pool.Close()

	src := "def safe_urlopen(url):\n    return url\nsafe_urlopen('https://example.com')\n"
	hover, ok := pool.Hover(context.Background(), "main.py", 3, 1, src)
	if !ok || !strings.Contains(hover, "safe_urlopen(url: str)") {
		t.Fatalf("Hover = (%q, %v), want signature", hover, ok)
	}
	locs, ok := pool.Definition(context.Background(), "main.py", 3, 1, src)
	if !ok || len(locs) != 1 || locs[0].Path != "main.py" || locs[0].Line != 1 {
		t.Fatalf("Definition = (%+v, %v), want main.py:1", locs, ok)
	}
	diags, cov := pool.Diagnostics(context.Background(), "main.py", src)
	if cov != CoverageComplete || len(diags) != 1 || diags[0].Line != 3 {
		t.Fatalf("Diagnostics = (%+v, %q), want 1 diag at line 3", diags, cov)
	}
}

func TestEnginePrepassAndOnDemandToolsComposeCleanly(t *testing.T) {
	dir := t.TempDir()
	writeTempFile(t, dir, "go.mod", "module example.com/demo\n\ngo 1.24\n")
	writeTempFile(t, dir, "calc.go", "package demo\n\nfunc Add(a, b int) int { return a + b }\n")

	reader := memReader{
		files: map[string]string{
			"calc.go": "package demo\n\nfunc Add(a, b int) int { return a + b }\n",
		},
	}
	cfg := config.DefaultGrounding()
	cfg.LSP = config.GroundingOff
	eng := NewVerifier(cfg, Options{
		WorktreeRoot: dir,
		Reader:       reader,
		LookPath:     exec.LookPath,
	})
	defer eng.Close()

	claim := ClaimInput{
		Path:      "calc.go",
		Line:      3,
		Title:     "`Add` does not exist",
		Rationale: "Calling `Add` will cause a compile error.",
	}
	snap := eng.Prepass(context.Background(), []string{"calc.go"}, reader.files, []ClaimInput{claim})
	if snap.Digest == "" || snap.Digest == "grounding:off" {
		t.Fatalf("unexpected digest: %q", snap.Digest)
	}
	if snap.CoverageBy[LangGo] != CoverageComplete {
		t.Fatalf("Go coverage = %q, want complete", snap.CoverageBy[LangGo])
	}
	symOut := eng.ResolveSymbolTool(context.Background(), "Add", "calc.go")
	if !strings.Contains(symOut, "calc.go:3") {
		t.Fatalf("ResolveSymbolTool = %q, want calc.go:3", symOut)
	}
	typeOut := eng.CheckTypesTool(context.Background(), []string{"calc.go"})
	if !strings.Contains(typeOut, "coverage=complete") {
		t.Fatalf("CheckTypesTool = %q, want coverage=complete", typeOut)
	}
}

// TestFakeLSPServerHelperProcess acts as a minimal JSON-RPC stdio LSP server
// when spawned by TestLSPPoolSkipsUntrustedJavaServerAndRunsFakeStdioLSP.
func TestFakeLSPServerHelperProcess(t *testing.T) {
	root := os.Getenv("NITPICK_FAKE_LSP_ROOT")
	if root == "" {
		return
	}
	br := bufio.NewReader(os.Stdin)
	writeMsg := func(msg any) {
		raw, _ := json.Marshal(msg)
		_, _ = fmt.Fprintf(os.Stdout, "Content-Length: %d\r\n\r\n%s", len(raw), raw)
	}
	for {
		payload, err := readLSPFrame(br)
		if err != nil {
			if errors.Is(err, io.EOF) {
				os.Exit(0)
			}
			os.Exit(1)
		}
		var env rpcEnvelope
		if json.Unmarshal(payload, &env) != nil {
			continue
		}
		switch env.Method {
		case "initialize":
			writeMsg(map[string]any{"jsonrpc": "2.0", "id": *env.ID, "result": map[string]any{"capabilities": map[string]any{}}})
		case "initialized":
			// Exercise server->client workspace/configuration request handling.
			writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"id":      999,
				"method":  "workspace/configuration",
				"params":  map[string]any{"items": []map[string]any{{"section": "python"}}},
			})
		case "textDocument/didOpen":
			// Slight delay verifies Diagnostics() waits for initial publishDiagnostics.
			time.Sleep(40 * time.Millisecond)
			writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"method":  "textDocument/publishDiagnostics",
				"params": map[string]any{
					"uri": pathToFileURI(filepath.Join(root, "main.py")),
					"diagnostics": []map[string]any{{
						"range":    map[string]any{"start": map[string]any{"line": 2, "character": 0}, "end": map[string]any{"line": 2, "character": 12}},
						"severity": 1,
						"message":  "argument type mismatch",
					}},
				},
			})
		case "textDocument/hover":
			writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"id":      *env.ID,
				"result":  map[string]any{"contents": map[string]any{"kind": "plaintext", "value": "def safe_urlopen(url: str) -> str"}},
			})
		case "textDocument/definition":
			writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"id":      *env.ID,
				"result": []map[string]any{{
					"uri":   pathToFileURI(filepath.Join(root, "main.py")),
					"range": map[string]any{"start": map[string]any{"line": 0, "character": 4}, "end": map[string]any{"line": 0, "character": 16}},
				}},
			})
		case "textDocument/references":
			writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"id":      *env.ID,
				"result": []map[string]any{{
					"uri":   pathToFileURI(filepath.Join(root, "main.py")),
					"range": map[string]any{"start": map[string]any{"line": 2, "character": 0}, "end": map[string]any{"line": 2, "character": 12}},
				}},
			})
		case "textDocument/implementation":
			writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"id":      *env.ID,
				"result": []map[string]any{{
					"uri":   pathToFileURI(filepath.Join(root, "main.py")),
					"range": map[string]any{"start": map[string]any{"line": 4, "character": 6}, "end": map[string]any{"line": 4, "character": 18}},
				}},
			})
		case "shutdown":
			writeMsg(map[string]any{"jsonrpc": "2.0", "id": *env.ID, "result": nil})
		case "exit":
			os.Exit(0)
		}
	}
}

func writeTempFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	full := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", full, err)
	}
	if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", full, err)
	}
}

func writeFakeScript(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o700); err != nil {
		t.Fatalf("write script %s: %v", name, err)
	}
	return p
}
