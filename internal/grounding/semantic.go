package grounding

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	maxDefinitionBodyLines = 40
	maxReferencesFiles     = 20
	maxReferencesShown     = 20
	maxImplFiles           = 20
	semanticSearchTimeout  = 2 * time.Second
)

// GotoDefinitionTool resolves symbol from pathHint (optional lineHint) via
// external LSP (when healthy), import-guided AST resolution, and bounded
// tree-sitter fallback, returning file:line, signature, and a bounded
// implementation body (~40 lines) in a single turn.
func (v *Verifier) GotoDefinitionTool(ctx context.Context, symbol, pathHint string, lineHint int) string {
	symbol = strings.TrimSpace(symbol)
	if symbol == "" {
		return "no symbol given"
	}
	if !v.Enabled() {
		return "deterministic grounding is disabled"
	}
	contentHint := ""
	if pathHint != "" && v.reader != nil {
		if raw, err := v.reader.ReadFile(ctx, pathHint); err == nil {
			contentHint = string(raw)
		}
	}
	defs := v.resolveSymbolDefs(ctx, symbol, pathHint, lineHint, contentHint)
	if len(defs) == 0 {
		return fmt.Sprintf("no definition found for %q in repository AST/LSP (may be external stdlib/third-party; inspect callers or imports with read_file/grep_repo)", symbol)
	}
	limit := min(4, len(defs))
	var b strings.Builder
	fmt.Fprintf(&b, "Resolved %d definition(s) for %s:\n", len(defs), symbol)
	for i := range limit {
		d := defs[i]
		qual := d.Name
		if d.Receiver != "" {
			qual = d.Receiver + "." + d.Name
		}
		fmt.Fprintf(&b, "\n[%d] [%s] %s (%s) at %s:%d — %s\n", i+1, d.Source, qual, d.Kind, d.Path, d.Line, d.Signature)
		if body := v.readDefinitionSnippet(ctx, d); body != "" {
			b.WriteString(body)
			if !strings.HasSuffix(body, "\n") {
				b.WriteByte('\n')
			}
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// FindReferencesTool locates AST-verified cross-file call sites for symbol
// (filtering out comments and string literals) and returns enclosing function
// context and parsed argument counts.
func (v *Verifier) FindReferencesTool(ctx context.Context, symbol, pathHint string) string {
	symbol = strings.TrimSpace(symbol)
	if symbol == "" {
		return "no symbol given"
	}
	if !v.Enabled() {
		return "deterministic grounding is disabled"
	}
	sites := v.findCallSites(ctx, symbol, pathHint, maxReferencesFiles)
	if len(sites) == 0 {
		return fmt.Sprintf("no AST call sites found for %q (checked up to %d matching files)", symbol, maxReferencesFiles)
	}
	shown := min(maxReferencesShown, len(sites))
	var b strings.Builder
	fmt.Fprintf(&b, "Found %d AST call site(s) for %s (showing %d):\n", len(sites), symbol, shown)
	for i := range shown {
		s := sites[i]
		enc := ""
		if s.Enclosing != "" {
			enc = " in " + s.Enclosing
		}
		spread := ""
		if s.HasSpread {
			spread = "+"
		}
		fmt.Fprintf(&b, "- %s:%d%s [args=%d%s]: %s\n", s.Path, s.Line, enc, s.ArgCount, spread, s.Snippet)
	}
	return strings.TrimRight(b.String(), "\n")
}

// FindImplementationsTool locates subclasses, interface/trait implementers, and
// overrides for typeName across the repository, noting which interface/abstract
// methods each concrete implementer defines or misses.
func (v *Verifier) FindImplementationsTool(ctx context.Context, typeName, pathHint string) string {
	typeName = strings.TrimSpace(typeName)
	if typeName == "" {
		return "no type_name given"
	}
	if !v.Enabled() {
		return "deterministic grounding is disabled"
	}
	impls, abstractMethods := v.findTypeImplementations(ctx, typeName, pathHint, maxImplFiles)
	if len(impls) == 0 {
		return fmt.Sprintf("no implementations or subclasses found for %q (checked up to %d matching files)", typeName, maxImplFiles)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Found %d implementation(s) of %s:\n", len(impls), typeName)
	if len(abstractMethods) > 0 {
		fmt.Fprintf(&b, "Required abstract/interface methods on %s: %s\n", typeName, strings.Join(abstractMethods, ", "))
	}
	for _, im := range impls {
		kind := "concrete"
		if im.IsAbstract {
			kind = "abstract/interface"
		}
		var missing []string
		if !im.IsAbstract && len(abstractMethods) > 0 {
			for _, m := range abstractMethods {
				if !slices.Contains(im.Methods, m) {
					missing = append(missing, m)
				}
			}
		}
		if len(missing) > 0 {
			fmt.Fprintf(&b, "- %s (%s) at %s:%d — MISSING required method(s): %s\n", im.TypeName, kind, im.Path, im.Line, strings.Join(missing, ", "))
		} else {
			fmt.Fprintf(&b, "- %s (%s) at %s:%d (methods: %d)\n", im.TypeName, kind, im.Path, im.Line, len(im.Methods))
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func (v *Verifier) readDefinitionSnippet(ctx context.Context, d SymbolDef) string {
	if v.reader == nil || d.Path == "" || d.Line <= 0 {
		return ""
	}
	raw, err := v.reader.ReadFile(ctx, d.Path)
	if err != nil || len(raw) == 0 {
		return ""
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if d.Line > len(lines) {
		return ""
	}
	end := d.EndLine
	if end < d.Line {
		end = d.Line + 12
	}
	end = min(end, len(lines), d.Line+maxDefinitionBodyLines-1)
	var b strings.Builder
	for ln := d.Line; ln <= end; ln++ {
		fmt.Fprintf(&b, "  %5d %s\n", ln, lines[ln-1])
	}
	if d.EndLine > end {
		fmt.Fprintf(&b, "  ... (%d more lines)\n", d.EndLine-end)
	}
	return b.String()
}

func (v *Verifier) findCallSites(ctx context.Context, symbol, pathHint string, maxFiles int) []CallSite {
	if v.symbols == nil {
		return nil
	}
	recv, name := splitSymbolQuery(symbol)
	if name == "" {
		return nil
	}
	var out []CallSite
	seen := map[string]bool{}
	addSite := func(c CallSite) {
		key := fmt.Sprintf("%s:%d:%s", c.Path, c.Line, c.Callee)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, c)
	}

	// 1. Prefer external LSP references when healthy and pathHint locates the symbol,
	// enriching returned files with AST call-site arg counts and enclosing functions.
	if v.lsp != nil && pathHint != "" && v.reader != nil {
		if raw, err := v.reader.ReadFile(ctx, pathHint); err == nil {
			content := string(raw)
			if ln, col := findSymbolPosition(content, 0, symbol); ln > 0 && col > 0 {
				if locs, ok := v.lsp.References(ctx, pathHint, ln, col, content); ok && len(locs) > 0 {
					var lspPaths []string
					locLines := map[string]map[int]bool{}
					for _, loc := range locs {
						lspPaths = appendUniqueCap(lspPaths, loc.Path, maxFiles)
						if locLines[loc.Path] == nil {
							locLines[loc.Path] = map[int]bool{}
						}
						locLines[loc.Path][loc.Line] = true
					}
					for _, fi := range v.parallelIndexFiles(ctx, lspPaths) {
						if fi == nil {
							continue
						}
						for _, c := range fi.Calls {
							if c.Callee != name {
								continue
							}
							if locLines[c.Path][c.Line] {
								addSite(c)
							}
						}
					}
					if len(out) > 0 {
						return out
					}
				}
			}
		}
	}

	// 2. Fall back to bounded grep + parallel tree-sitter call-site extraction.
	paths := v.candidateFilesForToken(ctx, name, pathHint, maxFiles)
	indices := v.parallelIndexFiles(ctx, paths)

	for _, fi := range indices {
		if fi == nil {
			continue
		}
		for _, c := range fi.Calls {
			if c.Callee != name {
				continue
			}
			if recv != "" && c.Receiver != "" && !strings.EqualFold(cleanReceiver(c.Receiver), cleanReceiver(recv)) {
				continue
			}
			addSite(c)
		}
	}
	return out
}

func (v *Verifier) findTypeImplementations(ctx context.Context, typeName, pathHint string, maxFiles int) ([]TypeImpl, []string) {
	if v.symbols == nil {
		return nil, nil
	}
	_, cleanType := splitSymbolQuery(typeName)
	if cleanType == "" {
		return nil, nil
	}

	// Collect required abstract/interface methods declared on cleanType.
	var abstractMethods []string
	var targetLang Language
	if pathHint != "" {
		targetLang = DetectLanguage(pathHint)
	}
	for _, sym := range v.symbols.ResolveSymbol(ctx, cleanType, pathHint) {
		if targetLang == LangUnknown {
			targetLang = DetectLanguage(sym.Path)
		}
		if fi := v.symbols.FileIndexFor(ctx, sym.Path); fi != nil {
			for _, s := range fi.Symbols {
				if s.Receiver == cleanType && s.IsAbstract && s.Kind == "method" {
					abstractMethods = appendUnique(abstractMethods, s.Name)
				}
			}
		}
	}

	var impls []TypeImpl
	seen := map[string]bool{}

	// 1. Prefer external LSP textDocument/implementation when healthy and
	// pathHint locates the interface/base type declaration.
	if v.lsp != nil && pathHint != "" && v.reader != nil {
		if raw, err := v.reader.ReadFile(ctx, pathHint); err == nil {
			content := string(raw)
			if ln, col := findSymbolPosition(content, 0, cleanType); ln > 0 && col > 0 {
				if locs, ok := v.lsp.Implementation(ctx, pathHint, ln, col, content); ok && len(locs) > 0 {
					var lspPaths []string
					locByPath := map[string][]LSPLocation{}
					for _, loc := range locs {
						lspPaths = appendUniqueCap(lspPaths, loc.Path, maxFiles)
						locByPath[loc.Path] = append(locByPath[loc.Path], loc)
					}
					for _, fi := range v.parallelIndexFiles(ctx, lspPaths) {
						if fi == nil {
							continue
						}
						for _, ti := range fi.TypeImpls {
							if ti.TypeName == cleanType {
								continue
							}
							for _, loc := range locByPath[ti.Path] {
								if absInt(ti.Line-loc.Line) <= 3 {
									key := ti.Path + ":" + ti.TypeName
									if !seen[key] {
										seen[key] = true
										ti.Implements = cleanType
										impls = append(impls, ti)
									}
									break
								}
							}
						}
					}
					if len(impls) > 0 {
						return impls, abstractMethods
					}
				}
			}
		}
	}

	// 2. For Go files, use bundled go/types types.Implements across loaded
	// in-repo packages before falling back to syntax-only heuristics.
	if v.goTypes != nil && pathHint != "" && DetectLanguage(pathHint) == LangGo {
		if goImpls, goReq := v.goTypes.FindImplementations(ctx, cleanType, pathHint, nil); len(goImpls) > 0 {
			return goImpls, goReq
		}
	}

	// Go interfaces are implemented structurally (no explicit `implements` token),
	// so search by the first required interface method name when checking Go.
	searchToken := cleanType
	if targetLang == LangGo && len(abstractMethods) > 0 {
		searchToken = abstractMethods[0]
	}
	paths := v.candidateFilesForToken(ctx, searchToken, pathHint, maxFiles)
	indices := v.parallelIndexFiles(ctx, paths)

	for _, fi := range indices {
		if fi == nil {
			continue
		}
		if fi.Language == LangGo && len(abstractMethods) > 0 {
			for _, ti := range fi.TypeImpls {
				if ti.TypeName == cleanType {
					continue
				}
				matched := 0
				for _, m := range abstractMethods {
					if slices.Contains(ti.Methods, m) {
						matched++
					}
				}
				// Require a Go struct to match at least all-minus-one (and at least
				// 2/3) of a multi-method interface so subset interfaces such as
				// PrettyLogger do not masquerade as Logger implementers.
				enough := (len(abstractMethods) == 1 && matched == 1) ||
					(len(abstractMethods) == 2 && matched >= 1) ||
					(len(abstractMethods) >= 3 && matched >= 2 && matched*3 >= len(abstractMethods)*2)
				if enough {
					key := ti.Path + ":" + ti.TypeName
					if !seen[key] {
						seen[key] = true
						ti.Implements = cleanType
						impls = append(impls, ti)
					}
				}
			}
			continue
		}
		for _, ti := range fi.TypeImpls {
			if !strings.EqualFold(cleanReceiver(ti.Implements), cleanType) {
				continue
			}
			key := ti.Path + ":" + ti.TypeName
			if seen[key] {
				continue
			}
			seen[key] = true
			impls = append(impls, ti)
		}
	}
	return impls, abstractMethods
}

func (v *Verifier) candidateFilesForToken(ctx context.Context, token, pathHint string, maxFiles int) []string {
	var paths []string
	if pathHint != "" {
		paths = append(paths, pathHint)
	}
	if v.reader != nil && v.reader.CanSearch() {
		grepCtx, cancel := context.WithTimeout(ctx, semanticSearchTimeout)
		glob := ""
		if pathHint != "" {
			glob = globForLanguage(DetectLanguage(pathHint))
		}
		pattern := `(^|[^[:alnum:]_])` + regexp.QuoteMeta(token) + `([^[:alnum:]_]|$)`
		matches, err := v.reader.Grep(grepCtx, pattern, glob)
		cancel()
		if err == nil {
			for _, m := range matches {
				if DetectLanguage(m.Path) == LangUnknown {
					continue
				}
				paths = appendUniqueCap(paths, m.Path, maxFiles)
				if len(paths) >= maxFiles {
					break
				}
			}
		}
	}
	v.symbols.mu.RLock()
	for p := range v.symbols.byFile {
		paths = appendUniqueCap(paths, p, maxFiles+10)
	}
	v.symbols.mu.RUnlock()
	return paths
}

func (v *Verifier) parallelIndexFiles(ctx context.Context, paths []string) []*FileIndex {
	if len(paths) == 0 || v.symbols == nil {
		return nil
	}
	out := make([]*FileIndex, len(paths))
	workers := min(4, len(paths))
	ch := make(chan int, len(paths))
	for i := range paths {
		ch <- i
	}
	close(ch)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for idx := range ch {
				out[idx] = v.symbols.FileIndexFor(ctx, paths[idx])
			}
		})
	}
	wg.Wait()
	return out
}
