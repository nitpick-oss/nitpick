package grounding

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const maxGoTypesPackages = 24

// GoTypeAnalyzer runs Go's bundled go/parser and go/types in-process over
// changed and imported in-repo packages, gracefully stubbing unavailable
// third-party modules so Go symbol resolution, interface implementation
// checks, and changed-line diagnostics work with zero external binaries.
type GoTypeAnalyzer struct {
	worktreeRoot string
	reader       FileReader
	budget       time.Duration

	mu       sync.Mutex
	fset     *token.FileSet
	modPath  string
	modRoot  string
	modReady bool
	pkgs     map[string]*goCheckedPkg
	stdImp   types.Importer
}

type goCheckedPkg struct {
	importPath string
	dir        string
	pkg        *types.Package
	info       *types.Info
	files      map[string]*ast.File
	stubbed    map[string]bool
	errors     []types.Error
	parseErrs  []Diagnostic
}

// NewGoTypeAnalyzer builds an in-process Go analyzer bound to worktreeRoot and
// reader with the given analysis timeout budget.
func NewGoTypeAnalyzer(worktreeRoot string, reader FileReader, budget time.Duration) *GoTypeAnalyzer {
	if budget <= 0 {
		budget = 20 * time.Second
	}
	return &GoTypeAnalyzer{
		worktreeRoot: strings.TrimSpace(worktreeRoot),
		reader:       reader,
		budget:       budget,
		fset:         token.NewFileSet(),
		pkgs:         map[string]*goCheckedPkg{},
		stdImp:       importer.Default(),
	}
}

// CheckFiles type-checks the Go packages containing paths and runs in-process
// printf and unreachable checks, returning a normalized TypecheckReport.
func (a *GoTypeAnalyzer) CheckFiles(ctx context.Context, paths []string, sources map[string]string) TypecheckReport {
	rep := TypecheckReport{
		Tool:     "go/types",
		Language: LangGo,
		Coverage: CoverageUnavailable,
	}
	if a == nil || len(paths) == 0 {
		return rep
	}
	var goPaths []string
	for _, p := range paths {
		if DetectLanguage(p) == LangGo {
			goPaths = appendUnique(goPaths, filepath.ToSlash(filepath.Clean(p)))
		}
	}
	if len(goPaths) == 0 {
		return rep
	}

	runCtx, cancel := context.WithTimeout(ctx, a.budget)
	defer cancel()

	a.mu.Lock()
	defer a.mu.Unlock()

	a.ensureModuleInfo(runCtx, goPaths[0])

	fileSet := map[string]bool{}
	dirs := map[string]bool{}
	for _, p := range goPaths {
		fileSet[p] = true
		d := path.Dir(p)
		if d == "." {
			d = ""
		}
		dirs[d] = true
	}

	anyStubbed := false
	anyChecked := false
	seenDiag := map[string]bool{}
	addDiag := func(d Diagnostic) {
		if !fileSet[d.Path] || d.Line <= 0 {
			return
		}
		key := fmt.Sprintf("%s:%d:%s:%s", d.Path, d.Line, d.Code, d.Message)
		if seenDiag[key] {
			return
		}
		seenDiag[key] = true
		rep.Diagnostics = append(rep.Diagnostics, d)
	}

	for _, dir := range sortedMapKeys(dirs) {
		if runCtx.Err() != nil {
			rep.Degraded = true
			rep.Reason = "go/types analysis budget exceeded"
			break
		}
		checked := a.checkDirLocked(runCtx, dir, sources, true)
		if checked == nil || checked.pkg == nil {
			continue
		}
		anyChecked = true
		if len(checked.stubbed) > 0 {
			anyStubbed = true
		}
		for _, pd := range checked.parseErrs {
			addDiag(pd)
		}
		for _, terr := range checked.errors {
			if d, ok := a.convertTypeError(checked, terr); ok {
				addDiag(d)
			}
		}
		for rel, af := range checked.files {
			if !fileSet[rel] {
				continue
			}
			for _, d := range checkGoPrintfAST(a.fset, rel, af) {
				addDiag(d)
			}
			for _, d := range checkGoUnreachableAST(a.fset, rel, af) {
				addDiag(d)
			}
		}
	}

	if !anyChecked {
		rep.Coverage = CoverageUnavailable
		rep.Reason = "no Go packages loaded"
		return rep
	}
	if rep.Degraded {
		rep.Coverage = CoveragePartial
		return rep
	}
	if anyStubbed {
		rep.Coverage = CoverageInRepoComplete
		rep.Reason = "in-repo Go packages type-checked; unavailable third-party modules stubbed"
		return rep
	}
	rep.Coverage = CoverageComplete
	return rep
}

// ResolveDefinition resolves symbol at (pathHint, lineHint) using go/types
// Uses and Defs tables, returning exact file:line and Go type signature.
func (a *GoTypeAnalyzer) ResolveDefinition(ctx context.Context, symbol, pathHint string, lineHint int, sources map[string]string) []SymbolDef {
	if a == nil || DetectLanguage(pathHint) != LangGo {
		return nil
	}
	runCtx, cancel := context.WithTimeout(ctx, min(a.budget, 5*time.Second))
	defer cancel()

	a.mu.Lock()
	defer a.mu.Unlock()

	a.ensureModuleInfo(runCtx, pathHint)
	dir := path.Dir(pathHint)
	if dir == "." {
		dir = ""
	}
	checked := a.checkDirLocked(runCtx, dir, sources, true)
	if checked == nil || checked.info == nil {
		return nil
	}
	recv, name := splitSymbolQuery(symbol)
	if name == "" {
		return nil
	}
	af := checked.files[pathHint]
	if af == nil {
		return nil
	}

	var matchedObj types.Object
	// 1. Prefer an identifier at lineHint matching name in Uses or Defs.
	for id, obj := range checked.info.Uses {
		if obj == nil || id.Name != name {
			continue
		}
		pos := a.fset.Position(id.Pos())
		if a.relPath(pos.Filename) != pathHint {
			continue
		}
		if lineHint > 0 && pos.Line != lineHint {
			continue
		}
		if recv != "" && !goObjectMatchesReceiver(obj, recv) {
			continue
		}
		matchedObj = obj
		break
	}
	if matchedObj == nil {
		for id, obj := range checked.info.Defs {
			if obj == nil || id.Name != name {
				continue
			}
			pos := a.fset.Position(id.Pos())
			if a.relPath(pos.Filename) != pathHint {
				continue
			}
			if lineHint > 0 && pos.Line != lineHint {
				continue
			}
			if recv != "" && !goObjectMatchesReceiver(obj, recv) {
				continue
			}
			matchedObj = obj
			break
		}
	}
	if matchedObj == nil {
		return nil
	}
	defPos := a.fset.Position(matchedObj.Pos())
	defRel := a.relPath(defPos.Filename)
	if defRel == "" || defPos.Line <= 0 {
		return nil
	}
	sig := types.ObjectString(matchedObj, func(p *types.Package) string {
		if p == nil {
			return ""
		}
		return p.Name()
	})
	return []SymbolDef{{
		Name:      matchedObj.Name(),
		Kind:      goObjectKind(matchedObj),
		Signature: sig,
		Path:      defRel,
		Line:      defPos.Line,
		Receiver:  goObjectReceiver(matchedObj),
		Source:    "go/types",
	}}
}

// FindImplementations uses types.Implements across loaded Go packages to find
// exact concrete implementers of interface ifaceName.
func (a *GoTypeAnalyzer) FindImplementations(ctx context.Context, ifaceName, pathHint string, sources map[string]string) ([]TypeImpl, []string) {
	if a == nil || DetectLanguage(pathHint) != LangGo {
		return nil, nil
	}
	runCtx, cancel := context.WithTimeout(ctx, min(a.budget, 5*time.Second))
	defer cancel()

	a.mu.Lock()
	defer a.mu.Unlock()

	a.ensureModuleInfo(runCtx, pathHint)
	dir := path.Dir(pathHint)
	if dir == "." {
		dir = ""
	}
	checked := a.checkDirLocked(runCtx, dir, sources, true)
	if checked == nil || checked.pkg == nil {
		return nil, nil
	}
	_, cleanName := splitSymbolQuery(ifaceName)
	obj := checked.pkg.Scope().Lookup(cleanName)
	if obj == nil {
		return nil, nil
	}
	tn, ok := obj.(*types.TypeName)
	if !ok {
		return nil, nil
	}
	iface, ok := tn.Type().Underlying().(*types.Interface)
	if !ok || iface.NumMethods() == 0 {
		return nil, nil
	}

	required := make([]string, 0, iface.NumMethods())
	for i := range iface.NumMethods() {
		required = append(required, iface.Method(i).Name())
	}

	var impls []TypeImpl
	seen := map[string]bool{}
	for _, p := range a.pkgs {
		if p == nil || p.pkg == nil {
			continue
		}
		scope := p.pkg.Scope()
		for _, name := range scope.Names() {
			candObj := scope.Lookup(name)
			candTN, ok := candObj.(*types.TypeName)
			if !ok || candTN == tn {
				continue
			}
			if _, isIface := candTN.Type().Underlying().(*types.Interface); isIface {
				continue
			}
			if !types.Implements(candTN.Type(), iface) && !types.Implements(types.NewPointer(candTN.Type()), iface) {
				continue
			}
			pos := a.fset.Position(candTN.Pos())
			rel := a.relPath(pos.Filename)
			if rel == "" {
				continue
			}
			key := rel + ":" + candTN.Name()
			if seen[key] {
				continue
			}
			seen[key] = true
			ms := types.NewMethodSet(types.NewPointer(candTN.Type()))
			methods := make([]string, 0, ms.Len())
			for i := range ms.Len() {
				methods = append(methods, ms.At(i).Obj().Name())
			}
			impls = append(impls, TypeImpl{
				TypeName:   candTN.Name(),
				Implements: cleanName,
				Path:       rel,
				Line:       pos.Line,
				Methods:    methods,
			})
		}
	}
	return impls, required
}

func (a *GoTypeAnalyzer) ensureModuleInfo(ctx context.Context, samplePath string) {
	if a.modReady {
		return
	}
	a.modReady = true
	dir := path.Dir(samplePath)
	if dir == "." {
		dir = ""
	}
	cur := dir
	for range 8 {
		gm := "go.mod"
		if cur != "" {
			gm = path.Join(cur, "go.mod")
		}
		raw, err := a.readRepoFile(ctx, gm)
		if err == nil && len(raw) > 0 {
			for _, line := range strings.Split(string(raw), "\n") {
				if mod, ok := strings.CutPrefix(strings.TrimSpace(line), "module "); ok {
					a.modPath = strings.TrimSpace(mod)
					a.modRoot = cur
					return
				}
			}
		}
		if cur == "" {
			break
		}
		parent := path.Dir(cur)
		if parent == "." || parent == cur {
			cur = ""
		} else {
			cur = parent
		}
	}
}

func (a *GoTypeAnalyzer) importPathForDir(dir string) string {
	dir = strings.TrimPrefix(path.Clean(dir), "./")
	if dir == "." {
		dir = ""
	}
	if a.modPath == "" {
		if dir == "" {
			return "main"
		}
		return dir
	}
	rel := dir
	if a.modRoot != "" {
		rel = strings.TrimPrefix(strings.TrimPrefix(dir, a.modRoot), "/")
	}
	if rel == "" {
		return a.modPath
	}
	return path.Join(a.modPath, rel)
}

func (a *GoTypeAnalyzer) dirForImportPath(impPath string) (string, bool) {
	if a.modPath == "" {
		return "", false
	}
	if impPath == a.modPath {
		return a.modRoot, true
	}
	sub, ok := strings.CutPrefix(impPath, a.modPath+"/")
	if !ok {
		return "", false
	}
	if a.modRoot == "" {
		return sub, true
	}
	return path.Join(a.modRoot, sub), true
}

func (a *GoTypeAnalyzer) checkDirLocked(ctx context.Context, dir string, sources map[string]string, includeTests bool) *goCheckedPkg {
	impPath := a.importPathForDir(dir)
	cacheKey := impPath
	if includeTests {
		cacheKey += "#with_tests"
	}
	if cached, ok := a.pkgs[cacheKey]; ok {
		return cached
	}
	if len(a.pkgs) >= maxGoTypesPackages || ctx.Err() != nil {
		return nil
	}

	// Reserve slot first to break any circular import attempts cleanly.
	placeholder := &goCheckedPkg{
		importPath: impPath,
		dir:        dir,
		files:      map[string]*ast.File{},
		stubbed:    map[string]bool{},
	}
	a.pkgs[cacheKey] = placeholder

	fileNames := a.listGoFilesInDir(dir, sources)
	if len(fileNames) == 0 {
		delete(a.pkgs, cacheKey)
		return nil
	}

	var mainFiles []*ast.File
	var mainPkgName string
	for _, rel := range fileNames {
		if ctx.Err() != nil {
			break
		}
		isTest := strings.HasSuffix(rel, "_test.go")
		if isTest && !includeTests {
			continue
		}
		raw, err := a.readGoFile(ctx, rel, sources)
		if err != nil || len(raw) == 0 || !goBuildTagMatchesCurrent(raw) {
			continue
		}
		absName := a.virtualPath(rel)
		af, parseErr := parser.ParseFile(a.fset, absName, raw, parser.ParseComments)
		if af == nil || af.Name == nil {
			continue
		}
		if parseErr != nil {
			placeholder.parseErrs = append(placeholder.parseErrs, parseGoSyntaxErr(rel, parseErr)...)
		}
		if isTest && strings.HasSuffix(af.Name.Name, "_test") {
			// External _test packages belong to a separate package namespace; skip
			// mixing them into the main package so they do not trigger package-name errors.
			continue
		}
		if mainPkgName == "" {
			mainPkgName = af.Name.Name
		} else if af.Name.Name != mainPkgName {
			continue
		}
		placeholder.files[rel] = af
		mainFiles = append(mainFiles, af)
	}
	if len(mainFiles) == 0 {
		delete(a.pkgs, cacheKey)
		return nil
	}

	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{},
		Defs:  map[*ast.Ident]types.Object{},
		Uses:  map[*ast.Ident]types.Object{},
	}
	imp := &inRepoGoImporter{
		ctx:     ctx,
		a:       a,
		sources: sources,
		stubbed: placeholder.stubbed,
	}
	conf := types.Config{
		Importer:                 imp,
		DisableUnusedImportCheck: true,
		Error: func(err error) {
			var te types.Error
			if errors.As(err, &te) {
				placeholder.errors = append(placeholder.errors, te)
			}
		},
	}
	pkg, _ := conf.Check(impPath, a.fset, mainFiles, info)
	placeholder.pkg = pkg
	placeholder.info = info
	return placeholder
}

type inRepoGoImporter struct {
	ctx     context.Context
	a       *GoTypeAnalyzer
	sources map[string]string
	stubbed map[string]bool
}

func (im *inRepoGoImporter) Import(pathStr string) (*types.Package, error) {
	if pathStr == "unsafe" {
		return types.Unsafe, nil
	}
	// 1. In-repo package: type-check from source in the same FileSet.
	if dir, ok := im.a.dirForImportPath(pathStr); ok {
		checked := im.a.checkDirLocked(im.ctx, dir, im.sources, false)
		if checked != nil && checked.pkg != nil {
			for k := range checked.stubbed {
				im.stubbed[k] = true
			}
			return checked.pkg, nil
		}
	}
	// 2. Standard library package (no dot in first segment): use Go's default importer.
	firstSeg, _, _ := strings.Cut(pathStr, "/")
	if !strings.Contains(firstSeg, ".") && im.a.stdImp != nil {
		if pkg, err := im.a.stdImp.Import(pathStr); err == nil && pkg != nil {
			return pkg, nil
		}
	}
	// 3. Unavailable third-party package: record as stubbed and return an empty
	// placeholder so type-checking continues over in-repo symbols cleanly.
	im.stubbed[pathStr] = true
	shortName := path.Base(pathStr)
	if strings.HasPrefix(shortName, "v") && len(shortName) > 1 {
		if _, err := strconv.Atoi(shortName[1:]); err == nil {
			shortName = path.Base(path.Dir(pathStr))
		}
	}
	pkg := types.NewPackage(pathStr, shortName)
	pkg.MarkComplete()
	return pkg, nil
}

func (a *GoTypeAnalyzer) convertTypeError(checked *goCheckedPkg, te types.Error) (Diagnostic, bool) {
	msg := strings.TrimSpace(te.Msg)
	if msg == "" {
		return Diagnostic{}, false
	}
	pos := a.fset.Position(te.Pos)
	rel := a.relPath(pos.Filename)
	if rel == "" || pos.Line <= 0 {
		return Diagnostic{}, false
	}
	// When any external module was stubbed, filter out cascading errors caused
	// by missing external symbols/types so false positives stay strictly zero.
	if len(checked.stubbed) > 0 {
		if !isSafePartialGoTypeError(msg) {
			return Diagnostic{}, false
		}
	}
	return Diagnostic{
		Tool:     "go/types",
		Path:     rel,
		Line:     pos.Line,
		Column:   pos.Column,
		Severity: "error",
		Code:     "typecheck",
		Message:  msg,
	}, true
}

func isSafePartialGoTypeError(msg string) bool {
	lower := strings.ToLower(msg)
	for _, noise := range []string{
		"invalid type",
		"not declared by package",
		"undefined:",
		"cannot infer",
		"could not import",
		"has no field or method",
		"not a type",
		"undeclared name",
		"cannot use",
		"cannot assign",
		"mismatched types",
		"does not implement",
	} {
		if strings.Contains(lower, noise) {
			return false
		}
	}
	for _, safe := range []string{
		"too many arguments",
		"not enough arguments",
		"redeclared in this block",
		"wrong number of return values",
		"declared and not used",
		"no new variables on left side",
	} {
		if strings.Contains(lower, safe) {
			return true
		}
	}
	return false
}

func (a *GoTypeAnalyzer) listGoFilesInDir(dir string, sources map[string]string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(rel string) {
		rel = filepath.ToSlash(filepath.Clean(rel))
		if !strings.HasSuffix(rel, ".go") || seen[rel] {
			return
		}
		seen[rel] = true
		out = append(out, rel)
	}
	if a.worktreeRoot != "" {
		absDir := a.worktreeRoot
		if dir != "" {
			absDir = filepath.Join(a.worktreeRoot, filepath.FromSlash(dir))
		}
		if entries, err := os.ReadDir(absDir); err == nil {
			for _, ent := range entries {
				if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".go") {
					continue
				}
				rel := ent.Name()
				if dir != "" {
					rel = path.Join(dir, ent.Name())
				}
				add(rel)
			}
		}
	}
	for p := range sources {
		if !strings.HasSuffix(p, ".go") {
			continue
		}
		d := path.Dir(p)
		if d == "." {
			d = ""
		}
		if d == dir {
			add(p)
		}
	}
	slices.Sort(out)
	return out
}

func (a *GoTypeAnalyzer) readGoFile(ctx context.Context, rel string, sources map[string]string) ([]byte, error) {
	if s, ok := sources[rel]; ok && s != "" {
		return []byte(s), nil
	}
	return a.readRepoFile(ctx, rel)
}

func (a *GoTypeAnalyzer) readRepoFile(ctx context.Context, rel string) ([]byte, error) {
	if a.reader != nil {
		if raw, err := a.reader.ReadFile(ctx, rel); err == nil && len(raw) > 0 {
			return raw, nil
		}
	}
	if a.worktreeRoot != "" {
		return os.ReadFile(filepath.Join(a.worktreeRoot, filepath.FromSlash(rel)))
	}
	return nil, os.ErrNotExist
}

func (a *GoTypeAnalyzer) virtualPath(rel string) string {
	if a.worktreeRoot != "" {
		return filepath.Join(a.worktreeRoot, filepath.FromSlash(rel))
	}
	return rel
}

func (a *GoTypeAnalyzer) relPath(filePath string) string {
	if a.worktreeRoot != "" {
		if rel := normalizeRepoPath(a.worktreeRoot, a.worktreeRoot, filePath); rel != "" {
			return rel
		}
	}
	return filepath.ToSlash(filepath.Clean(filePath))
}

func goBuildTagMatchesCurrent(src []byte) bool {
	// Scan leading comment lines before the package declaration.
	for _, line := range strings.Split(string(src), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "package ") {
			break
		}
		if constraint.IsGoBuild(trimmed) {
			expr, err := constraint.Parse(trimmed)
			if err != nil {
				return true
			}
			return expr.Eval(func(tag string) bool {
				return tag == runtime.GOOS || tag == runtime.GOARCH || tag == "unix" && runtime.GOOS != "windows"
			})
		}
	}
	return true
}

func parseGoSyntaxErr(rel string, err error) []Diagnostic {
	if err == nil {
		return nil
	}
	// scanner.ErrorList formats as "file:line:col: msg".
	var out []Diagnostic
	for _, line := range strings.Split(err.Error(), "\n") {
		m := goLineDiagRe.FindStringSubmatch(strings.TrimSpace(line))
		if len(m) == 0 {
			continue
		}
		ln, _ := strconv.Atoi(m[2])
		col, _ := strconv.Atoi(m[3])
		if ln > 0 {
			out = append(out, Diagnostic{
				Tool:     "go/types",
				Path:     rel,
				Line:     ln,
				Column:   col,
				Severity: "error",
				Code:     "syntax",
				Message:  strings.TrimSpace(m[4]),
			})
		}
	}
	return out
}

func goObjectMatchesReceiver(obj types.Object, recv string) bool {
	got := goObjectReceiver(obj)
	if got == "" {
		if obj.Pkg() != nil && strings.EqualFold(obj.Pkg().Name(), recv) {
			return true
		}
		return false
	}
	return strings.EqualFold(cleanReceiver(got), cleanReceiver(recv))
}

func goObjectReceiver(obj types.Object) string {
	fn, ok := obj.(*types.Func)
	if !ok {
		return ""
	}
	sig, ok := fn.Type().(*types.Signature)
	if !ok || sig.Recv() == nil {
		return ""
	}
	return cleanReceiver(types.TypeString(sig.Recv().Type(), func(*types.Package) string { return "" }))
}

func goObjectKind(obj types.Object) string {
	switch o := obj.(type) {
	case *types.Func:
		if sig, ok := o.Type().(*types.Signature); ok && sig.Recv() != nil {
			return "method"
		}
		return "function"
	case *types.TypeName:
		if _, ok := o.Type().Underlying().(*types.Interface); ok {
			return "interface"
		}
		return "type"
	case *types.Const:
		return "const"
	case *types.Var:
		return "var"
	default:
		return "symbol"
	}
}

// checkGoPrintfAST inspects standard printf-family calls with constant format
// strings and flags argument-count mismatches deterministically.
func checkGoPrintfAST(fset *token.FileSet, rel string, af *ast.File) []Diagnostic {
	var out []Diagnostic
	ast.Inspect(af, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || call.Ellipsis.IsValid() {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		fmtIdx, ok := goPrintfFormatIndex(sel.Sel.Name)
		if !ok || len(call.Args) <= fmtIdx {
			return true
		}
		lit, ok := call.Args[fmtIdx].(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		formatStr, err := strconv.Unquote(lit.Value)
		if err != nil {
			return true
		}
		wantArgs, indexed := countGoPrintfVerbs(formatStr)
		if indexed {
			return true
		}
		gotArgs := len(call.Args) - (fmtIdx + 1)
		if wantArgs != gotArgs {
			pos := fset.Position(call.Pos())
			out = append(out, Diagnostic{
				Tool:     "go/types",
				Path:     rel,
				Line:     pos.Line,
				Column:   pos.Column,
				Severity: "error",
				Code:     "printf",
				Message:  fmt.Sprintf("%s format %q expects %d argument(s), got %d", sel.Sel.Name, formatStr, wantArgs, gotArgs),
			})
		}
		return true
	})
	return out
}

func goPrintfFormatIndex(method string) (int, bool) {
	switch method {
	case "Printf", "Sprintf", "Errorf", "Fatalf", "Panicf", "Logf", "Skipf":
		return 0, true
	case "Fprintf":
		return 1, true
	default:
		return 0, false
	}
}

func countGoPrintfVerbs(format string) (count int, hasExplicitIndex bool) {
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			continue
		}
		i++
		if i >= len(format) {
			break
		}
		if format[i] == '%' {
			continue
		}
		// Consume flags, width, precision, and explicit [n] argument indices.
		for i < len(format) {
			ch := format[i]
			switch {
			case ch == '[':
				hasExplicitIndex = true
				for i < len(format) && format[i] != ']' {
					i++
				}
			case ch == '*':
				count++
			case ch == '+' || ch == '-' || ch == '#' || ch == ' ' || ch == '0' || ch == '.' || (ch >= '0' && ch <= '9'):
			default:
				count++
				goto nextVerb
			}
			i++
		}
	nextVerb:
	}
	return count, hasExplicitIndex
}

// checkGoUnreachableAST flags statements that immediately follow an
// unconditional terminator in the same block or switch case without a label.
func checkGoUnreachableAST(fset *token.FileSet, rel string, af *ast.File) []Diagnostic {
	var out []Diagnostic
	scanStmts := func(stmts []ast.Stmt) {
		terminated := false
		termKind := ""
		for _, st := range stmts {
			if _, isLabel := st.(*ast.LabeledStmt); isLabel {
				terminated = false
				continue
			}
			if terminated {
				pos := fset.Position(st.Pos())
				out = append(out, Diagnostic{
					Tool:     "go/types",
					Path:     rel,
					Line:     pos.Line,
					Column:   pos.Column,
					Severity: "error",
					Code:     "unreachable",
					Message:  fmt.Sprintf("unreachable code after %s", termKind),
				})
				break
			}
			if kind, ok := isGoUnconditionalTerminator(st); ok {
				terminated = true
				termKind = kind
			}
		}
	}
	ast.Inspect(af, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.BlockStmt:
			scanStmts(x.List)
		case *ast.CaseClause:
			scanStmts(x.Body)
		case *ast.CommClause:
			scanStmts(x.Body)
		}
		return true
	})
	return out
}

func isGoUnconditionalTerminator(st ast.Stmt) (string, bool) {
	switch x := st.(type) {
	case *ast.ReturnStmt:
		return "return", true
	case *ast.BranchStmt:
		if x.Tok == token.BREAK || x.Tok == token.CONTINUE || x.Tok == token.GOTO {
			return x.Tok.String(), true
		}
	case *ast.ExprStmt:
		if call, ok := x.X.(*ast.CallExpr); ok {
			if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "panic" {
				return "panic", true
			}
		}
	}
	return "", false
}
