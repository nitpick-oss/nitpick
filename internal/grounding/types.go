// Package grounding provides an in-process pure-Go built-in LSP (symbol,
// import, call-site, and implementation resolution backed by gotreesitter and
// a persistent blob-SHA cache), optional external stdio LSP enrichment, and
// flag-isolated CLI typechecking.
package grounding

import (
	"context"
	"path"
	"strings"
)

// Language identifies a source language supported by deterministic grounding.
type Language string

// Supported grounding languages.
const (
	LangGo         Language = "go"
	LangTypeScript Language = "typescript"
	LangJavaScript Language = "javascript"
	LangPython     Language = "python"
	LangJava       Language = "java"
	LangRuby       Language = "ruby"
	LangCSharp     Language = "csharp"
	LangRust       Language = "rust"
	LangUnknown    Language = ""
)

// DetectLanguage maps a repository-relative file path to its Language.
func DetectLanguage(filePath string) Language {
	ext := strings.ToLower(path.Ext(strings.TrimSpace(filePath)))
	switch ext {
	case ".go":
		return LangGo
	case ".ts", ".tsx", ".mts", ".cts":
		return LangTypeScript
	case ".js", ".jsx", ".mjs", ".cjs":
		return LangJavaScript
	case ".py", ".pyi":
		return LangPython
	case ".java":
		return LangJava
	case ".rb", ".rake":
		return LangRuby
	case ".cs":
		return LangCSharp
	case ".rs":
		return LangRust
	default:
		return LangUnknown
	}
}

// IsTestPath reports whether filePath belongs to a test suite or fixture file.
func IsTestPath(filePath string) bool {
	lower := strings.ToLower(strings.TrimPrefix(path.Clean(strings.ReplaceAll(filePath, "\\", "/")), "./"))
	wrapped := "/" + lower
	for _, seg := range []string{"/tests/", "/test/", "/spec/", "/__tests__/", "/__fixtures__/", "/fixtures/"} {
		if strings.Contains(wrapped, seg) {
			return true
		}
	}
	for _, suffix := range []string{
		"_test.go", "_test.py", "_spec.rb", "_spec.js", "_spec.ts",
		".test.js", ".test.jsx", ".test.ts", ".test.tsx",
		".spec.js", ".spec.jsx", ".spec.ts", ".spec.tsx",
		"test.java", "tests.java", "it.java",
		"tests.cs", "test.cs", "_test.rs",
	} {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	base := path.Base(lower)
	return strings.HasPrefix(base, "test_") && strings.HasSuffix(base, ".py")
}

// Coverage reports how complete a deterministic checker run was, so callers
// never treat an incomplete or skipped run as proof that no defect exists.
type Coverage string

// Supported coverage levels.
const (
	// CoverageComplete means the checker ran cleanly with full dependency and
	// type visibility over the target files.
	CoverageComplete Coverage = "complete"

	// CoverageInRepoComplete means the bundled pure-Go engine parsed and checked
	// all in-repo declarations and inheritance edges cleanly, while third-party
	// external packages remain partial. Claims about in-repo missing symbols or
	// signatures may be refuted; third-party claims must never be auto-refuted.
	CoverageInRepoComplete Coverage = "in_repo_complete"

	// CoveragePartial means the checker ran with missing dependencies, skipped
	// build imports, or degraded scope; positive diagnostics remain valid, but
	// absence of errors must never auto-refute a claim.
	CoveragePartial Coverage = "partial"

	// CoverageUnavailable means the checker could not run at all (absent
	// binary, commit-pinned checkout mismatch, or failure/timeout).
	CoverageUnavailable Coverage = "unavailable"
)

// Diagnostic is one normalized compiler, typechecker, or LSP diagnostic.
type Diagnostic struct {
	Tool     string `json:"tool"`
	Path     string `json:"path"`
	Line     int    `json:"line"`
	EndLine  int    `json:"end_line,omitempty"`
	Column   int    `json:"column,omitempty"`
	Severity string `json:"severity"`
	Code     string `json:"code,omitempty"`
	Message  string `json:"message"`
}

// TypecheckReport captures the outcome of one deterministic checker run.
type TypecheckReport struct {
	Tool        string       `json:"tool"`
	Language    Language     `json:"language"`
	Coverage    Coverage     `json:"coverage"`
	Reason      string       `json:"reason,omitempty"`
	Absent      bool         `json:"absent,omitempty"`
	Degraded    bool         `json:"degraded,omitempty"`
	Diagnostics []Diagnostic `json:"diagnostics,omitempty"`
}

// SymbolDef is one resolved symbol declaration or method signature.
type SymbolDef struct {
	Name       string   `json:"name"`
	Kind       string   `json:"kind"`
	Signature  string   `json:"signature"`
	Path       string   `json:"path"`
	Line       int      `json:"line"`
	EndLine    int      `json:"end_line,omitempty"`
	Receiver   string   `json:"receiver,omitempty"`
	Source     string   `json:"source"`
	MinParams  int      `json:"min_params,omitempty"`
	MaxParams  int      `json:"max_params,omitempty"`
	ParamKnown bool     `json:"param_known,omitempty"`
	Params     []string `json:"params,omitempty"`
	IsAbstract bool     `json:"is_abstract,omitempty"`
	IsVariadic bool     `json:"is_variadic,omitempty"`
	IsStatic   bool     `json:"is_static,omitempty"`
	ReturnType string   `json:"return_type,omitempty"`
	Implements []string `json:"implements,omitempty"`
	Body       string   `json:"-"`
}

// ImportSpec records one import/require/use statement parsed from a file.
type ImportSpec struct {
	Module   string   `json:"module"`
	Names    []string `json:"names,omitempty"`
	Alias    string   `json:"alias,omitempty"`
	Line     int      `json:"line"`
	Relative bool     `json:"relative,omitempty"`
}

// CallSite records one AST-parsed function or method invocation.
type CallSite struct {
	Callee      string   `json:"callee"`
	Receiver    string   `json:"receiver,omitempty"`
	ArgCount    int      `json:"arg_count"`
	KeywordArgs []string `json:"keyword_args,omitempty"`
	HasSpread   bool     `json:"has_spread,omitempty"`
	Path        string   `json:"path"`
	Line        int      `json:"line"`
	Enclosing   string   `json:"enclosing,omitempty"`
	Snippet     string   `json:"snippet,omitempty"`
}

// LocalBinding records a typed parameter, variable, field, or constructor
// assignment within an enclosing scope so receiver calls resolve cleanly.
type LocalBinding struct {
	Scope    string `json:"scope,omitempty"`
	Name     string `json:"name"`
	TypeName string `json:"type_name"`
	Line     int    `json:"line"`
}

// SyntaxErrorInfo records one parser ERROR or MISSING node inside a file.
type SyntaxErrorInfo struct {
	Line    int    `json:"line"`
	Snippet string `json:"snippet,omitempty"`
}

// UnreachableSite records a statement immediately following an unconditional
// control-flow terminator in the same block.
type UnreachableSite struct {
	Line       int    `json:"line"`
	Enclosing  string `json:"enclosing,omitempty"`
	Terminator string `json:"terminator"`
	Snippet    string `json:"snippet,omitempty"`
}

// TypeImpl records one class/struct/trait implementation or inheritance edge.
type TypeImpl struct {
	TypeName   string   `json:"type_name"`
	Implements string   `json:"implements"`
	Path       string   `json:"path"`
	Line       int      `json:"line"`
	Methods    []string `json:"methods,omitempty"`
	IsAbstract bool     `json:"is_abstract,omitempty"`
}

// FileIndex holds the cached AST summary for one file blob.
type FileIndex struct {
	SchemaVersion  int               `json:"schema_version"`
	Language       Language          `json:"language"`
	ContentSHA     string            `json:"content_sha"`
	HasSyntaxError bool              `json:"has_syntax_error,omitempty"`
	Symbols        []SymbolDef       `json:"symbols,omitempty"`
	Imports        []ImportSpec      `json:"imports,omitempty"`
	ReExports      []ImportSpec      `json:"re_exports,omitempty"`
	Calls          []CallSite        `json:"calls,omitempty"`
	TypeImpls      []TypeImpl        `json:"type_impls,omitempty"`
	Bindings       []LocalBinding    `json:"bindings,omitempty"`
	SyntaxErrors   []SyntaxErrorInfo `json:"syntax_errors,omitempty"`
	Unreachable    []UnreachableSite `json:"unreachable,omitempty"`
}

// SemanticDefect is one zero-FP structural finding produced by the built-in
// LSP's base-vs-head semantic checks.
type SemanticDefect struct {
	Kind     string   `json:"kind"`
	Path     string   `json:"path"`
	Line     int      `json:"line"`
	Symbol   string   `json:"symbol"`
	Title    string   `json:"title"`
	Detail   string   `json:"detail"`
	Evidence []string `json:"evidence,omitempty"`
}

// ImpactBrief holds compact diff-anchored semantic facts for reviewers and critique.
type ImpactBrief struct {
	Defects          []SemanticDefect `json:"defects,omitempty"`
	ChangedCallers   []string         `json:"changed_callers,omitempty"`
	ChangedImpls     []string         `json:"changed_impls,omitempty"`
	CalleeSignatures []string         `json:"callee_signatures,omitempty"`
	TypeDiagnostics  []Diagnostic     `json:"type_diagnostics,omitempty"`
}

// IsEnvNoiseDiagnostic reports whether d is a missing-dependency or incomplete
// toolchain artifact (such as unresolved third-party imports or ambient test
// globals) that should neither be injected into generation prompts nor trigger
// deterministic evidence overrides.
func IsEnvNoiseDiagnostic(d Diagnostic, cov Coverage) bool {
	code := strings.TrimSpace(d.Code)
	msg := strings.ToLower(d.Message)
	switch strings.ToLower(strings.TrimSpace(d.Tool)) {
	case "pyright", "pyright-langserver":
		switch code {
		case "reportMissingImports", "reportMissingModuleSource", "reportMissingTypeStubs":
			return true
		}
		if cov != CoverageComplete && code == "reportAttributeAccessIssue" && strings.Contains(msg, `for class "methodtype"`) {
			return true
		}
		if cov != CoverageComplete && code == "reportFunctionMemberAccess" && strings.Contains(msg, `for class "functiontype"`) {
			return true
		}
	case "tsc", "typescript-language-server":
		switch code {
		case "TS2307", "TS2688", "TS2593", "TS6053", "TS5102", "TS5090":
			return true
		}
		if cov != CoverageComplete && code == "TS2304" {
			return true
		}
	}
	return false
}

// TestFileContext summarizes mocks, fixtures, helpers, and test cases inside a
// test file so critique can distinguish broken tests from intentional stubs.
type TestFileContext struct {
	Path      string   `json:"path"`
	Tests     []string `json:"tests,omitempty"`
	Mocks     []string `json:"mocks,omitempty"`
	Helpers   []string `json:"helpers,omitempty"`
	Assertion int      `json:"assertions"`
}

// CheckerStatus describes one deterministic grounding checker's run status.
type CheckerStatus struct {
	Name     string   `json:"name"`
	Language Language `json:"language"`
	Coverage Coverage `json:"coverage"`
	Reason   string   `json:"reason,omitempty"`
	Degraded bool     `json:"degraded,omitempty"`
}

// GrepMatch is one repository search hit supplied by a FileReader.
type GrepMatch struct {
	Path string
	Line int
	Text string
}

// FileReader provides read-only repository access decoupled from review.Engine.
type FileReader interface {
	ReadFile(ctx context.Context, path string) ([]byte, error)
	Grep(ctx context.Context, pattern, pathGlob string) ([]GrepMatch, error)
	CanSearch() bool
}

// BaseFileReader optionally reads files at the pull request's base revision so
// base-vs-head semantic checks can diff symbol signatures and interface methods.
type BaseFileReader interface {
	ReadBaseFile(ctx context.Context, path string) ([]byte, error)
}

// ClaimInput is the slice of a draft finding needed for deterministic grounding.
type ClaimInput struct {
	Path      string
	Line      int
	EndLine   int
	Title     string
	Rationale string
	Citation  string
}

// OverrideKind classifies a deterministic grounding override on a draft claim.
type OverrideKind string

// Supported override outcomes.
const (
	OverrideNone        OverrideKind = ""
	OverrideFloorProven OverrideKind = "floor_proven"
	OverrideRefute      OverrideKind = "refute"
)

// OverrideDecision records a narrow positive override backed by complete
// deterministic evidence.
type OverrideDecision struct {
	Kind     OverrideKind
	Reason   string
	Citation string
}
