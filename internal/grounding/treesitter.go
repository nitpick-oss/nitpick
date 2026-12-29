package grounding

import (
	"context"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars"
)

const (
	maxTreeSitterFileBytes   = 256 * 1024
	maxResolveCandidateFiles = 6
	resolveSymbolTimeout     = 2 * time.Second
)

// grammarSlot loads each of the eight supported pure-Go grammars at most once.
type grammarSlot struct {
	once sync.Once
	lang *gotreesitter.Language
	load func() *gotreesitter.Language
}

func (g *grammarSlot) get() *gotreesitter.Language {
	g.once.Do(func() {
		g.lang = g.load()
	})
	return g.lang
}

var (
	grammarGo     = &grammarSlot{load: grammars.GoLanguage}
	grammarTS     = &grammarSlot{load: grammars.TypescriptLanguage}
	grammarTSX    = &grammarSlot{load: grammars.TsxLanguage}
	grammarJS     = &grammarSlot{load: grammars.JavascriptLanguage}
	grammarPython = &grammarSlot{load: grammars.PythonLanguage}
	grammarJava   = &grammarSlot{load: grammars.JavaLanguage}
	grammarRuby   = &grammarSlot{load: grammars.RubyLanguage}
	grammarCSharp = &grammarSlot{load: grammars.CSharpLanguage}
	grammarRust   = &grammarSlot{load: grammars.RustLanguage}
)

func grammarForPath(filePath string) (*gotreesitter.Language, Language) {
	ext := strings.ToLower(path.Ext(strings.TrimSpace(filePath)))
	switch ext {
	case ".go":
		return grammarGo.get(), LangGo
	case ".tsx":
		return grammarTSX.get(), LangTypeScript
	case ".ts", ".mts", ".cts":
		return grammarTS.get(), LangTypeScript
	case ".js", ".jsx", ".mjs", ".cjs":
		return grammarJS.get(), LangJavaScript
	case ".py", ".pyi":
		return grammarPython.get(), LangPython
	case ".java":
		return grammarJava.get(), LangJava
	case ".rb", ".rake":
		return grammarRuby.get(), LangRuby
	case ".cs":
		return grammarCSharp.get(), LangCSharp
	case ".rs":
		return grammarRust.get(), LangRust
	default:
		return nil, LangUnknown
	}
}

// SymbolIndex parses source files with pure-Go tree-sitter grammars, caches
// FileIndex records in memory and optionally on disk by blob SHA, and answers
// symbol, import, call-site, and implementation queries.
type SymbolIndex struct {
	reader FileReader
	disk   *DiskCache

	mu      sync.RWMutex
	byFile  map[string]*FileIndex
	testCtx map[string]TestFileContext
}

// NewSymbolIndex builds a SymbolIndex backed by reader without disk caching.
func NewSymbolIndex(reader FileReader) *SymbolIndex {
	return NewSymbolIndexWithCache(reader, nil)
}

// NewSymbolIndexWithCache builds a SymbolIndex backed by reader and an optional
// persistent blob-SHA DiskCache.
func NewSymbolIndexWithCache(reader FileReader, disk *DiskCache) *SymbolIndex {
	return &SymbolIndex{
		reader:  reader,
		disk:    disk,
		byFile:  map[string]*FileIndex{},
		testCtx: map[string]TestFileContext{},
	}
}

// ExtractSymbols parses src with the pure-Go tree-sitter grammar for filePath
// and returns all top-level and member declarations with their signatures.
func ExtractSymbols(filePath string, src []byte) ([]SymbolDef, error) {
	fi, err := ExtractFileIndex(filePath, src)
	if err != nil || fi == nil {
		return nil, err
	}
	return fi.Symbols, nil
}

// ExtractFileIndex parses src once and extracts symbols, imports, AST call
// sites, and inheritance/interface implementation edges.
func ExtractFileIndex(filePath string, src []byte) (*FileIndex, error) {
	tsLang, lang := grammarForPath(filePath)
	if tsLang == nil || len(src) == 0 || len(src) > maxTreeSitterFileBytes || isMinifiedSource(filePath, src) {
		return nil, nil
	}
	parser := gotreesitter.NewParser(tsLang)
	tree, err := parser.Parse(src)
	if err != nil || tree == nil {
		return nil, err
	}
	defer tree.Release()

	root := tree.RootNode()
	if root == nil {
		return nil, nil
	}
	fi := &FileIndex{
		SchemaVersion: FileIndexSchemaVersion,
		Language:      lang,
		ContentSHA:    ContentDigest(lang, src),
	}
	w := &astWalker{
		tsLang:   tsLang,
		lang:     lang,
		filePath: filePath,
		src:      src,
		lines:    strings.Split(string(src), "\n"),
		out:      fi,
		methods:  map[string][]string{},
	}
	w.walk(root, "", "")
	// Attach collected methods to each TypeImpl recorded in this file.
	for i := range fi.TypeImpls {
		tname := fi.TypeImpls[i].TypeName
		if ms := w.methods[tname]; len(ms) > 0 {
			fi.TypeImpls[i].Methods = append([]string(nil), ms...)
		}
	}
	return fi, nil
}

// ExtractTestContext summarizes test cases, mocks/stubs, helpers, and
// assertion counts inside a test file.
func ExtractTestContext(filePath string, src []byte) TestFileContext {
	ctx := TestFileContext{Path: filePath}
	if len(src) == 0 || !IsTestPath(filePath) {
		return ctx
	}
	syms, _ := ExtractSymbols(filePath, src)
	for _, s := range syms {
		lower := strings.ToLower(s.Name)
		switch {
		case strings.HasPrefix(s.Name, "Test") || strings.HasPrefix(lower, "test_") || strings.Contains(s.Signature, "@Test"):
			ctx.Tests = appendUniqueCap(ctx.Tests, s.Name, 12)
		case strings.Contains(lower, "mock") || strings.Contains(lower, "stub") || strings.Contains(lower, "fake") || strings.Contains(lower, "spy"):
			ctx.Mocks = appendUniqueCap(ctx.Mocks, qualifiedName(s), 12)
		case s.Kind == "function" || s.Kind == "method":
			ctx.Helpers = appendUniqueCap(ctx.Helpers, qualifiedName(s), 12)
		}
	}
	text := string(src)
	for _, m := range testSuiteNameRe.FindAllStringSubmatch(text, 16) {
		if len(m) > 2 && strings.TrimSpace(m[2]) != "" {
			ctx.Tests = appendUniqueCap(ctx.Tests, m[1]+"("+strings.TrimSpace(m[2])+")", 12)
		}
	}
	for _, m := range mockCallRe.FindAllString(text, 12) {
		ctx.Mocks = appendUniqueCap(ctx.Mocks, strings.TrimSpace(m), 12)
	}
	ctx.Assertion = len(assertionRe.FindAllStringIndex(text, 200))
	return ctx
}

var (
	testSuiteNameRe = regexp.MustCompile(`\b(describe|it|test|context)\s*\(\s*["']([^"'\n]{1,80})["']`)
	mockCallRe      = regexp.MustCompile(`\b(?:jest\.mock|vi\.mock|sinon\.stub|unittest\.mock|monkeypatch|patch\(|Mockito\.mock|allow\([^)]+\)\.to\s+receive|stub_request)\b`)
	assertionRe     = regexp.MustCompile(`\b(?:assert|expect|t\.Error|t\.Fatal|t\.Fail|require\.|assert\.|should\b|assertEquals|assertThrows|assert_raises)\b`)
)

func qualifiedName(s SymbolDef) string {
	if s.Receiver != "" {
		return s.Receiver + "." + s.Name
	}
	return s.Name
}

func appendUniqueCap(list []string, v string, limit int) []string {
	if v == "" || len(list) >= limit || slices.Contains(list, v) {
		return list
	}
	return append(list, v)
}

// FileIndexFor returns the cached or freshly parsed FileIndex for filePath.
func (idx *SymbolIndex) FileIndexFor(ctx context.Context, filePath string) *FileIndex {
	if idx == nil || filePath == "" {
		return nil
	}
	idx.mu.RLock()
	cached, ok := idx.byFile[filePath]
	idx.mu.RUnlock()
	if ok {
		return cached
	}
	if idx.reader == nil {
		return nil
	}
	src, err := idx.reader.ReadFile(ctx, filePath)
	if err != nil || len(src) == 0 {
		return nil
	}
	return idx.IndexContentFull(filePath, src)
}

// FileSymbols returns cached or freshly extracted symbols for filePath.
func (idx *SymbolIndex) FileSymbols(ctx context.Context, filePath string) []SymbolDef {
	fi := idx.FileIndexFor(ctx, filePath)
	if fi == nil {
		return nil
	}
	return fi.Symbols
}

// IndexContent parses and caches symbols for a file whose bytes are already in
// memory, returning the extracted declarations.
func (idx *SymbolIndex) IndexContent(filePath string, src []byte) []SymbolDef {
	fi := idx.IndexContentFull(filePath, src)
	if fi == nil {
		return nil
	}
	return fi.Symbols
}

// IndexContentFull parses (or loads from DiskCache) and caches the complete
// FileIndex for filePath.
func (idx *SymbolIndex) IndexContentFull(filePath string, src []byte) *FileIndex {
	if idx == nil || filePath == "" || len(src) == 0 || len(src) > maxTreeSitterFileBytes || isMinifiedSource(filePath, src) {
		return nil
	}
	lang := DetectLanguage(filePath)
	if lang == LangUnknown {
		return nil
	}
	sha := ContentDigest(lang, src)
	if idx.disk != nil {
		if cached, ok := idx.disk.Get(sha); ok {
			rebound := rebindFileIndexPath(cached, filePath)
			idx.mu.Lock()
			idx.byFile[filePath] = rebound
			idx.mu.Unlock()
			return rebound
		}
	}
	fi, err := ExtractFileIndex(filePath, src)
	if err != nil || fi == nil {
		return nil
	}
	if idx.disk != nil {
		idx.disk.Put(fi)
	}
	idx.mu.Lock()
	idx.byFile[filePath] = fi
	if IsTestPath(filePath) {
		idx.testCtx[filePath] = ExtractTestContext(filePath, src)
	}
	idx.mu.Unlock()
	return fi
}

func rebindFileIndexPath(src *FileIndex, filePath string) *FileIndex {
	cp := *src
	if len(src.Symbols) > 0 {
		cp.Symbols = make([]SymbolDef, len(src.Symbols))
		copy(cp.Symbols, src.Symbols)
		for i := range cp.Symbols {
			cp.Symbols[i].Path = filePath
		}
	}
	if len(src.Calls) > 0 {
		cp.Calls = make([]CallSite, len(src.Calls))
		copy(cp.Calls, src.Calls)
		for i := range cp.Calls {
			cp.Calls[i].Path = filePath
		}
	}
	if len(src.TypeImpls) > 0 {
		cp.TypeImpls = make([]TypeImpl, len(src.TypeImpls))
		copy(cp.TypeImpls, src.TypeImpls)
		for i := range cp.TypeImpls {
			cp.TypeImpls[i].Path = filePath
		}
	}
	if len(src.Bindings) > 0 {
		cp.Bindings = make([]LocalBinding, len(src.Bindings))
		copy(cp.Bindings, src.Bindings)
	}
	if len(src.SyntaxErrors) > 0 {
		cp.SyntaxErrors = make([]SyntaxErrorInfo, len(src.SyntaxErrors))
		copy(cp.SyntaxErrors, src.SyntaxErrors)
	}
	if len(src.Unreachable) > 0 {
		cp.Unreachable = make([]UnreachableSite, len(src.Unreachable))
		copy(cp.Unreachable, src.Unreachable)
	}
	if len(src.ReExports) > 0 {
		cp.ReExports = make([]ImportSpec, len(src.ReExports))
		copy(cp.ReExports, src.ReExports)
	}
	return &cp
}

// TestContext returns the extracted TestFileContext for a test file.
func (idx *SymbolIndex) TestContext(ctx context.Context, filePath string) (TestFileContext, bool) {
	if idx == nil || !IsTestPath(filePath) {
		return TestFileContext{}, false
	}
	idx.mu.RLock()
	tc, ok := idx.testCtx[filePath]
	idx.mu.RUnlock()
	if ok {
		return tc, true
	}
	if idx.reader == nil {
		return TestFileContext{}, false
	}
	src, err := idx.reader.ReadFile(ctx, filePath)
	if err != nil || len(src) == 0 {
		return TestFileContext{}, false
	}
	tc = ExtractTestContext(filePath, src)
	idx.mu.Lock()
	idx.testCtx[filePath] = tc
	idx.mu.Unlock()
	return tc, true
}

// ResolveIndexedSymbol matches symbol strictly against already-indexed files
// without issuing repository-wide grep calls, keeping pre-pass latency bounded
// even on large monorepos.
func (idx *SymbolIndex) ResolveIndexedSymbol(symbol, pathHint string) []SymbolDef {
	if idx == nil {
		return nil
	}
	recv, name := splitSymbolQuery(symbol)
	if name == "" {
		return nil
	}
	idx.mu.RLock()
	paths := make([]string, 0, len(idx.byFile))
	if pathHint != "" {
		if _, ok := idx.byFile[pathHint]; ok {
			paths = append(paths, pathHint)
		}
	}
	for p := range idx.byFile {
		if p != pathHint {
			paths = append(paths, p)
		}
	}
	slices.Sort(paths)
	byFile := make(map[string][]SymbolDef, len(paths))
	for _, p := range paths {
		if idx.byFile[p] != nil {
			byFile[p] = idx.byFile[p].Symbols
		}
	}
	idx.mu.RUnlock()

	return rankSymbolMatches(recv, name, paths, func(p string) []SymbolDef { return byFile[p] })
}

// ResolveSymbol locates declarations matching symbol across pathHint,
// import-resolved targets, and repository search hits, returning up to 12 matches.
func (idx *SymbolIndex) ResolveSymbol(ctx context.Context, symbol, pathHint string) []SymbolDef {
	if idx == nil {
		return nil
	}
	recv, name := splitSymbolQuery(symbol)
	if name == "" {
		return nil
	}

	var candidatePaths []string
	if pathHint != "" {
		candidatePaths = append(candidatePaths, pathHint)
		if fi := idx.FileIndexFor(ctx, pathHint); fi != nil {
			// If receiver is a local variable (e.g. client.get_trees), map it to
			// its declared/constructed type name before resolving imports.
			if recv != "" {
				for _, b := range fi.Bindings {
					if b.Name == cleanReceiver(recv) {
						recv = b.TypeName
						symbol = recv + "." + name
						break
					}
				}
			}
			if len(fi.Imports) > 0 {
				targets := ResolveImportTargets(ctx, idx.reader, pathHint, fi.Imports, symbol)
				for _, target := range targets {
					candidatePaths = appendUniqueCap(candidatePaths, target, maxResolveCandidateFiles+4)
					// Follow 1-hop barrel re-exports (TS index.ts, Python __init__.py).
					if tfi := idx.FileIndexFor(ctx, target); tfi != nil {
						reSpecs := tfi.ReExports
						if len(reSpecs) == 0 && strings.HasSuffix(target, "__init__.py") {
							reSpecs = tfi.Imports
						}
						for _, hop := range ResolveImportTargets(ctx, idx.reader, target, reSpecs, symbol) {
							candidatePaths = appendUniqueCap(candidatePaths, hop, maxResolveCandidateFiles+6)
						}
					}
				}
			}
		}
	}
	if idx.reader != nil && idx.reader.CanSearch() {
		grepCtx, cancel := context.WithTimeout(ctx, resolveSymbolTimeout)
		glob := ""
		if pathHint != "" {
			glob = globForLanguage(DetectLanguage(pathHint))
		}
		pattern := `(^|[^[:alnum:]_])` + regexp.QuoteMeta(name) + `([^[:alnum:]_]|$)`
		matches, err := idx.reader.Grep(grepCtx, pattern, glob)
		cancel()
		if err == nil {
			for _, m := range matches {
				if DetectLanguage(m.Path) == LangUnknown {
					continue
				}
				candidatePaths = appendUniqueCap(candidatePaths, m.Path, maxResolveCandidateFiles+4)
				if len(candidatePaths) >= maxResolveCandidateFiles+4 {
					break
				}
			}
		}
	}

	idx.mu.RLock()
	for p := range idx.byFile {
		candidatePaths = appendUniqueCap(candidatePaths, p, 40)
	}
	idx.mu.RUnlock()

	return rankSymbolMatches(recv, name, candidatePaths, func(p string) []SymbolDef {
		return idx.FileSymbols(ctx, p)
	})
}

func rankSymbolMatches(recv, name string, candidatePaths []string, load func(string) []SymbolDef) []SymbolDef {
	var exact, loose []SymbolDef
	seen := map[string]bool{}
	for _, p := range candidatePaths {
		for _, sym := range load(p) {
			if sym.Name != name {
				continue
			}
			key := sym.Path + ":" + sym.Receiver + "." + sym.Name + ":" + sym.Signature
			if seen[key] {
				continue
			}
			seen[key] = true
			if recv != "" && strings.EqualFold(cleanReceiver(sym.Receiver), cleanReceiver(recv)) {
				exact = append(exact, sym)
			} else {
				loose = append(loose, sym)
			}
		}
	}

	out := slices.Concat(exact, loose)
	if len(out) > 12 {
		out = out[:12]
	}
	return out
}

func splitSymbolQuery(raw string) (receiver, name string) {
	s := strings.TrimSpace(raw)
	s = strings.Trim(s, "`'\"()")
	if idx := strings.IndexByte(s, '('); idx > 0 {
		s = s[:idx]
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return "", ""
	}
	for _, sep := range []string{"#", "::", "."} {
		if i := strings.LastIndex(s, sep); i >= 0 {
			left := strings.TrimSpace(s[:i])
			right := strings.TrimSpace(s[i+len(sep):])
			if right != "" {
				if dot := strings.LastIndex(left, "."); dot >= 0 {
					left = left[dot+1:]
				}
				return left, right
			}
		}
	}
	return "", s
}

func cleanReceiver(r string) string {
	r = strings.TrimSpace(r)
	r = strings.TrimPrefix(r, "*")
	if idx := strings.IndexAny(r, "[<"); idx > 0 {
		r = r[:idx]
	}
	return strings.TrimSpace(r)
}

func globForLanguage(lang Language) string {
	switch lang {
	case LangGo:
		return "*.go"
	case LangTypeScript:
		return "*.ts*"
	case LangJavaScript:
		return "*.js*"
	case LangPython:
		return "*.py"
	case LangJava:
		return "*.java"
	case LangRuby:
		return "*.rb"
	case LangCSharp:
		return "*.cs"
	case LangRust:
		return "*.rs"
	default:
		return ""
	}
}

type astWalker struct {
	tsLang   *gotreesitter.Language
	lang     Language
	filePath string
	src      []byte
	lines    []string
	out      *FileIndex
	methods  map[string][]string
}

func (w *astWalker) walk(node *gotreesitter.Node, scope, enclosingFn string) {
	if node == nil {
		return
	}
	if node.IsError() || node.IsMissing() {
		w.recordSyntaxError(node)
		return
	}
	kind := node.Type(w.tsLang)
	nextScope := scope
	nextFn := enclosingFn

	w.recordUnreachableInBlock(node, kind, enclosingFn)
	w.recordLocalBinding(node, kind, enclosingFn)

	switch w.lang {
	case LangGo:
		nextScope, nextFn = w.visitGo(node, kind, scope, enclosingFn)
	case LangTypeScript, LangJavaScript:
		nextScope, nextFn = w.visitTSJS(node, kind, scope, enclosingFn)
	case LangPython:
		nextScope, nextFn = w.visitPython(node, kind, scope, enclosingFn)
	case LangJava:
		nextScope, nextFn = w.visitJava(node, kind, scope, enclosingFn)
	case LangRuby:
		nextScope, nextFn = w.visitRuby(node, kind, scope, enclosingFn)
	case LangCSharp:
		nextScope, nextFn = w.visitCSharp(node, kind, scope, enclosingFn)
	case LangRust:
		nextScope, nextFn = w.visitRust(node, kind, scope, enclosingFn)
	}

	for i := range node.NamedChildCount() {
		w.walk(node.NamedChild(i), nextScope, nextFn)
	}
}

func (w *astWalker) addSym(def SymbolDef) {
	w.out.Symbols = append(w.out.Symbols, def)
	if def.Receiver != "" && (def.Kind == "method" || def.Kind == "function") {
		w.methods[def.Receiver] = appendUnique(w.methods[def.Receiver], def.Name)
	}
}

func (w *astWalker) lineText(line int) string {
	if line < 1 || line > len(w.lines) {
		return ""
	}
	s := strings.TrimSpace(w.lines[line-1])
	if len(s) > 180 {
		s = s[:180] + "…"
	}
	return s
}

func (w *astWalker) visitGo(node *gotreesitter.Node, kind, scope, enclosingFn string) (string, string) {
	switch kind {
	case "import_spec":
		if p := strings.Trim(fieldText(node, "path", w.tsLang, w.src), `"'`+"`"); p != "" {
			alias := fieldText(node, "name", w.tsLang, w.src)
			w.out.Imports = append(w.out.Imports, ImportSpec{Module: p, Alias: alias, Line: int(node.StartPoint().Row) + 1})
		}
	case "function_declaration":
		if name := fieldText(node, "name", w.tsLang, w.src); name != "" {
			def := w.makeDef(name, "function", "", node)
			fillParamsFromNode(&def, node.ChildByFieldName("parameters", w.tsLang), w.tsLang, w.src, LangGo)
			w.addSym(def)
			w.recordBindingsFromParams(scope, name, def.Params, def.Line)
			return scope, name
		}
	case "method_declaration":
		if name := fieldText(node, "name", w.tsLang, w.src); name != "" {
			recv := extractGoReceiver(node.ChildByFieldName("receiver", w.tsLang), w.src)
			def := w.makeDef(name, "method", recv, node)
			fillParamsFromNode(&def, node.ChildByFieldName("parameters", w.tsLang), w.tsLang, w.src, LangGo)
			w.addSym(def)
			w.recordBindingsFromParams(recv, recv+"."+name, def.Params, def.Line)
			return scope, recv + "." + name
		}
	case "type_spec":
		if name := fieldText(node, "name", w.tsLang, w.src); name != "" {
			typeNode := node.ChildByFieldName("type", w.tsLang)
			symKind := "type"
			if typeNode != nil {
				switch typeNode.Type(w.tsLang) {
				case "interface_type":
					symKind = "interface"
				case "struct_type":
					symKind = "struct"
					w.out.TypeImpls = append(w.out.TypeImpls, TypeImpl{
						TypeName: name,
						Path:     w.filePath,
						Line:     int(node.StartPoint().Row) + 1,
					})
				}
			}
			w.addSym(w.makeDef(name, symKind, "", node))
			return name, enclosingFn
		}
	case "method_elem":
		if name := fieldText(node, "name", w.tsLang, w.src); name != "" {
			def := w.makeDef(name, "method", scope, node)
			def.IsAbstract = true
			fillParamsFromNode(&def, node.ChildByFieldName("parameters", w.tsLang), w.tsLang, w.src, LangGo)
			w.addSym(def)
		}
	case "call_expression":
		w.recordCall(node, "function", "arguments", enclosingFn)
	}
	return scope, enclosingFn
}

func (w *astWalker) visitTSJS(node *gotreesitter.Node, kind, scope, enclosingFn string) (string, string) {
	switch kind {
	case "import_statement":
		srcNode := node.ChildByFieldName("source", w.tsLang)
		if srcNode != nil {
			mod := strings.Trim(srcNode.Text(w.src), `"'`)
			if mod != "" {
				names := extractTSImportNames(node.Text(w.src))
				w.out.Imports = append(w.out.Imports, ImportSpec{
					Module:   mod,
					Names:    names,
					Line:     int(node.StartPoint().Row) + 1,
					Relative: strings.HasPrefix(mod, "."),
				})
			}
		}
	case "export_statement":
		srcNode := node.ChildByFieldName("source", w.tsLang)
		if srcNode != nil {
			mod := strings.Trim(srcNode.Text(w.src), `"'`)
			if mod != "" {
				names := extractTSImportNames(node.Text(w.src))
				w.out.ReExports = append(w.out.ReExports, ImportSpec{
					Module:   mod,
					Names:    names,
					Line:     int(node.StartPoint().Row) + 1,
					Relative: strings.HasPrefix(mod, "."),
				})
			}
		}
	case "class_declaration", "abstract_class_declaration", "interface_declaration", "type_alias_declaration":
		if name := fieldText(node, "name", w.tsLang, w.src); name != "" {
			symKind := strings.TrimSuffix(kind, "_declaration")
			def := w.makeDef(name, symKind, "", node)
			if kind == "abstract_class_declaration" {
				def.IsAbstract = true
			}
			impls := extractTSImplements(def.Signature)
			def.Implements = impls
			w.addSym(def)
			for _, base := range impls {
				w.out.TypeImpls = append(w.out.TypeImpls, TypeImpl{
					TypeName:   name,
					Implements: base,
					Path:       w.filePath,
					Line:       def.Line,
					IsAbstract: kind == "abstract_class_declaration" || kind == "interface_declaration",
				})
			}
			return name, enclosingFn
		}
	case "function_declaration", "generator_function_declaration":
		if name := fieldText(node, "name", w.tsLang, w.src); name != "" {
			recv := scope
			if recv == "" && enclosingFn != "" {
				recv = enclosingFn
			}
			def := w.makeDef(name, "function", recv, node)
			fillParamsFromNode(&def, node.ChildByFieldName("parameters", w.tsLang), w.tsLang, w.src, w.lang)
			w.addSym(def)
			w.recordBindingsFromParams(scope, name, def.Params, def.Line)
			return scope, name
		}
	case "method_definition", "method_signature", "abstract_method_signature":
		// Object-literal shorthand methods (e.g. useMutation({ onError() {} }))
		// are not class members and must not collide across different objects.
		parent := node.Parent()
		inClassOrIface := parent != nil && (parent.Type(w.tsLang) == "class_body" || parent.Type(w.tsLang) == "interface_body" || parent.Type(w.tsLang) == "object_type")
		if !inClassOrIface {
			return scope, enclosingFn
		}
		if name := fieldText(node, "name", w.tsLang, w.src); name != "" {
			def := w.makeDef(name, "method", scope, node)
			def.IsAbstract = kind == "method_signature" || kind == "abstract_method_signature"
			def.IsStatic = strings.HasPrefix(strings.TrimSpace(def.Signature), "static ")
			fillParamsFromNode(&def, node.ChildByFieldName("parameters", w.tsLang), w.tsLang, w.src, w.lang)
			w.addSym(def)
			w.recordBindingsFromParams(scope, scope+"."+name, def.Params, def.Line)
			return scope, scope + "." + name
		}
	case "variable_declarator":
		val := node.ChildByFieldName("value", w.tsLang)
		if val != nil {
			vt := val.Type(w.tsLang)
			if vt == "arrow_function" || vt == "function_expression" || vt == "function" {
				if name := fieldText(node, "name", w.tsLang, w.src); name != "" {
					recv := scope
					if recv == "" && enclosingFn != "" {
						recv = enclosingFn
					}
					def := w.makeDef(name, "function", recv, node)
					fillParamsFromNode(&def, val.ChildByFieldName("parameters", w.tsLang), w.tsLang, w.src, w.lang)
					w.addSym(def)
					return scope, name
				}
			}
		}
	case "call_expression":
		w.recordCall(node, "function", "arguments", enclosingFn)
	}
	return scope, enclosingFn
}

func (w *astWalker) visitPython(node *gotreesitter.Node, kind, scope, enclosingFn string) (string, string) {
	switch kind {
	case "import_statement":
		txt := strings.TrimSpace(node.Text(w.src))
		for _, part := range strings.Split(strings.TrimPrefix(txt, "import "), ",") {
			mod, alias, _ := strings.Cut(strings.TrimSpace(part), " as ")
			mod = strings.TrimSpace(mod)
			if mod != "" {
				w.out.Imports = append(w.out.Imports, ImportSpec{Module: mod, Alias: strings.TrimSpace(alias), Line: int(node.StartPoint().Row) + 1})
			}
		}
	case "import_from_statement":
		txt := strings.TrimSpace(node.Text(w.src))
		if mod, names, ok := parsePythonFromImport(txt); ok {
			w.out.Imports = append(w.out.Imports, ImportSpec{
				Module:   mod,
				Names:    names,
				Line:     int(node.StartPoint().Row) + 1,
				Relative: strings.HasPrefix(mod, "."),
			})
		}
	case "class_definition":
		if name := fieldText(node, "name", w.tsLang, w.src); name != "" {
			def := w.makeDef(name, "class", scope, node)
			bases := extractPythonBases(def.Signature)
			def.Implements = bases
			isAbs := slices.Contains(bases, "ABC") || slices.Contains(bases, "Protocol")
			def.IsAbstract = isAbs
			w.addSym(def)
			for _, base := range bases {
				w.out.TypeImpls = append(w.out.TypeImpls, TypeImpl{
					TypeName:   name,
					Implements: base,
					Path:       w.filePath,
					Line:       def.Line,
					IsAbstract: isAbs,
				})
			}
			return name, enclosingFn
		}
	case "function_definition":
		if name := fieldText(node, "name", w.tsLang, w.src); name != "" {
			symKind := "function"
			if scope != "" {
				symKind = "method"
			}
			def := w.makeDef(name, symKind, scope, node)
			if parent := node.Parent(); parent != nil && parent.Type(w.tsLang) == "decorated_definition" {
				pt := parent.Text(w.src)
				if strings.Contains(pt, "@abstractmethod") {
					def.IsAbstract = true
				}
				if strings.Contains(pt, "@staticmethod") || strings.Contains(pt, "@classmethod") {
					def.IsStatic = true
				}
			}
			fillParamsFromNode(&def, node.ChildByFieldName("parameters", w.tsLang), w.tsLang, w.src, LangPython)
			w.addSym(def)
			fnName := name
			if scope != "" {
				fnName = scope + "." + name
			}
			w.recordBindingsFromParams(scope, fnName, def.Params, def.Line)
			return scope, fnName
		}
	case "call":
		w.recordCall(node, "function", "arguments", enclosingFn)
	}
	return scope, enclosingFn
}

func (w *astWalker) visitJava(node *gotreesitter.Node, kind, scope, enclosingFn string) (string, string) {
	switch kind {
	case "import_declaration":
		txt := strings.TrimSpace(node.Text(w.src))
		txt = strings.TrimSuffix(strings.TrimPrefix(txt, "import "), ";")
		txt = strings.TrimSpace(strings.TrimPrefix(txt, "static "))
		if txt != "" {
			w.out.Imports = append(w.out.Imports, ImportSpec{Module: txt, Line: int(node.StartPoint().Row) + 1})
		}
	case "class_declaration", "interface_declaration", "enum_declaration", "record_declaration":
		if name := fieldText(node, "name", w.tsLang, w.src); name != "" {
			symKind := strings.TrimSuffix(kind, "_declaration")
			def := w.makeDef(name, symKind, scope, node)
			isAbs := kind == "interface_declaration" || strings.Contains(def.Signature, "abstract ")
			def.IsAbstract = isAbs
			impls := extractJavaImplements(def.Signature)
			def.Implements = impls
			w.addSym(def)
			for _, base := range impls {
				w.out.TypeImpls = append(w.out.TypeImpls, TypeImpl{
					TypeName:   name,
					Implements: base,
					Path:       w.filePath,
					Line:       def.Line,
					IsAbstract: isAbs,
				})
			}
			return name, enclosingFn
		}
	case "method_declaration", "constructor_declaration":
		if name := fieldText(node, "name", w.tsLang, w.src); name != "" {
			symKind := "method"
			if kind == "constructor_declaration" {
				symKind = "constructor"
			}
			def := w.makeDef(name, symKind, scope, node)
			hasBody := node.ChildByFieldName("body", w.tsLang) != nil
			def.IsAbstract = !hasBody && !strings.Contains(def.Signature, "default ") && !strings.Contains(def.Signature, "static ")
			def.IsStatic = strings.Contains(def.Signature, "static ")
			fillParamsFromNode(&def, node.ChildByFieldName("parameters", w.tsLang), w.tsLang, w.src, LangJava)
			w.addSym(def)
			w.recordBindingsFromParams(scope, scope+"."+name, def.Params, def.Line)
			return scope, scope + "." + name
		}
	case "method_invocation":
		w.recordJavaCall(node, enclosingFn)
	}
	return scope, enclosingFn
}

func (w *astWalker) visitRuby(node *gotreesitter.Node, kind, scope, enclosingFn string) (string, string) {
	switch kind {
	case "class", "module":
		if name := fieldText(node, "name", w.tsLang, w.src); name != "" {
			def := w.makeDef(name, kind, scope, node)
			if kind == "class" {
				if sup := node.ChildByFieldName("superclass", w.tsLang); sup != nil {
					base := strings.TrimSpace(strings.TrimPrefix(sup.Text(w.src), "<"))
					if base != "" {
						def.Implements = []string{base}
						w.out.TypeImpls = append(w.out.TypeImpls, TypeImpl{
							TypeName:   name,
							Implements: base,
							Path:       w.filePath,
							Line:       def.Line,
						})
					}
				}
			}
			w.addSym(def)
			return name, enclosingFn
		}
	case "method", "singleton_method":
		if name := fieldText(node, "name", w.tsLang, w.src); name != "" {
			def := w.makeDef(name, "method", scope, node)
			def.IsStatic = kind == "singleton_method"
			fillParamsFromNode(&def, node.ChildByFieldName("parameters", w.tsLang), w.tsLang, w.src, LangRuby)
			w.addSym(def)
			return scope, scope + "#" + name
		}
	case "call":
		method := fieldText(node, "method", w.tsLang, w.src)
		if method == "require" || method == "require_relative" {
			if args := node.ChildByFieldName("arguments", w.tsLang); args != nil {
				mod := strings.Trim(strings.TrimSpace(args.Text(w.src)), `()"'`)
				if mod != "" {
					w.out.Imports = append(w.out.Imports, ImportSpec{
						Module:   mod,
						Line:     int(node.StartPoint().Row) + 1,
						Relative: method == "require_relative",
					})
				}
			}
		}
		if (method == "include" || method == "extend") && scope != "" {
			if args := node.ChildByFieldName("arguments", w.tsLang); args != nil {
				mod := strings.TrimSpace(strings.Trim(args.Text(w.src), "()"))
				if mod != "" {
					w.out.TypeImpls = append(w.out.TypeImpls, TypeImpl{
						TypeName:   scope,
						Implements: mod,
						Path:       w.filePath,
						Line:       int(node.StartPoint().Row) + 1,
					})
				}
			}
		}
		w.recordRubyCall(node, enclosingFn)
	}
	return scope, enclosingFn
}

func (w *astWalker) visitCSharp(node *gotreesitter.Node, kind, scope, enclosingFn string) (string, string) {
	switch kind {
	case "using_directive":
		txt := strings.TrimSpace(node.Text(w.src))
		txt = strings.TrimSuffix(strings.TrimPrefix(txt, "using "), ";")
		txt = strings.TrimSpace(strings.TrimPrefix(txt, "static "))
		if txt != "" {
			w.out.Imports = append(w.out.Imports, ImportSpec{Module: txt, Line: int(node.StartPoint().Row) + 1})
		}
	case "class_declaration", "interface_declaration", "struct_declaration", "record_declaration":
		if name := fieldText(node, "name", w.tsLang, w.src); name != "" {
			symKind := strings.TrimSuffix(kind, "_declaration")
			def := w.makeDef(name, symKind, scope, node)
			isAbs := kind == "interface_declaration" || strings.Contains(def.Signature, "abstract ")
			def.IsAbstract = isAbs
			impls := extractCSharpBaseList(def.Signature)
			def.Implements = impls
			w.addSym(def)
			for _, base := range impls {
				w.out.TypeImpls = append(w.out.TypeImpls, TypeImpl{
					TypeName:   name,
					Implements: base,
					Path:       w.filePath,
					Line:       def.Line,
					IsAbstract: isAbs,
				})
			}
			return name, enclosingFn
		}
	case "method_declaration", "constructor_declaration":
		if name := fieldText(node, "name", w.tsLang, w.src); name != "" {
			symKind := "method"
			if kind == "constructor_declaration" {
				symKind = "constructor"
			}
			def := w.makeDef(name, symKind, scope, node)
			hasBody := node.ChildByFieldName("body", w.tsLang) != nil || strings.Contains(node.Text(w.src), "=>")
			def.IsAbstract = !hasBody
			def.IsStatic = strings.Contains(def.Signature, "static ")
			fillParamsFromNode(&def, node.ChildByFieldName("parameters", w.tsLang), w.tsLang, w.src, LangCSharp)
			w.addSym(def)
			w.recordBindingsFromParams(scope, scope+"."+name, def.Params, def.Line)
			return scope, scope + "." + name
		}
	case "invocation_expression":
		w.recordCall(node, "function", "arguments", enclosingFn)
	}
	return scope, enclosingFn
}

func (w *astWalker) visitRust(node *gotreesitter.Node, kind, scope, enclosingFn string) (string, string) {
	switch kind {
	case "use_declaration":
		txt := strings.TrimSpace(node.Text(w.src))
		txt = strings.TrimSuffix(strings.TrimPrefix(txt, "use "), ";")
		if txt != "" {
			w.out.Imports = append(w.out.Imports, ImportSpec{Module: strings.TrimSpace(txt), Line: int(node.StartPoint().Row) + 1})
		}
	case "mod_item":
		if name := fieldText(node, "name", w.tsLang, w.src); name != "" && node.ChildByFieldName("body", w.tsLang) == nil {
			w.out.Imports = append(w.out.Imports, ImportSpec{Module: name, Relative: true, Line: int(node.StartPoint().Row) + 1})
		}
	case "struct_item", "enum_item", "trait_item":
		if name := fieldText(node, "name", w.tsLang, w.src); name != "" {
			symKind := strings.TrimSuffix(kind, "_item")
			def := w.makeDef(name, symKind, scope, node)
			def.IsAbstract = kind == "trait_item"
			w.addSym(def)
			return name, enclosingFn
		}
	case "impl_item":
		typ := cleanReceiver(fieldText(node, "type", w.tsLang, w.src))
		trait := cleanReceiver(fieldText(node, "trait", w.tsLang, w.src))
		if typ != "" && trait != "" {
			w.out.TypeImpls = append(w.out.TypeImpls, TypeImpl{
				TypeName:   typ,
				Implements: trait,
				Path:       w.filePath,
				Line:       int(node.StartPoint().Row) + 1,
			})
		}
		if typ != "" {
			return typ, enclosingFn
		}
	case "function_item", "function_signature_item":
		if name := fieldText(node, "name", w.tsLang, w.src); name != "" {
			symKind := "function"
			if scope != "" {
				symKind = "method"
			}
			def := w.makeDef(name, symKind, scope, node)
			def.IsAbstract = kind == "function_signature_item"
			fillParamsFromNode(&def, node.ChildByFieldName("parameters", w.tsLang), w.tsLang, w.src, LangRust)
			w.addSym(def)
			return scope, name
		}
	case "call_expression":
		w.recordCall(node, "function", "arguments", enclosingFn)
	}
	return scope, enclosingFn
}

func (w *astWalker) makeDef(name, kind, receiver string, node *gotreesitter.Node) SymbolDef {
	sig := headerSignature(node.Text(w.src))
	return SymbolDef{
		Name:       name,
		Kind:       kind,
		Signature:  sig,
		Path:       w.filePath,
		Line:       int(node.StartPoint().Row) + 1,
		EndLine:    int(node.EndPoint().Row) + 1,
		Receiver:   receiver,
		ReturnType: extractReturnTypeFromSignature(w.lang, sig),
		Source:     "tree-sitter",
	}
}

func (w *astWalker) recordCall(node *gotreesitter.Node, fnField, argsField, enclosingFn string) {
	fnNode := node.ChildByFieldName(fnField, w.tsLang)
	argsNode := node.ChildByFieldName(argsField, w.tsLang)
	if fnNode == nil {
		return
	}
	recv, callee := splitSymbolQuery(fnNode.Text(w.src))
	if callee == "" || len(callee) < 2 {
		return
	}
	argc, spread, kwArgs := countCallArgsWithKeywords(argsNode, w.tsLang, w.src)
	line := int(node.StartPoint().Row) + 1
	w.out.Calls = append(w.out.Calls, CallSite{
		Callee:      callee,
		Receiver:    recv,
		ArgCount:    argc,
		KeywordArgs: kwArgs,
		HasSpread:   spread,
		Path:        w.filePath,
		Line:        line,
		Enclosing:   enclosingFn,
		Snippet:     w.lineText(line),
	})
}

func (w *astWalker) recordJavaCall(node *gotreesitter.Node, enclosingFn string) {
	name := fieldText(node, "name", w.tsLang, w.src)
	if name == "" {
		return
	}
	recv := fieldText(node, "object", w.tsLang, w.src)
	argsNode := node.ChildByFieldName("arguments", w.tsLang)
	argc, spread := countCallArgs(argsNode, w.tsLang, w.src)
	line := int(node.StartPoint().Row) + 1
	w.out.Calls = append(w.out.Calls, CallSite{
		Callee:    name,
		Receiver:  recv,
		ArgCount:  argc,
		HasSpread: spread,
		Path:      w.filePath,
		Line:      line,
		Enclosing: enclosingFn,
		Snippet:   w.lineText(line),
	})
}

func (w *astWalker) recordRubyCall(node *gotreesitter.Node, enclosingFn string) {
	name := fieldText(node, "method", w.tsLang, w.src)
	if name == "" {
		return
	}
	recv := fieldText(node, "receiver", w.tsLang, w.src)
	argsNode := node.ChildByFieldName("arguments", w.tsLang)
	argc, spread := countCallArgs(argsNode, w.tsLang, w.src)
	line := int(node.StartPoint().Row) + 1
	w.out.Calls = append(w.out.Calls, CallSite{
		Callee:    name,
		Receiver:  recv,
		ArgCount:  argc,
		HasSpread: spread,
		Path:      w.filePath,
		Line:      line,
		Enclosing: enclosingFn,
		Snippet:   w.lineText(line),
	})
}

func countCallArgs(argsNode *gotreesitter.Node, tsLang *gotreesitter.Language, src []byte) (int, bool) {
	c, spread, _ := countCallArgsWithKeywords(argsNode, tsLang, src)
	return c, spread
}

func countCallArgsWithKeywords(argsNode *gotreesitter.Node, tsLang *gotreesitter.Language, src []byte) (int, bool, []string) {
	if argsNode == nil {
		return 0, false, nil
	}
	count := 0
	spread := false
	var kwArgs []string
	for i := range argsNode.NamedChildCount() {
		ch := argsNode.NamedChild(i)
		if ch == nil {
			continue
		}
		ct := ch.Type(tsLang)
		if ct == "comment" || ct == "block" || ct == "do_block" {
			continue
		}
		if ct == "keyword_argument" {
			if kw := fieldText(ch, "name", tsLang, src); kw != "" {
				kwArgs = append(kwArgs, kw)
			}
		}
		txt := strings.TrimSpace(ch.Text(src))
		if strings.HasPrefix(txt, "...") || strings.HasSuffix(txt, "...") || strings.HasPrefix(txt, "*") || ct == "spread_element" || ct == "list_splat" || ct == "dictionary_splat" || ct == "splat_argument" {
			spread = true
		}
		count++
	}
	return count, spread, kwArgs
}

func fillParamsFromNode(def *SymbolDef, paramNode *gotreesitter.Node, tsLang *gotreesitter.Language, src []byte, lang Language) {
	if paramNode == nil {
		return
	}
	minP, maxP := 0, 0
	variadic := false
	var params []string

	for i := range paramNode.NamedChildCount() {
		ch := paramNode.NamedChild(i)
		if ch == nil {
			continue
		}
		ct := ch.Type(tsLang)
		if ct == "comment" {
			continue
		}
		txt := strings.TrimSpace(ch.Text(src))
		if txt == "" {
			continue
		}
		// Callers pass explicit arguments only, so receiver bindings do not count toward call arity.
		if i == 0 && (txt == "self" || txt == "cls" || txt == "&self" || txt == "&mut self" || txt == "mut self" || strings.HasPrefix(txt, "this ") || txt == "this") {
			continue
		}
		if ct == "variadic_parameter_declaration" || ct == "rest_pattern" || ct == "list_splat_pattern" || ct == "dictionary_splat_pattern" || ct == "splat_parameter" || ct == "hash_splat_parameter" || ct == "spread_parameter" || strings.HasPrefix(txt, "...") || strings.HasPrefix(txt, "*") || strings.Contains(txt, "...") || strings.HasPrefix(txt, "params ") {
			variadic = true
			params = append(params, txt)
			continue
		}
		if ct == "block_parameter" || ct == "keyword_separator" || ct == "positional_separator" {
			continue
		}
		// In Go, `a, b int` is one parameter_declaration with 2 identifiers.
		if lang == LangGo && ct == "parameter_declaration" {
			names := countGoParamNames(ch, tsLang)
			minP += names
			maxP += names
			params = append(params, txt)
			continue
		}
		isOptional := ct == "optional_parameter" || ct == "default_parameter" || ct == "typed_default_parameter" || ct == "optional_keyword_parameter" || strings.Contains(txt, "=") || strings.Contains(txt, "?:")
		if isOptional {
			maxP++
		} else {
			minP++
			maxP++
		}
		params = append(params, txt)
	}

	def.MinParams = minP
	if variadic {
		def.MaxParams = -1
		def.IsVariadic = true
	} else {
		def.MaxParams = maxP
	}
	def.ParamKnown = true
	def.Params = params
}

func countGoParamNames(paramDecl *gotreesitter.Node, tsLang *gotreesitter.Language) int {
	ids := 0
	for i := range paramDecl.NamedChildCount() {
		ch := paramDecl.NamedChild(i)
		if ch != nil && ch.Type(tsLang) == "identifier" {
			ids++
		}
	}
	if ids == 0 {
		return 1
	}
	return ids
}

var (
	tsImportNamesRe = regexp.MustCompile(`\{([^}]+)\}`)
	tsImplementsRe  = regexp.MustCompile(`\b(?:extends|implements)\s+([A-Za-z0-9_.,\s<>]+)`)
	javaImplsRe     = regexp.MustCompile(`\b(?:extends|implements)\s+([A-Za-z0-9_.,\s<>]+)`)
	pyBasesRe       = regexp.MustCompile(`class\s+[A-Za-z_][A-Za-z0-9_]*\s*\(([^)]+)\)`)
	csBaseListRe    = regexp.MustCompile(`:\s*([A-Za-z0-9_.,\s<>]+)`)
)

func extractTSImportNames(stmt string) []string {
	var out []string
	if m := tsImportNamesRe.FindStringSubmatch(stmt); len(m) > 1 {
		for _, part := range strings.Split(m[1], ",") {
			name, _, _ := strings.Cut(strings.TrimSpace(part), " as ")
			name = strings.TrimSpace(strings.TrimPrefix(name, "type "))
			if name != "" {
				out = append(out, name)
			}
		}
	}
	return out
}

func parsePythonFromImport(stmt string) (string, []string, bool) {
	rest, ok := strings.CutPrefix(stmt, "from ")
	if !ok {
		return "", nil, false
	}
	mod, imported, ok := strings.Cut(rest, " import ")
	if !ok {
		return "", nil, false
	}
	mod = strings.TrimSpace(mod)
	imported = strings.Trim(strings.TrimSpace(imported), "()")
	var names []string
	for _, part := range strings.Split(imported, ",") {
		name, _, _ := strings.Cut(strings.TrimSpace(part), " as ")
		name = strings.TrimSpace(name)
		if name != "" && name != "*" {
			names = append(names, name)
		}
	}
	return mod, names, mod != ""
}

func splitTypeList(raw string) []string {
	// Strip generic parameters so Map<K, V> does not split on the inner comma.
	var clean strings.Builder
	depth := 0
	for _, r := range raw {
		switch r {
		case '<':
			depth++
		case '>':
			if depth > 0 {
				depth--
			}
		default:
			if depth == 0 {
				clean.WriteRune(r)
			}
		}
	}
	var out []string
	for _, part := range strings.Split(clean.String(), ",") {
		tok := strings.TrimSpace(part)
		if tok == "" {
			continue
		}
		if fields := strings.Fields(tok); len(fields) > 0 {
			tok = fields[0]
		}
		if dot := strings.LastIndex(tok, "."); dot >= 0 {
			tok = tok[dot+1:]
		}
		if tok != "" && tok != "where" {
			out = appendUnique(out, tok)
		}
	}
	return out
}

func extractTSImplements(sig string) []string {
	var out []string
	for _, m := range tsImplementsRe.FindAllStringSubmatch(sig, 4) {
		if len(m) > 1 {
			for _, t := range splitTypeList(m[1]) {
				out = appendUnique(out, t)
			}
		}
	}
	return out
}

func extractJavaImplements(sig string) []string {
	var out []string
	for _, m := range javaImplsRe.FindAllStringSubmatch(sig, 4) {
		if len(m) > 1 {
			for _, t := range splitTypeList(m[1]) {
				out = appendUnique(out, t)
			}
		}
	}
	return out
}

func extractPythonBases(sig string) []string {
	m := pyBasesRe.FindStringSubmatch(sig)
	if len(m) < 2 {
		return nil
	}
	return splitTypeList(m[1])
}

func extractCSharpBaseList(sig string) []string {
	if idx := strings.Index(sig, " where "); idx > 0 {
		sig = sig[:idx]
	}
	m := csBaseListRe.FindStringSubmatch(sig)
	if len(m) < 2 {
		return nil
	}
	return splitTypeList(m[1])
}

func fieldText(node *gotreesitter.Node, field string, tsLang *gotreesitter.Language, src []byte) string {
	child := node.ChildByFieldName(field, tsLang)
	if child == nil {
		return ""
	}
	return strings.TrimSpace(child.Text(src))
}

func headerSignature(text string) string {
	s := strings.TrimSpace(text)
	if idx := strings.IndexByte(s, '{'); idx > 0 {
		s = s[:idx]
	}
	if nl := strings.IndexByte(s, '\n'); nl > 0 {
		first := strings.TrimSpace(s[:nl])
		if strings.HasSuffix(first, ":") || strings.Contains(first, ")") || strings.HasPrefix(first, "def ") || strings.HasPrefix(first, "class ") || strings.HasPrefix(first, "module ") {
			s = first
		} else {
			lines := strings.Split(s, "\n")
			if len(lines) > 3 {
				lines = lines[:3]
			}
			s = strings.Join(lines, " ")
		}
	}
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 220 {
		s = s[:220] + "…"
	}
	return s
}

var goReceiverTypeRe = regexp.MustCompile(`\*?([A-Za-z_][A-Za-z0-9_]*)(?:\[[^\]]*\])?\s*\)\s*$`)

func extractGoReceiver(recvNode *gotreesitter.Node, src []byte) string {
	if recvNode == nil {
		return ""
	}
	text := strings.TrimSpace(recvNode.Text(src))
	if m := goReceiverTypeRe.FindStringSubmatch(text); len(m) > 1 {
		return m[1]
	}
	return ""
}
