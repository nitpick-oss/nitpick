package grounding

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nitpick-oss/nitpick/internal/config"
)

func TestGoTypeAnalyzerChecksInRepoTypesPrintfUnreachableAndStubsThirdParty(t *testing.T) {
	dir := t.TempDir()
	writeTempFile(t, dir, "go.mod", "module example.com/demo\n\ngo 1.24\n")
	writeTempFile(t, dir, "iface/iface.go", `package iface
type Runner interface {
	Run(name string) error
}
`)
	writeTempFile(t, dir, "app/app.go", `package app

import (
	"fmt"
	"example.com/demo/iface"
	"github.com/missing/thirdparty"
)

type Worker struct{}

func (w *Worker) Run(name string) error {
	_ = thirdparty.Anything()
	return nil
}

func Helper(a, b int) int {
	return a + b
}

func Broken(r iface.Runner) int {
	_ = fmt.Sprintf("%s %d", "only-one")
	_ = Helper(1)
	return 1
	x := 2
	return x
}
`)

	analyzer := NewGoTypeAnalyzer(dir, nil, 10*time.Second)
	rep := analyzer.CheckFiles(context.Background(), []string{"app/app.go"}, nil)
	if rep.Coverage != CoverageInRepoComplete {
		t.Fatalf("Coverage = %q, want %q (reason=%q)", rep.Coverage, CoverageInRepoComplete, rep.Reason)
	}

	codes := map[string]bool{}
	for _, d := range rep.Diagnostics {
		codes[d.Code] = true
		if strings.Contains(d.Message, "thirdparty") {
			t.Fatalf("stubbed third-party import leaked into diagnostic: %+v", d)
		}
	}
	for _, want := range []string{"printf", "unreachable", "typecheck"} {
		if !codes[want] {
			t.Fatalf("expected diagnostic code %q in %+v", want, rep.Diagnostics)
		}
	}

	defs := analyzer.ResolveDefinition(context.Background(), "Helper", "app/app.go", 22, nil)
	if len(defs) == 0 || defs[0].Source != "go/types" || defs[0].Path != "app/app.go" || defs[0].Line != 16 {
		t.Fatalf("ResolveDefinition(Helper) = %+v, want go/types app/app.go:16", defs)
	}

	impls, req := analyzer.FindImplementations(context.Background(), "Runner", "iface/iface.go", nil)
	if len(req) != 1 || req[0] != "Run" {
		t.Fatalf("required methods = %v, want [Run]", req)
	}
	if len(impls) != 1 || impls[0].TypeName != "Worker" {
		t.Fatalf("FindImplementations(Runner) = %+v, want Worker", impls)
	}
}

func TestBundledASTChecksCatchSyntaxUnreachableOverrideAndCallsiteArity(t *testing.T) {
	baseFiles := map[string]string{
		"pkg/base.py": `class BaseClient:
    def fetch(self, url, timeout=5):
        return url
`,
		"pkg/child.py": `from pkg.base import BaseClient

class ChildClient(BaseClient):
    def fetch(self, url, timeout=5):
        return url
`,
		"pkg/util.py": `def compute(x, y):
    return x + y
`,
		"pkg/caller.py": `from pkg.util import compute

def run():
    return compute(1, 2)
`,
		"pkg/broken.py": "def ok():\n    return 1\n",
		"web/sub.js": `class Base { constructor(a) {} }
class Sub extends Base { constructor(a, b, c) { super(a); } }
`,
	}
	headFiles := map[string]string{
		"pkg/base.py": baseFiles["pkg/base.py"],
		"pkg/child.py": `from pkg.base import BaseClient

class ChildClient(BaseClient):
    def fetch(self, url, timeout, extra_required):
        return url
`,
		"pkg/util.py": baseFiles["pkg/util.py"],
		"pkg/caller.py": `from pkg.util import compute

def run():
    a = compute(1, unknown_kw=2)
    return a
    dead = 42
`,
		"pkg/broken.py":      "def ok(\n    return 1\n",
		"web/sub.js":         baseFiles["web/sub.js"],
		"dist/bundle.min.js": strings.Repeat("function a(x){return x}", 80),
	}

	reader := baseMemReader{memReader: memReader{files: headFiles}, base: baseFiles}
	cfg := config.DefaultGrounding()
	cfg.LSP = config.GroundingOff
	cfg.Typecheck = config.GroundingOff
	v := NewVerifier(cfg, Options{Reader: reader, BaseReader: reader, CacheDir: t.TempDir()})
	defer v.Close()

	changed := []string{"pkg/child.py", "pkg/caller.py", "pkg/broken.py", "web/sub.js", "dist/bundle.min.js"}
	changedLines := map[string]map[int]bool{
		"pkg/child.py":       {4: true},
		"pkg/caller.py":      {4: true, 5: true, 6: true},
		"pkg/broken.py":      {1: true, 2: true},
		"web/sub.js":         {2: true},
		"dist/bundle.min.js": {1: true},
	}
	brief := v.AnalyzeImpactWithLines(context.Background(), changed, headFiles, changedLines)

	kinds := map[string]bool{}
	for _, d := range brief.Defects {
		kinds[d.Kind] = true
		if d.Path == "web/sub.js" || d.Path == "dist/bundle.min.js" {
			t.Fatalf("unexpected false defect on %s: %+v", d.Path, d)
		}
	}
	for _, want := range []string{"incompatible_override", "callsite_arity_mismatch", "unreachable_code", "syntax_error"} {
		if !kinds[want] {
			t.Fatalf("missing expected defect kind %q in %+v", want, brief.Defects)
		}
	}
	if len(brief.CalleeSignatures) == 0 || !strings.Contains(brief.CalleeSignatures[0], "pkg/util.py:1") {
		t.Fatalf("expected prefetched callee signature for pkg/util.py:1, got %+v", brief.CalleeSignatures)
	}
}

func TestScopedBindingsBarrelsAndWorkspaceTSConfigResolve(t *testing.T) {
	files := map[string]string{
		"packages/tsconfig/base.json": `{"compilerOptions":{"baseUrl":".","paths":{"@lib/*":["packages/lib/*"]}}}`,
		"apps/web/tsconfig.json":      `{"extends":"@acme/tsconfig/base.json"}`,
		"packages/lib/index.ts":       `export { AuthClient } from "./auth";`,
		"packages/lib/auth.ts": `export class AuthClient {
  verifyToken(token: string, strict: boolean): boolean {
    return token.length > 0 && strict;
  }
}
`,
		"apps/web/handler.ts": `import { AuthClient } from "@lib/index";

export function handle(raw: string) {
  const client = new AuthClient();
  return client.verifyToken(raw);
}
`,
	}
	reader := baseMemReader{
		memReader: memReader{files: files},
		base: map[string]string{
			"apps/web/handler.ts": "export function handle(raw: string) { return false; }\n",
		},
	}
	cfg := config.DefaultGrounding()
	cfg.LSP = config.GroundingOff
	cfg.Typecheck = config.GroundingOff
	v := NewVerifier(cfg, Options{Reader: reader, BaseReader: reader, CacheDir: t.TempDir()})
	defer v.Close()

	brief := v.AnalyzeImpactWithLines(
		context.Background(),
		[]string{"apps/web/handler.ts"},
		files,
		map[string]map[int]bool{"apps/web/handler.ts": {4: true, 5: true}},
	)
	foundArity := false
	for _, d := range brief.Defects {
		if d.Kind == "callsite_arity_mismatch" && strings.Contains(d.Detail, "verifyToken") {
			foundArity = true
		}
	}
	if !foundArity {
		t.Fatalf("expected scoped barrel callsite_arity_mismatch for AuthClient.verifyToken, got defects=%+v callees=%+v", brief.Defects, brief.CalleeSignatures)
	}
}

func TestEvaluateOverridesInRepoCompleteStrictTwoPartRefutation(t *testing.T) {
	// Rule 10 guard: in_repo_complete may refute a false missing-method claim
	// only when the owning in-repo file parsed cleanly and matched the receiver.
	// Third-party/unresolved symbols and syntax-broken files must never refute.
	snap := &Snapshot{
		CoverageBy: map[Language]Coverage{
			LangJava: CoverageInRepoComplete,
		},
		CleanFiles: map[string]bool{
			"src/KeyStore.java": true,
		},
		Symbols: map[string][]SymbolDef{
			"KeyStore.getProvider": {{
				Name:      "getProvider",
				Receiver:  "KeyStore",
				Path:      "src/KeyStore.java",
				Line:      42,
				Signature: "public Provider getProvider()",
				Source:    "tree-sitter",
			}},
		},
	}

	inRepo := EvaluateOverrides(snap, ClaimInput{
		Path:  "src/App.java",
		Line:  10,
		Title: "Compile error: KeyStore.getProvider does not exist",
	})
	if inRepo.Kind != OverrideRefute {
		t.Fatalf("in-repo clean symbol should refute false missing-method claim, got %+v", inRepo)
	}

	// Third-party symbol absent from snap.Symbols must not refute.
	external := EvaluateOverrides(snap, ClaimInput{
		Path:  "src/App.java",
		Line:  12,
		Title: "Compile error: ExternalLib.missingMethod does not exist",
	})
	if external.Kind != OverrideNone {
		t.Fatalf("external unresolved symbol must never auto-refute, got %+v", external)
	}

	// Unclean (syntax-error) owning file must not refute.
	snap.CleanFiles["src/KeyStore.java"] = false
	dirty := EvaluateOverrides(snap, ClaimInput{
		Path:  "src/App.java",
		Line:  10,
		Title: "Compile error: KeyStore.getProvider does not exist",
	})
	if dirty.Kind != OverrideNone {
		t.Fatalf("syntax-error owning file must never auto-refute, got %+v", dirty)
	}
}
