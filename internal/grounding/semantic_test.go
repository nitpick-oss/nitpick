package grounding

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/config"
)

type baseMemReader struct {
	memReader
	base map[string]string
}

func (b baseMemReader) ReadBaseFile(_ context.Context, path string) ([]byte, error) {
	if s, ok := b.base[path]; ok {
		return []byte(s), nil
	}
	return nil, context.Canceled
}

func TestExtractSymbolsCoversCSharpAndRust(t *testing.T) {
	csSrc := `namespace Auth {
  public interface ITokenValidator {
    bool Validate(string token);
  }
  public class JwtValidator : ITokenValidator {
    public bool Validate(string token) { return token.Length > 0; }
  }
}
`
	csFI, err := ExtractFileIndex("Auth/JwtValidator.cs", []byte(csSrc))
	if err != nil || csFI == nil {
		t.Fatalf("ExtractFileIndex(C#): %v", err)
	}
	if len(csFI.TypeImpls) == 0 || csFI.TypeImpls[0].TypeName != "JwtValidator" || csFI.TypeImpls[0].Implements != "ITokenValidator" {
		t.Fatalf("C# TypeImpls = %+v, want JwtValidator -> ITokenValidator", csFI.TypeImpls)
	}

	rsSrc := `pub trait Fetcher {
    fn fetch(&self, url: &str) -> Result<String, ()>;
}
pub struct HttpFetcher;
impl Fetcher for HttpFetcher {
    fn fetch(&self, url: &str) -> Result<String, ()> {
        Ok(url.to_string())
    }
}
`
	rsFI, err := ExtractFileIndex("src/fetcher.rs", []byte(rsSrc))
	if err != nil || rsFI == nil {
		t.Fatalf("ExtractFileIndex(Rust): %v", err)
	}
	if len(rsFI.TypeImpls) == 0 || rsFI.TypeImpls[0].TypeName != "HttpFetcher" || rsFI.TypeImpls[0].Implements != "Fetcher" {
		t.Fatalf("Rust TypeImpls = %+v, want HttpFetcher -> Fetcher", rsFI.TypeImpls)
	}
}

func TestDiskCachePersistsAndReloadsByContentSHA(t *testing.T) {
	dir := t.TempDir()
	cache := NewDiskCache(dir, 1<<20)
	src := []byte("def safe_urlopen(url):\n    validate_ip(url)\n    return fetch(url)\n")

	idx1 := NewSymbolIndexWithCache(nil, cache)
	fi1 := idx1.IndexContentFull("sentry/net.py", src)
	if fi1 == nil || len(fi1.Symbols) == 0 {
		t.Fatalf("expected parsed FileIndex, got %+v", fi1)
	}

	// Reload from disk under a different path with identical bytes.
	reloaded, ok := cache.Get(fi1.ContentSHA)
	if !ok || reloaded == nil || len(reloaded.Symbols) != len(fi1.Symbols) {
		t.Fatalf("disk cache miss or mismatch: ok=%v reloaded=%+v", ok, reloaded)
	}
	idx2 := NewSymbolIndexWithCache(nil, cache)
	fi2 := idx2.IndexContentFull("copy/net.py", src)
	if fi2 == nil || fi2.Symbols[0].Path != "copy/net.py" {
		t.Fatalf("rebound path = %+v, want copy/net.py", fi2)
	}
}

func TestGotoDefinitionFollowsImportsAndReturnsImplementationBody(t *testing.T) {
	reader := memReader{
		files: map[string]string{
			"sentry/webhook.py": "from sentry.net import safe_urlopen\n\ndef send(url):\n    return safe_urlopen(url)\n",
			"sentry/net.py":     "def safe_urlopen(url, timeout=30):\n    validate_ip_address(url)\n    return raw_open(url, timeout=timeout)\n",
			"tsconfig.json":     `{"compilerOptions":{"baseUrl":".","paths":{"@/*":["src/*"]}}}`,
			"src/pages/home.ts": "import { verifySession } from '@/lib/auth';\nexport function load() { return verifySession(); }\n",
			"src/lib/auth.ts":   "export function verifySession(): boolean {\n  return checkCookie();\n}\n",
		},
	}
	cfg := config.DefaultGrounding()
	cfg.LSP = config.GroundingOff
	cfg.Typecheck = config.GroundingOff
	v := NewVerifier(cfg, Options{Reader: reader, CacheDir: t.TempDir()})
	defer v.Close()

	pyOut := v.GotoDefinitionTool(context.Background(), "safe_urlopen", "sentry/webhook.py", 4)
	if !strings.Contains(pyOut, "sentry/net.py:1") || !strings.Contains(pyOut, "validate_ip_address(url)") {
		t.Fatalf("GotoDefinitionTool(Python) = %q, want sentry/net.py:1 and body", pyOut)
	}

	tsOut := v.GotoDefinitionTool(context.Background(), "verifySession", "src/pages/home.ts", 2)
	if !strings.Contains(tsOut, "src/lib/auth.ts:1") || !strings.Contains(tsOut, "checkCookie()") {
		t.Fatalf("GotoDefinitionTool(TS alias) = %q, want src/lib/auth.ts:1 and body", tsOut)
	}
}

func TestFindReferencesFiltersCommentsAndReportsArgCounts(t *testing.T) {
	reader := memReader{
		files: map[string]string{
			"store/db.go":  "package store\nfunc ProvideAnonDBStore(a, b, c int) {}\n",
			"wire/wire.go": "package wire\n// ProvideAnonDBStore(1) in comment must be ignored\nfunc Init() {\n\tProvideAnonDBStore(1, 2)\n}\n",
		},
	}
	cfg := config.DefaultGrounding()
	cfg.LSP = config.GroundingOff
	cfg.Typecheck = config.GroundingOff
	v := NewVerifier(cfg, Options{Reader: reader, CacheDir: t.TempDir()})
	defer v.Close()

	out := v.FindReferencesTool(context.Background(), "ProvideAnonDBStore", "store/db.go")
	if !strings.Contains(out, "wire/wire.go:4") || !strings.Contains(out, "[args=2]") {
		t.Fatalf("FindReferencesTool = %q, want wire/wire.go:4 [args=2]", out)
	}
	if strings.Contains(out, "wire/wire.go:2") {
		t.Fatalf("FindReferencesTool matched a comment line: %q", out)
	}
}

func TestFindImplementationsDetectsMissingAbstractMethods(t *testing.T) {
	reader := memReader{
		files: map[string]string{
			"common/CryptoProvider.java": "public interface CryptoProvider {\n  String name();\n  int order();\n}\n",
			"client/OldProvider.java":    "public class OldProvider implements CryptoProvider {\n  public String name() { return \"old\"; }\n}\n",
			"client/NewProvider.java":    "public class NewProvider implements CryptoProvider {\n  public String name() { return \"new\"; }\n  public int order() { return 100; }\n}\n",
		},
	}
	cfg := config.DefaultGrounding()
	cfg.LSP = config.GroundingOff
	cfg.Typecheck = config.GroundingOff
	v := NewVerifier(cfg, Options{Reader: reader, CacheDir: t.TempDir()})
	defer v.Close()

	out := v.FindImplementationsTool(context.Background(), "CryptoProvider", "common/CryptoProvider.java")
	if !strings.Contains(out, "OldProvider") || !strings.Contains(out, "MISSING required method(s): order") {
		t.Fatalf("FindImplementationsTool = %q, want OldProvider missing order", out)
	}
	if strings.Contains(out, "NewProvider (concrete) at client/NewProvider.java:1 — MISSING") {
		t.Fatalf("FindImplementationsTool falsely flagged NewProvider: %q", out)
	}
}

func TestAnalyzeImpactDetectsAllThreeZeroFPStructuralChecks(t *testing.T) {
	baseFiles := map[string]string{
		"app/models/optimized_image.rb": "class OptimizedImage\n  def self.downsize(from, to, max_size, opts = {})\n    true\n  end\nend\n",
		"store/db.go":                   "package store\nfunc ProvideAnonDBStore(a int, b int) {}\n",
		"common/CryptoProvider.java":    "public interface CryptoProvider {\n  String name();\n}\n",
		"util/Overload.java":            "public class Overload {\n  public void send(String a) {}\n}\n",
	}
	headFiles := map[string]string{
		"app/models/optimized_image.rb": "class OptimizedImage\n  def self.downsize(from, to, max_size, opts = {})\n    true\n  end\n  def self.downsize(from, to, w, h, opts = {})\n    false\n  end\nend\n",
		"store/db.go":                   "package store\nfunc ProvideAnonDBStore(a int, b int, limit int64) {}\n",
		"wire/wire.go":                  "package wire\nfunc Init() {\n\tProvideAnonDBStore(1, 2)\n}\n",
		"common/CryptoProvider.java":    "public interface CryptoProvider {\n  String name();\n  int order();\n}\n",
		"client/OldProvider.java":       "public class OldProvider implements CryptoProvider {\n  public String name() { return \"old\"; }\n}\n",
		"util/Overload.java":            "public class Overload {\n  public void send(String a) {}\n  public void send(String a, int b) {}\n}\n",
	}

	reader := baseMemReader{memReader: memReader{files: headFiles}, base: baseFiles}
	cfg := config.DefaultGrounding()
	cfg.LSP = config.GroundingOff
	cfg.Typecheck = config.GroundingOff
	v := NewVerifier(cfg, Options{Reader: reader, BaseReader: reader, CacheDir: t.TempDir()})
	defer v.Close()

	changed := []string{
		"app/models/optimized_image.rb",
		"store/db.go",
		"common/CryptoProvider.java",
		"util/Overload.java",
	}
	brief := v.AnalyzeImpact(context.Background(), changed, headFiles)

	kinds := map[string]bool{}
	for _, d := range brief.Defects {
		kinds[d.Kind] = true
		if d.Path == "util/Overload.java" {
			t.Fatalf("valid Java overload falsely flagged as defect: %+v", d)
		}
	}
	for _, want := range []string{"duplicate_definition", "arity_mismatch", "missing_interface_method"} {
		if !kinds[want] {
			t.Fatalf("missing expected defect kind %q in %+v", want, brief.Defects)
		}
	}
	rendered := FormatImpactBrief(brief, nil)
	if !strings.Contains(rendered, "Semantic Impact Brief") || !strings.Contains(rendered, "ProvideAnonDBStore") || !strings.Contains(rendered, "OldProvider") {
		t.Fatalf("unexpected FormatImpactBrief output:\n%s", rendered)
	}
	if empty := FormatImpactBrief(brief, []string{"unrelated/file.go"}); empty != "" {
		t.Fatalf("expected empty filtered brief for unrelated file, got %q", empty)
	}
}

func TestAnalyzeImpactIgnoresDuplicateObjectLiteralMethodsInTS(t *testing.T) {
	// Rule 9 guard: separate useMutation({ onError() {} }) object literals in TS
	// must never collide as duplicate_definition defects.
	src := `export function useFirst() {
  return useMutation({ onError(err: Error) { console.error(err); } });
}
export function useSecond() {
  return useMutation({ onError(err: Error) { console.error(err); } });
}
`
	reader := baseMemReader{
		memReader: memReader{files: map[string]string{"hooks/queries.ts": src}},
		base:      map[string]string{"hooks/queries.ts": "export function useFirst() {}\n"},
	}
	cfg := config.DefaultGrounding()
	cfg.LSP = config.GroundingOff
	cfg.Typecheck = config.GroundingOff
	v := NewVerifier(cfg, Options{Reader: reader, BaseReader: reader, CacheDir: t.TempDir()})
	defer v.Close()

	brief := v.AnalyzeImpact(context.Background(), []string{"hooks/queries.ts"}, reader.files)
	if len(brief.Defects) != 0 {
		t.Fatalf("object-literal onError methods falsely flagged as defects: %+v", brief.Defects)
	}
}

func TestAnalyzeImpactIgnoresGoSubsetInterfaceImplementer(t *testing.T) {
	// Rule 9 guard (grafana#76186): adding FromContext to Logger must flag
	// BrokenLogger (which implemented all base Logger methods) while ignoring
	// TestPrettyLogger (which only implemented the subset PrettyLogger interface).
	baseFiles := map[string]string{
		"pkg/log/ifaces.go": `package log
type PrettyLogger interface {
	Info(msg string)
	Error(msg string)
}
type Logger interface {
	Debug(msg string)
	Info(msg string)
	Warn(msg string)
	Error(msg string)
}
`,
		"pkg/log/fake.go": `package log
type TestPrettyLogger struct{}
func (t *TestPrettyLogger) Info(msg string) {}
func (t *TestPrettyLogger) Error(msg string) {}

type BrokenLogger struct{}
func (b *BrokenLogger) Debug(msg string) {}
func (b *BrokenLogger) Info(msg string) {}
func (b *BrokenLogger) Warn(msg string) {}
func (b *BrokenLogger) Error(msg string) {}
`,
	}
	headFiles := map[string]string{
		"pkg/log/ifaces.go": `package log
type PrettyLogger interface {
	Info(msg string)
	Error(msg string)
}
type Logger interface {
	Debug(msg string)
	Info(msg string)
	Warn(msg string)
	Error(msg string)
	FromContext(ctx any) Logger
}
`,
		"pkg/log/fake.go": baseFiles["pkg/log/fake.go"],
	}

	reader := baseMemReader{memReader: memReader{files: headFiles}, base: baseFiles}
	cfg := config.DefaultGrounding()
	cfg.LSP = config.GroundingOff
	cfg.Typecheck = config.GroundingOff
	v := NewVerifier(cfg, Options{Reader: reader, BaseReader: reader, CacheDir: t.TempDir()})
	defer v.Close()

	brief := v.AnalyzeImpact(context.Background(), []string{"pkg/log/ifaces.go"}, headFiles)
	if len(brief.Defects) != 1 {
		t.Fatalf("expected exactly 1 defect for BrokenLogger, got %+v", brief.Defects)
	}
	d := brief.Defects[0]
	if !strings.Contains(d.Detail, "BrokenLogger") {
		t.Fatalf("expected BrokenLogger in defect detail, got %q", d.Detail)
	}
	if strings.Contains(d.Detail, "TestPrettyLogger") {
		t.Fatalf("subset interface implementer TestPrettyLogger falsely flagged: %q", d.Detail)
	}
}

func TestIsEnvNoiseDiagnosticAndAnalyzeImpactWithLinesFiltersNoise(t *testing.T) {
	// Rule 9 guard: missing-dep cascades and unchanged-line diagnostics must be
	// excluded from ImpactBrief and EvaluateOverrides while real changed-line
	// diagnostics surface to generation and overrides.
	dir := t.TempDir()
	writeTempFile(t, dir, "app.py", "import missing_pkg\nx: int = 'bad'\ny: int = 'also_bad'\n")
	writeTempFile(t, dir, ".venv/bin/python", "#!/bin/sh\nexit 0\n")
	if err := os.Chmod(filepath.Join(dir, ".venv/bin/python"), 0o700); err != nil {
		t.Fatalf("chmod venv python: %v", err)
	}

	var gotArgsPath = filepath.Join(dir, "pyright-args.txt")
	fakePyright := writeFakeScript(t, dir, "pyright", `#!/bin/sh
echo "$@" > "`+gotArgsPath+`"
cat <<'EOF'
{"generalDiagnostics":[
  {"file":"`+filepath.Join(dir, "app.py")+`","severity":"error","rule":"reportAssignmentType","message":"Type str is not assignable to int","range":{"start":{"line":1,"character":9},"end":{"line":1,"character":14}}},
  {"file":"`+filepath.Join(dir, "app.py")+`","severity":"error","rule":"reportAssignmentType","message":"Unchanged line error","range":{"start":{"line":20,"character":0},"end":{"line":20,"character":5}}}
]}
EOF
`)
	look := func(name string) (string, error) {
		if name == "pyright" {
			return fakePyright, nil
		}
		return "", errors.New("not found")
	}

	cfg := config.DefaultGrounding()
	cfg.LSP = config.GroundingOff
	v := NewVerifier(cfg, Options{
		WorktreeRoot: dir,
		LookPath:     look,
		CacheDir:     t.TempDir(),
	})
	defer v.Close()

	changedLines := map[string]map[int]bool{
		"app.py": {2: true},
	}
	brief := v.AnalyzeImpactWithLines(context.Background(), []string{"app.py"}, nil, changedLines)
	if len(brief.TypeDiagnostics) != 1 {
		t.Fatalf("expected 1 changed-line complete diagnostic, got %+v", brief.TypeDiagnostics)
	}
	if brief.TypeDiagnostics[0].Line != 2 || brief.TypeDiagnostics[0].Code != "reportAssignmentType" {
		t.Fatalf("unexpected diagnostic: %+v", brief.TypeDiagnostics[0])
	}
	rendered := FormatImpactBrief(brief, nil)
	if !strings.Contains(rendered, "Typechecker diagnostics on changed lines") || !strings.Contains(rendered, "app.py:2") {
		t.Fatalf("expected changed-line type diagnostic in brief:\n%s", rendered)
	}
	argsRaw, err := os.ReadFile(gotArgsPath)
	if err != nil || !strings.Contains(string(argsRaw), "--pythonpath") {
		t.Fatalf("expected pyright to auto-detect .venv --pythonpath, got %q (err=%v)", string(argsRaw), err)
	}

	// Rule 10 guard: partial coverage reports (missing third-party deps on bare
	// checkouts) must not inject noisy diagnostics into the generation ImpactBrief.
	partialFiltered := filterDiffTypeDiagnostics([]TypecheckReport{{
		Tool:     "tsc",
		Language: LangTypeScript,
		Coverage: CoveragePartial,
		Diagnostics: []Diagnostic{{
			Tool:     "tsc",
			Path:     "app.ts",
			Line:     2,
			Severity: "error",
			Code:     "TS2353",
			Message:  "Object literal may only specify known properties",
		}},
	}}, map[string]map[int]bool{"app.ts": {2: true}})
	if len(partialFiltered) != 0 {
		t.Fatalf("partial coverage diagnostics must be withheld from generation brief, got %+v", partialFiltered)
	}

	// Verify EvaluateOverrides ignores env-noise diagnostics even on the exact line.
	snap := &Snapshot{
		CoverageBy: map[Language]Coverage{LangPython: CoveragePartial},
		Diagnostics: map[string][]Diagnostic{
			"app.py": {
				{Tool: "pyright", Path: "app.py", Line: 1, Severity: "error", Code: "reportMissingImports", Message: "Import could not be resolved"},
				{Tool: "pyright", Path: "app.py", Line: 12, Severity: "error", Code: "reportAssignmentType", Message: "Type str is not assignable to int"},
			},
		},
	}
	noiseDec := EvaluateOverrides(snap, ClaimInput{Path: "app.py", Line: 1, Title: "Type error on missing import"})
	if noiseDec.Kind != OverrideNone {
		t.Fatalf("env-noise diagnostic must not trigger override, got %+v", noiseDec)
	}
	realDec := EvaluateOverrides(snap, ClaimInput{Path: "app.py", Line: 12, Title: "Type mismatch assigning str to int"})
	if realDec.Kind != OverrideFloorProven {
		t.Fatalf("real type diagnostic should floor proven, got %+v", realDec)
	}
}

func TestLSPToolsWorkWithoutLineHintAndUseReferencesAndImplementation(t *testing.T) {
	dir := t.TempDir()
	pySrc := `def safe_urlopen(url: str) -> str:
    return url
safe_urlopen("https://example.com")
class BaseClient:
    pass
class ConcreteClient(BaseClient):
    pass
`
	writeTempFile(t, dir, "main.py", pySrc)
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	t.Setenv("NITPICK_FAKE_LSP_ROOT", dir)

	cfg := config.DefaultGrounding()
	cfg.Typecheck = config.GroundingOff
	v := NewVerifier(cfg, Options{
		WorktreeRoot: dir,
		Reader:       memReader{files: map[string]string{"main.py": pySrc}},
		CacheDir:     t.TempDir(),
		LookPath:     func(string) (string, error) { return exe, nil },
		LSPSpecs: map[Language]LSPServerSpec{
			LangPython: {
				Name:   "fake-py-lsp",
				Binary: "fake-py-lsp",
				Args:   []string{"-test.run=TestFakeLSPServerHelperProcess"},
			},
		},
	})
	defer v.Close()

	// Line-less GotoDefinition should still hit external LSP via findSymbolPosition.
	gotDef := v.GotoDefinitionTool(context.Background(), "safe_urlopen", "main.py", 0)
	if !strings.Contains(gotDef, "[lsp]") || !strings.Contains(gotDef, "main.py:1") {
		t.Fatalf("line-less GotoDefinitionTool did not use LSP:\n%s", gotDef)
	}
	// Diagnostics should wait for initial async publishDiagnostics notification.
	diagOut := v.CheckTypesTool(context.Background(), []string{"main.py"})
	if !strings.Contains(diagOut, "argument type mismatch") {
		t.Fatalf("CheckTypesTool missed async publishDiagnostics:\n%s", diagOut)
	}
	// FindReferencesTool should use external LSP references + AST enrichment.
	refOut := v.FindReferencesTool(context.Background(), "safe_urlopen", "main.py")
	if !strings.Contains(refOut, "main.py:3") || !strings.Contains(refOut, "[args=1]") {
		t.Fatalf("FindReferencesTool unexpected output:\n%s", refOut)
	}
	// FindImplementationsTool should use external LSP textDocument/implementation.
	implOut := v.FindImplementationsTool(context.Background(), "BaseClient", "main.py")
	if !strings.Contains(implOut, "ConcreteClient") {
		t.Fatalf("FindImplementationsTool unexpected output:\n%s", implOut)
	}
}
