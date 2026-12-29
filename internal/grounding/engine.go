package grounding

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/nitpick-oss/nitpick/internal/config"
)

const prepassTypecheckBudget = 10 * time.Second

// Options configures how a grounding Engine accesses the repository.
type Options struct {
	// WorktreeRoot is the local checkout path when the working tree matches the
	// reviewed revision; leave empty on commit-pinned mismatches or remote-only
	// reviews so CLI typecheckers and LSP servers never inspect the wrong commit.
	WorktreeRoot string

	// Trusted permits language servers such as jdtls to run repository build
	// importers when enabled by a trusted operator.
	Trusted bool

	// Reader supplies revision-accurate file reads and repository search.
	Reader FileReader

	// BaseReader optionally supplies base-revision file reads for base-vs-head
	// signature and interface-method diff checks.
	BaseReader BaseFileReader

	// CacheDir overrides the persistent blob-SHA disk cache directory. Empty
	// resolves via DefaultCacheDir when cfg.UseCache() is true.
	CacheDir string

	// LookPath overrides exec.LookPath for testing.
	LookPath func(string) (string, error)

	// LSPSpecs lets tests attach fake stdio servers instead of PATH binaries.
	LSPSpecs map[Language]LSPServerSpec
}

// Verifier coordinates pure-Go tree-sitter symbol resolution, bundled Go
// go/types checking, flag-isolated CLI typechecking, and lazy JSON-RPC LSP
// queries across a review run.
type Verifier struct {
	cfg        config.Grounding
	symbols    *SymbolIndex
	goTypes    *GoTypeAnalyzer
	typecheck  *TypecheckRunner
	lsp        *LSPPool
	reader     FileReader
	baseReader BaseFileReader
}

// NewVerifier constructs a grounding Verifier for one review run. Call Close via
// defer so any lazily started LSP server exits cleanly.
func NewVerifier(cfg config.Grounding, opts Options) *Verifier {
	v := &Verifier{
		cfg:        cfg,
		reader:     opts.Reader,
		baseReader: opts.BaseReader,
	}
	if !cfg.IsEnabled() {
		return v
	}
	if cfg.UseTreeSitter() {
		var disk *DiskCache
		if cfg.UseCache() {
			dir := opts.CacheDir
			if dir == "" {
				dir = DefaultCacheDir()
			}
			disk = NewDiskCache(dir, DefaultDiskCacheMaxBytes)
		}
		v.symbols = NewSymbolIndexWithCache(opts.Reader, disk)
		v.goTypes = NewGoTypeAnalyzer(opts.WorktreeRoot, opts.Reader, cfg.EffectiveAnalysisTimeout())
	}
	if cfg.EffectiveTypecheck() == config.GroundingAuto {
		v.typecheck = NewTypecheckRunner(opts.WorktreeRoot, cfg.EffectiveTypecheckTimeout(), opts.LookPath)
	}
	if cfg.EffectiveLSP() == config.GroundingAuto {
		if opts.LSPSpecs != nil {
			v.lsp = NewLSPPoolWithSpecs(opts.WorktreeRoot, cfg.EffectiveInitTimeout(), cfg.EffectiveQueryTimeout(), opts.Trusted, opts.LookPath, opts.LSPSpecs)
		} else {
			v.lsp = NewLSPPool(opts.WorktreeRoot, cfg.EffectiveInitTimeout(), cfg.EffectiveQueryTimeout(), opts.Trusted, opts.LookPath)
		}
	}
	return v
}

// Close shuts down any lazily started LSP servers.
func (v *Verifier) Close() {
	if v != nil && v.lsp != nil {
		v.lsp.Close()
	}
}

// Enabled reports whether deterministic grounding is active.
func (v *Verifier) Enabled() bool {
	return v != nil && v.cfg.IsEnabled()
}

// Snapshot captures pre-pass deterministic facts for a critique or verification
// pass, along with a deterministic Digest for checkpoint cache keys.
type Snapshot struct {
	Reports      []TypecheckReport
	Diagnostics  map[string][]Diagnostic
	CoverageBy   map[Language]Coverage
	CleanFiles   map[string]bool
	Symbols      map[string][]SymbolDef
	Impact       *ImpactBrief
	TestContexts map[string]TestFileContext
	Statuses     []CheckerStatus
	Digest       string
}

// Prepass runs cheap deterministic grounding over changedPaths and claim
// symbols, collecting diagnostics, test-file context, and resolved definitions.
func (e *Verifier) Prepass(ctx context.Context, changedPaths []string, sources map[string]string, claims []ClaimInput) *Snapshot {
	snap := &Snapshot{
		Diagnostics:  map[string][]Diagnostic{},
		CoverageBy:   map[Language]Coverage{},
		CleanFiles:   map[string]bool{},
		Symbols:      map[string][]SymbolDef{},
		TestContexts: map[string]TestFileContext{},
	}
	if !e.Enabled() {
		snap.Digest = "grounding:off"
		return snap
	}

	// 1. Pure-Go tree-sitter indexing over in-memory changed files and test files.
	if e.symbols != nil {
		for _, p := range changedPaths {
			var fi *FileIndex
			if content, ok := sources[p]; ok && content != "" {
				fi = e.symbols.IndexContentFull(p, []byte(content))
			} else if e.reader != nil {
				fi = e.symbols.FileIndexFor(ctx, p)
			}
			if fi != nil && !fi.HasSyntaxError {
				snap.CleanFiles[p] = true
				lang := DetectLanguage(p)
				if lang != LangUnknown && snap.CoverageBy[lang] == "" {
					snap.CoverageBy[lang] = CoverageInRepoComplete
				}
			}
			if IsTestPath(p) {
				if tc, ok := e.symbols.TestContext(ctx, p); ok {
					snap.TestContexts[p] = tc
				}
			}
		}
	}

	// 2. Bundled Go go/types + optional flag-isolated CLI typecheckers on
	// changed production and test files.
	if e.goTypes != nil && len(changedPaths) > 0 {
		goRep := e.goTypes.CheckFiles(ctx, changedPaths, sources)
		if goRep.Coverage != CoverageUnavailable {
			snap.Reports = append(snap.Reports, goRep)
			snap.CoverageBy[LangGo] = strongerCoverage(snap.CoverageBy[LangGo], goRep.Coverage)
			for _, d := range goRep.Diagnostics {
				snap.Diagnostics[d.Path] = append(snap.Diagnostics[d.Path], d)
			}
		}
	}
	if e.typecheck != nil && len(changedPaths) > 0 {
		tcCtx, cancel := context.WithTimeout(ctx, prepassTypecheckBudget)
		reports := e.typecheck.CheckFiles(tcCtx, changedPaths)
		cancel()
		snap.Reports = append(snap.Reports, reports...)
		for _, rep := range reports {
			snap.CoverageBy[rep.Language] = strongerCoverage(snap.CoverageBy[rep.Language], rep.Coverage)
			for _, d := range rep.Diagnostics {
				snap.Diagnostics[d.Path] = append(snap.Diagnostics[d.Path], d)
			}
			if rep.Degraded {
				snap.Statuses = append(snap.Statuses, CheckerStatus{
					Name:     rep.Tool,
					Language: rep.Language,
					Coverage: rep.Coverage,
					Reason:   rep.Reason,
					Degraded: true,
				})
			}
		}
	}

	// 3. Pre-resolve claim symbols against already-indexed changed files and
	// import-scoped in-repo targets so in_repo_complete proofs can see imported
	// declarations without running repo-wide greps.
	if e.symbols != nil {
		for _, claim := range claims {
			for _, sym := range ExtractClaimSymbols(claim) {
				if _, seen := snap.Symbols[sym]; seen {
					continue
				}
				defs := e.symbols.ResolveIndexedSymbol(sym, claim.Path)
				if len(defs) == 0 && claim.Path != "" {
					if fi := e.symbols.FileIndexFor(ctx, claim.Path); fi != nil && len(fi.Imports) > 0 {
						recv, name := splitSymbolQuery(sym)
						defs = e.resolveImportScopedDefs(ctx, claim.Path, fi, recv, recv, name)
					}
				}
				if len(defs) > 0 {
					snap.Symbols[sym] = defs
					for _, d := range defs {
						if dfi := e.symbols.FileIndexFor(ctx, d.Path); dfi != nil && !dfi.HasSyntaxError {
							snap.CleanFiles[d.Path] = true
						}
					}
				}
			}
		}
	}

	// 4. Run zero-FP base-vs-head structural checks over changed files.
	snap.Impact = e.AnalyzeImpact(ctx, changedPaths, sources)

	if e.lsp != nil {
		for _, st := range e.lsp.Statuses() {
			if st.Degraded {
				snap.Statuses = append(snap.Statuses, st)
			}
		}
	}

	snap.Digest = computeSnapshotDigest(snap)
	return snap
}

// ResolveSymbolTool answers the resolve_symbol(symbol, path_hint) tool call
// for deep_critique and verifyFindings.
func (e *Verifier) ResolveSymbolTool(ctx context.Context, symbol, pathHint string) string {
	symbol = strings.TrimSpace(symbol)
	if symbol == "" {
		return "no symbol given"
	}
	if !e.Enabled() {
		return "deterministic grounding is disabled"
	}
	defs := e.resolveSymbolDefs(ctx, symbol, pathHint, 0, "")
	if len(defs) == 0 {
		return fmt.Sprintf("no definition found for %q in repository AST/LSP (may be external stdlib/third-party; inspect callers or imports with read_file/grep_repo)", symbol)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Resolved %d definition(s) for %s:\n", len(defs), symbol)
	for _, d := range defs {
		qual := d.Name
		if d.Receiver != "" {
			qual = d.Receiver + "." + d.Name
		}
		fmt.Fprintf(&b, "- [%s] %s (%s) at %s:%d — %s\n", d.Source, qual, d.Kind, d.Path, d.Line, d.Signature)
	}
	return strings.TrimRight(b.String(), "\n")
}

// CheckTypesTool answers the check_types(paths) tool call for deep_critique
// and verifyFindings, returning explicit coverage status alongside diagnostics.
func (e *Verifier) CheckTypesTool(ctx context.Context, paths []string) string {
	if !e.Enabled() {
		return "deterministic grounding is disabled"
	}
	if len(paths) == 0 {
		return "no paths given"
	}

	var b strings.Builder
	var reports []TypecheckReport
	if e.goTypes != nil {
		if goRep := e.goTypes.CheckFiles(ctx, paths, nil); goRep.Coverage != CoverageUnavailable {
			reports = append(reports, goRep)
		}
	}
	if e.typecheck != nil {
		reports = append(reports, e.typecheck.CheckFiles(ctx, paths)...)
	}
	if len(reports) > 0 {
		for _, rep := range reports {
			fmt.Fprintf(&b, "%s (%s): coverage=%s", rep.Tool, rep.Language, rep.Coverage)
			if rep.Reason != "" {
				fmt.Fprintf(&b, " (%s)", rep.Reason)
			}
			b.WriteByte('\n')
			var kept []Diagnostic
			omitted := 0
			for _, d := range rep.Diagnostics {
				if IsEnvNoiseDiagnostic(d, rep.Coverage) {
					omitted++
					continue
				}
				kept = append(kept, d)
			}
			if len(kept) == 0 {
				if omitted > 0 {
					fmt.Fprintf(&b, "  (0 actionable diagnostics; %d missing-dependency diagnostic(s) omitted)\n", omitted)
				} else {
					b.WriteString("  (0 diagnostics)\n")
				}
				continue
			}
			limit := min(20, len(kept))
			for _, d := range kept[:limit] {
				code := ""
				if d.Code != "" {
					code = " [" + d.Code + "]"
				}
				fmt.Fprintf(&b, "  - %s:%d (%s)%s: %s\n", d.Path, d.Line, d.Severity, code, d.Message)
			}
			if len(kept) > limit {
				fmt.Fprintf(&b, "  ... (%d more diagnostics omitted)\n", len(kept)-limit)
			}
			if omitted > 0 {
				fmt.Fprintf(&b, "  (%d missing-dependency diagnostic(s) omitted)\n", omitted)
			}
		}
	}

	if e.lsp != nil {
		for _, p := range paths {
			diags, cov := e.lsp.Diagnostics(ctx, p, "")
			if cov == CoverageUnavailable {
				continue
			}
			fmt.Fprintf(&b, "lsp (%s): coverage=%s\n", p, cov)
			if len(diags) == 0 {
				b.WriteString("  (0 diagnostics)\n")
				continue
			}
			for _, d := range diags {
				fmt.Fprintf(&b, "  - %s:%d (%s): %s\n", d.Path, d.Line, d.Severity, d.Message)
			}
		}
	}

	out := strings.TrimSpace(b.String())
	if out == "" {
		return "no typechecker or LSP available for requested path(s); coverage=unavailable"
	}
	return out
}

func (e *Verifier) resolveSymbolDefs(ctx context.Context, symbol, pathHint string, lineHint int, contentHint string) []SymbolDef {
	var out []SymbolDef
	// 1. Try LSP hover/definition whenever pathHint locates the symbol
	// (falling back to auto-locating the identifier in pathHint if lineHint is omitted).
	if e.lsp != nil && pathHint != "" {
		ln, col := findSymbolPosition(contentHint, lineHint, symbol)
		if ln > 0 && col > 0 {
			if locs, ok := e.lsp.Definition(ctx, pathHint, ln, col, contentHint); ok {
				hoverSig, _ := e.lsp.Hover(ctx, pathHint, ln, col, contentHint)
				recv, name := splitSymbolQuery(symbol)
				for _, loc := range locs {
					sig := strings.Join(strings.Fields(hoverSig), " ")
					if sig == "" {
						sig = symbol
					}
					if len(sig) > 220 {
						sig = sig[:220] + "…"
					}
					out = append(out, SymbolDef{
						Name:      name,
						Kind:      "symbol",
						Signature: sig,
						Path:      loc.Path,
						Line:      loc.Line,
						EndLine:   loc.EndLine,
						Receiver:  recv,
						Source:    "lsp",
					})
				}
			}
		}
	}
	// 2. Try bundled Go go/types for exact Go type signatures and definitions.
	if e.goTypes != nil && pathHint != "" && DetectLanguage(pathHint) == LangGo {
		var srcs map[string]string
		if contentHint != "" {
			srcs = map[string]string{pathHint: contentHint}
		}
		if goDefs := e.goTypes.ResolveDefinition(ctx, symbol, pathHint, lineHint, srcs); len(goDefs) > 0 {
			seen := map[string]bool{}
			for _, d := range out {
				seen[fmt.Sprintf("%s:%d:%s", d.Path, d.Line, d.Name)] = true
			}
			for _, d := range goDefs {
				key := fmt.Sprintf("%s:%d:%s", d.Path, d.Line, d.Name)
				if !seen[key] {
					seen[key] = true
					out = append(out, d)
				}
			}
		}
	}
	// 3. Always enrich or fall back with pure-Go tree-sitter resolution.
	if e.symbols != nil {
		tsDefs := e.symbols.ResolveSymbol(ctx, symbol, pathHint)
		seen := map[string]bool{}
		for _, d := range out {
			seen[fmt.Sprintf("%s:%d:%s", d.Path, d.Line, d.Name)] = true
		}
		for _, d := range tsDefs {
			key := fmt.Sprintf("%s:%d:%s", d.Path, d.Line, d.Name)
			if !seen[key] {
				seen[key] = true
				out = append(out, d)
			}
		}
	}
	return out
}

func findSymbolColumn(content string, line int, symbol string) int {
	if content == "" || line <= 0 {
		return 0
	}
	lines := strings.Split(content, "\n")
	if line > len(lines) {
		return 0
	}
	_, name := splitSymbolQuery(symbol)
	if name == "" {
		return 0
	}
	return indexIdentInLine(lines[line-1], name)
}

// findSymbolPosition returns a 1-based (line, column) for symbol inside content.
// When lineHint is given and contains symbol, it uses that line; otherwise it
// scans content for the first identifier-boundary match outside comments/imports.
func findSymbolPosition(content string, lineHint int, symbol string) (int, int) {
	if content == "" {
		return 0, 0
	}
	if lineHint > 0 {
		if col := findSymbolColumn(content, lineHint, symbol); col > 0 {
			return lineHint, col
		}
	}
	_, name := splitSymbolQuery(symbol)
	if name == "" {
		return 0, 0
	}
	lines := strings.Split(content, "\n")
	fallbackLine, fallbackCol := 0, 0
	for i, raw := range lines {
		col := indexIdentInLine(raw, name)
		if col <= 0 {
			continue
		}
		trimmed := strings.TrimSpace(raw)
		if strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "/*") || strings.HasPrefix(trimmed, "*") {
			continue
		}
		if strings.HasPrefix(trimmed, "import ") || strings.HasPrefix(trimmed, "from ") {
			if fallbackLine == 0 {
				fallbackLine, fallbackCol = i+1, col
			}
			continue
		}
		return i + 1, col
	}
	return fallbackLine, fallbackCol
}

func indexIdentInLine(line, ident string) int {
	if ident == "" || len(line) < len(ident) {
		return 0
	}
	isWord := func(b byte) bool {
		return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
	}
	off := 0
	for {
		idx := strings.Index(line[off:], ident)
		if idx < 0 {
			return 0
		}
		pos := off + idx
		end := pos + len(ident)
		leftOK := pos == 0 || !isWord(line[pos-1])
		rightOK := end == len(line) || !isWord(line[end])
		if leftOK && rightOK {
			return pos + 1
		}
		off = pos + 1
		if off >= len(line) {
			return 0
		}
	}
}

// FormatPrepassForClaim renders concise deterministic grounding facts relevant
// to one draft finding for injection into critique or verification prompts.
// Passive test-file metadata is omitted so test-file bugs are not nudged down
// to low impact; only diagnostics, resolved symbols, and semantic defects appear.
func FormatPrepassForClaim(snap *Snapshot, claim ClaimInput) string {
	if snap == nil {
		return ""
	}
	var b strings.Builder
	lang := DetectLanguage(claim.Path)
	if cov, ok := snap.CoverageBy[lang]; ok && lang != LangUnknown && cov == CoverageComplete {
		fmt.Fprintf(&b, "    Typecheck (%s): coverage=%s\n", lang, cov)
	}
	for _, d := range snap.Diagnostics[claim.Path] {
		if IsEnvNoiseDiagnostic(d, snap.CoverageBy[lang]) {
			continue
		}
		if claim.Line == 0 || absInt(d.Line-claim.Line) <= 10 {
			code := ""
			if d.Code != "" {
				code = " [" + d.Code + "]"
			}
			fmt.Fprintf(&b, "    Diagnostic (%s)%s at %s:%d: %s\n", d.Tool, code, d.Path, d.Line, d.Message)
		}
	}
	if snap.Impact != nil {
		for _, sd := range snap.Impact.Defects {
			if sd.Path == claim.Path && (claim.Line == 0 || absInt(sd.Line-claim.Line) <= 10) {
				fmt.Fprintf(&b, "    Built-in LSP defect [%s] at %s:%d: %s\n", sd.Kind, sd.Path, sd.Line, sd.Detail)
			}
		}
	}
	for _, sym := range ExtractClaimSymbols(claim) {
		defs := snap.Symbols[sym]
		if len(defs) == 0 {
			continue
		}
		limit := min(2, len(defs))
		for _, d := range defs[:limit] {
			fmt.Fprintf(&b, "    Resolved symbol (%s) %s at %s:%d: %s\n", d.Source, sym, d.Path, d.Line, d.Signature)
		}
	}
	return b.String()
}

var (
	qualifiedSymRe = regexp.MustCompile(`\b([A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*|#[A-Za-z_][A-Za-z0-9_]*|::[A-Za-z_][A-Za-z0-9_]*))(?:\(\))?`)
	backtickSymRe  = regexp.MustCompile("`([A-Za-z_][A-Za-z0-9_]*(?:(?:\\.|#|::)[A-Za-z_][A-Za-z0-9_]*)?)\\(?\\)?`")
)

var commonNonSymbols = map[string]bool{
	"true": true, "false": true, "null": true, "nil": true, "none": true,
	"int": true, "string": true, "bool": true, "error": true, "void": true,
	"http": true, "https": true, "json": true, "yaml": true, "utf": true,
	"todo": true, "fixme": true, "note": true,
}

// ExtractClaimSymbols returns candidate symbol identifiers (such as
// KeyStore.getProvider, Tempfile#size, or safe_urlopen) referenced in a claim.
func ExtractClaimSymbols(claim ClaimInput) []string {
	text := claim.Title + "\n" + claim.Rationale + "\n" + claim.Citation
	var out []string
	add := func(raw string) {
		s := strings.TrimSpace(raw)
		if len(s) < 3 {
			return
		}
		lower := strings.ToLower(s)
		if commonNonSymbols[lower] {
			return
		}
		// Skip file paths such as foo.go, bar.py, baz.ts.
		if DetectLanguage(s) != LangUnknown {
			return
		}
		if !slices.Contains(out, s) && len(out) < 8 {
			out = append(out, s)
		}
	}
	for _, m := range backtickSymRe.FindAllStringSubmatch(text, 16) {
		if len(m) > 1 {
			add(m[1])
		}
	}
	for _, m := range qualifiedSymRe.FindAllStringSubmatch(text, 16) {
		if len(m) > 1 {
			add(m[1])
		}
	}
	return out
}

var (
	compileErrorClaimRe = regexp.MustCompile(`(?i)\b(compile\s+error|compilation\s+error|does\s+not\s+compile|won'?t\s+compile|cannot\s+compile|type\s+error|type\s+mismatch|undefined\s+(?:symbol|method|function|identifier)|no\s+such\s+method|does\s+not\s+exist|wrong\s+number\s+of\s+arguments|too\s+(?:many|few)\s+arguments|arity\s+mismatch|missing\s+argument|signature\s+mismatch|cannot\s+find\s+symbol)\b`)
	missingMethodClaimRe = regexp.MustCompile(`(?i)\b(does\s+not\s+exist|no\s+such\s+method|undefined\s+(?:method|function|symbol)|cannot\s+find\s+symbol|won'?t\s+compile|does\s+not\s+compile|compile\s+error)\b`)
)

// EvaluateOverrides applies narrow positive deterministic overrides backed by
// complete evidence while enforcing Rule 10 (never auto-refuting on partial or
// unavailable coverage).
func EvaluateOverrides(snap *Snapshot, claim ClaimInput) OverrideDecision {
	if snap == nil {
		return OverrideDecision{}
	}
	text := claim.Title + " " + claim.Rationale
	// 0. Built-in LSP zero-FP base-vs-head structural defect match floors
	// evidence=proven only when the finding names the same symbol.
	if snap.Impact != nil {
		lowerText := strings.ToLower(text)
		for _, sd := range snap.Impact.Defects {
			_, symBase := splitSymbolQuery(sd.Symbol)
			if sd.Path == claim.Path && claim.Line > 0 && absInt(sd.Line-claim.Line) <= 5 &&
				symBase != "" && strings.Contains(lowerText, strings.ToLower(symBase)) {
				return OverrideDecision{
					Kind:     OverrideFloorProven,
					Reason:   fmt.Sprintf("built-in LSP confirmed %s at %s:%d: %s", sd.Kind, sd.Path, sd.Line, sd.Title),
					Citation: fmt.Sprintf("%s:%d", sd.Path, sd.Line),
				}
			}
		}
	}

	if !compileErrorClaimRe.MatchString(text) {
		return OverrideDecision{}
	}

	// 1. Positive compiler/LSP error match within +/-3 lines floors evidence=proven
	// (ignoring missing-dependency environment cascades).
	lang := DetectLanguage(claim.Path)
	for _, d := range snap.Diagnostics[claim.Path] {
		if d.Severity == "info" || IsEnvNoiseDiagnostic(d, snap.CoverageBy[lang]) {
			continue
		}
		if claim.Line > 0 && absInt(d.Line-claim.Line) <= 3 {
			return OverrideDecision{
				Kind:     OverrideFloorProven,
				Reason:   fmt.Sprintf("%s confirmed diagnostic at %s:%d: %s", d.Tool, d.Path, d.Line, d.Message),
				Citation: fmt.Sprintf("%s:%d", d.Path, d.Line),
			}
		}
	}

	// 2. Positive refutation applies either under full CoverageComplete or under
	// strict two-part in_repo_complete proof (the claimed symbol resolves to a
	// cleanly parsed in-repo declaration with matching receiver and 0 actionable
	// diagnostics on the cited file). External third-party symbols never resolve
	// into snap.Symbols with an in-repo Path, preserving Rule 10.
	cov := snap.CoverageBy[lang]
	if cov != CoverageComplete && cov != CoverageInRepoComplete {
		return OverrideDecision{}
	}
	for _, d := range snap.Diagnostics[claim.Path] {
		if d.Severity != "info" && !IsEnvNoiseDiagnostic(d, cov) {
			return OverrideDecision{}
		}
	}
	if !missingMethodClaimRe.MatchString(text) {
		return OverrideDecision{}
	}
	for _, sym := range ExtractClaimSymbols(claim) {
		defs := snap.Symbols[sym]
		if len(defs) == 0 {
			continue
		}
		d := defs[0]
		if d.Path == "" {
			continue
		}
		if cov == CoverageInRepoComplete {
			// Strict two-part in-repo proof: owning file must have parsed cleanly,
			// and if the claim specifies a receiver (e.g. Foo.bar), the declaration
			// must belong to that receiver.
			if !snap.CleanFiles[d.Path] {
				continue
			}
			claimRecv, _ := splitSymbolQuery(sym)
			if claimRecv != "" && d.Receiver != "" && !strings.EqualFold(cleanReceiver(claimRecv), cleanReceiver(d.Receiver)) {
				continue
			}
			if claimRecv != "" && d.Receiver == "" && d.Path == claim.Path {
				continue
			}
		}
		return OverrideDecision{
			Kind: OverrideRefute,
			Reason: fmt.Sprintf("%s %s typecheck passed with 0 actionable diagnostics on %s and %s resolved in-repo %s at %s:%d (%s)",
				cov, lang, claim.Path, d.Source, sym, d.Path, d.Line, d.Signature),
			Citation: fmt.Sprintf("%s:%d", d.Path, d.Line),
		}
	}
	return OverrideDecision{}
}

func strongerCoverage(a, b Coverage) Coverage {
	rank := func(c Coverage) int {
		switch c {
		case CoverageComplete:
			return 4
		case CoverageInRepoComplete:
			return 3
		case CoveragePartial:
			return 2
		case CoverageUnavailable:
			return 1
		default:
			return 0
		}
	}
	if rank(b) > rank(a) {
		return b
	}
	return a
}

func computeSnapshotDigest(snap *Snapshot) string {
	payload := struct {
		Reports []TypecheckReport      `json:"reports"`
		Symbols map[string][]SymbolDef `json:"symbols"`
		Impact  *ImpactBrief           `json:"impact,omitempty"`
	}{
		Reports: snap.Reports,
		Symbols: snap.Symbols,
		Impact:  snap.Impact,
	}
	raw, _ := json.Marshal(payload)
	sum := sha256.Sum256(raw)
	return fmt.Sprintf("%x", sum[:16])
}

func absInt(n int) int {
	if n < 0 {
		return -n
	}
	return n
}
