package grounding

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	impactCheckBudget      = 2500 * time.Millisecond
	impactTypecheckBudget  = 6 * time.Second
	maxImpactBriefChars    = 3200
	maxImpactChecksPerPR   = 6
	maxImpactCallerFiles   = 15
	maxImpactImplFiles     = 15
	maxImpactTypeDiags     = 8
	maxPrefetchedCallees   = 5
)

// AnalyzeImpact runs the zero-FP base-vs-head structural checks over
// changedPaths within a strict time budget and builds a compact diff-anchored
// ImpactBrief for generation agents and critique.
func (v *Verifier) AnalyzeImpact(ctx context.Context, changedPaths []string, sources map[string]string) *ImpactBrief {
	return v.AnalyzeImpactWithLines(ctx, changedPaths, sources, nil)
}

// AnalyzeImpactWithLines runs base-vs-head structural checks, bundled Go
// go/types checks, diff-anchored callee signature prefetch, and optional
// external CLI typecheckers over changed lines.
func (v *Verifier) AnalyzeImpactWithLines(ctx context.Context, changedPaths []string, sources map[string]string, changedLines map[string]map[int]bool) *ImpactBrief {
	brief := &ImpactBrief{}
	if !v.Enabled() || len(changedPaths) == 0 {
		return brief
	}

	// Run memoized CLI typecheckers and bundled Go go/types concurrently with
	// AST structural checks so generation agents see real compiler errors on
	// changed lines without stalling critique later.
	var typeDiagCh chan []Diagnostic
	if len(changedLines) > 0 && (v.typecheck != nil || v.goTypes != nil) {
		typeDiagCh = make(chan []Diagnostic, 1)
		pathsCopy := append([]string(nil), changedPaths...)
		go func() {
			var reports []TypecheckReport
			if v.goTypes != nil {
				goRep := v.goTypes.CheckFiles(ctx, pathsCopy, sources)
				if goRep.Coverage != CoverageUnavailable {
					reports = append(reports, goRep)
				}
			}
			if v.typecheck != nil {
				tcCtx, cancel := context.WithTimeout(ctx, impactTypecheckBudget)
				reports = append(reports, v.typecheck.CheckFiles(tcCtx, pathsCopy)...)
				cancel()
			}
			typeDiagCh <- filterDiffTypeDiagnostics(reports, changedLines)
		}()
	}

	if v.symbols != nil {
		v.analyzeASTImpact(ctx, brief, changedPaths, sources, changedLines)
	}

	if typeDiagCh != nil {
		brief.TypeDiagnostics = <-typeDiagCh
	}
	return brief
}

func (v *Verifier) analyzeASTImpact(ctx context.Context, brief *ImpactBrief, changedPaths []string, sources map[string]string, changedLines map[string]map[int]bool) {
	checkCtx, cancel := context.WithTimeout(ctx, impactCheckBudget)
	defer cancel()

	// Limit analysis to supported source files (skip huge diffs cleanly).
	limit := min(len(changedPaths), 40)
	baseIndices := make(map[string]*FileIndex, limit)
	headIndices := make(map[string]*FileIndex, limit)

	for _, p := range changedPaths[:limit] {
		if checkCtx.Err() != nil {
			break
		}
		if DetectLanguage(p) == LangUnknown {
			continue
		}
		var headFI *FileIndex
		if src, ok := sources[p]; ok && src != "" {
			headFI = v.symbols.IndexContentFull(p, []byte(src))
		} else {
			headFI = v.symbols.FileIndexFor(checkCtx, p)
		}
		if headFI == nil {
			continue
		}
		headIndices[p] = headFI

		if v.baseReader != nil {
			if baseBytes, err := v.baseReader.ReadBaseFile(checkCtx, p); err == nil && len(baseBytes) > 0 {
				if baseFI, parseErr := ExtractFileIndex(p, baseBytes); parseErr == nil && baseFI != nil {
					baseIndices[p] = baseFI
				}
			}
		}
	}

	checksRan := 0
	for _, p := range changedPaths[:limit] {
		if checkCtx.Err() != nil {
			break
		}
		headFI := headIndices[p]
		if headFI == nil {
			continue
		}
		baseFI := baseIndices[p]

		// 1. Duplicate / shadowed non-overload definitions introduced in head.
		dups := detectDuplicateDefinitions(p, baseFI, headFI)
		brief.Defects = append(brief.Defects, dups...)

		// Diff-scoped checks filter against baseFI so pre-existing code stays silent.
		brief.Defects = append(brief.Defects, detectIntroducedSyntaxErrors(p, baseFI, headFI, changedLines[p])...)
		brief.Defects = append(brief.Defects, detectIntroducedUnreachable(p, baseFI, headFI, changedLines[p])...)
		brief.Defects = append(brief.Defects, v.detectIncompatibleOverrides(checkCtx, p, baseFI, headFI)...)

		// Validate newly added call sites and prefetch cross-file callee contracts.
		callDefects, prefetched := v.checkAddedCallsAndPrefetch(checkCtx, p, baseFI, headFI, changedLines[p], maxPrefetchedCallees-len(brief.CalleeSignatures))
		brief.Defects = append(brief.Defects, callDefects...)
		for _, sig := range prefetched {
			brief.CalleeSignatures = appendUniqueCap(brief.CalleeSignatures, sig, maxPrefetchedCallees)
		}

		if baseFI == nil || checksRan >= maxImpactChecksPerPR {
			continue
		}

		// 2. Required-arity signature breaks on untouched callers.
		arityChanges := detectRequiredArityChanges(baseFI, headFI)
		for _, ch := range arityChanges {
			if checkCtx.Err() != nil || checksRan >= maxImpactChecksPerPR {
				break
			}
			checksRan++
			qual := ch.head.Name
			if ch.head.Receiver != "" {
				qual = ch.head.Receiver + "." + ch.head.Name
			}
			sites := v.findCallSites(checkCtx, qual, p, maxImpactCallerFiles)
			var broken []string
			var untouched []string
			for _, site := range sites {
				if site.Path == p || site.HasSpread {
					continue
				}
				untouched = appendUniqueCap(untouched, fmt.Sprintf("%s:%d", site.Path, site.Line), 5)
				matchedOld := site.ArgCount >= ch.base.MinParams && (ch.base.MaxParams < 0 || site.ArgCount <= ch.base.MaxParams)
				failsNew := site.ArgCount < ch.head.MinParams || (ch.head.MaxParams >= 0 && site.ArgCount > ch.head.MaxParams)
				if matchedOld && failsNew {
					broken = appendUniqueCap(broken, fmt.Sprintf("%s:%d (passes %d arg(s): %s)", site.Path, site.Line, site.ArgCount, site.Snippet), 5)
				}
			}
			if len(broken) > 0 {
				brief.Defects = append(brief.Defects, SemanticDefect{
					Kind:     "arity_mismatch",
					Path:     p,
					Line:     ch.head.Line,
					Symbol:   qual,
					Title:    fmt.Sprintf("Signature change on %s breaks untouched caller(s)", qual),
					Detail:   fmt.Sprintf("%s changed required arguments from %s to %s; untouched caller(s) still pass the old arity: %s", qual, formatArityRange(ch.base), formatArityRange(ch.head), strings.Join(broken, "; ")),
					Evidence: broken,
				})
			} else if len(untouched) > 0 {
				brief.ChangedCallers = appendUniqueCap(brief.ChangedCallers,
					fmt.Sprintf("%s (%s:%d, args %s -> %s): callers at %s", qual, p, ch.head.Line, formatArityRange(ch.base), formatArityRange(ch.head), strings.Join(untouched, ", ")), 8)
			}
		}

		// 3. Added non-default abstract/interface/trait methods missing in concrete implementers.
		addedAbstract := detectAddedAbstractMethods(baseFI, headFI)
		for _, m := range addedAbstract {
			if checkCtx.Err() != nil || checksRan >= maxImpactChecksPerPR {
				break
			}
			checksRan++
			baseIfaceMethods := abstractMethodsOf(baseFI, m.Receiver)
			impls, _ := v.findTypeImplementations(checkCtx, m.Receiver, p, maxImpactImplFiles)
			var missing []string
			var allImpls []string
			for _, im := range impls {
				if headFI.Language == LangGo && !satisfiesAllMethods(im.Methods, baseIfaceMethods) {
					// Go interfaces are structural: a struct implementing only a
					// subset interface (such as PrettyLogger vs Logger) did not
					// satisfy the base interface and is not broken by adding a method.
					continue
				}
				allImpls = appendUniqueCap(allImpls, fmt.Sprintf("%s (%s:%d)", im.TypeName, im.Path, im.Line), 6)
				if im.IsAbstract {
					continue
				}
				if !slices.Contains(im.Methods, m.Name) {
					missing = appendUniqueCap(missing, fmt.Sprintf("%s at %s:%d", im.TypeName, im.Path, im.Line), 6)
				}
			}
			if len(missing) > 0 {
				brief.Defects = append(brief.Defects, SemanticDefect{
					Kind:     "missing_interface_method",
					Path:     p,
					Line:     m.Line,
					Symbol:   m.Receiver + "." + m.Name,
					Title:    fmt.Sprintf("New required method %s.%s missing in concrete implementer(s)", m.Receiver, m.Name),
					Detail:   fmt.Sprintf("Adding non-default method %s to %s breaks concrete implementer(s) lacking %s: %s", m.Name, m.Receiver, m.Name, strings.Join(missing, ", ")),
					Evidence: missing,
				})
			} else if len(allImpls) > 0 {
				brief.ChangedImpls = appendUniqueCap(brief.ChangedImpls,
					fmt.Sprintf("%s.%s (%s:%d): implementers %s", m.Receiver, m.Name, p, m.Line, strings.Join(allImpls, ", ")), 8)
			}
		}
	}
}

func abstractMethodsOf(fi *FileIndex, receiver string) []string {
	if fi == nil || receiver == "" {
		return nil
	}
	var out []string
	for _, s := range fi.Symbols {
		if s.Kind == "method" && s.IsAbstract && s.Receiver == receiver {
			out = appendUnique(out, s.Name)
		}
	}
	return out
}

func satisfiesAllMethods(have, want []string) bool {
	if len(want) == 0 {
		return false
	}
	for _, m := range want {
		if !slices.Contains(have, m) {
			return false
		}
	}
	return true
}

func filterDiffTypeDiagnostics(reports []TypecheckReport, changedLines map[string]map[int]bool) []Diagnostic {
	var out []Diagnostic
	seen := map[string]bool{}
	for _, rep := range reports {
		// Only inject generation-time typechecker diagnostics when coverage is
		// complete or in_repo_complete; partial runs from bare checkouts without
		// dependencies inject noisy diagnostics that increase false positives.
		if rep.Coverage != CoverageComplete && rep.Coverage != CoverageInRepoComplete {
			continue
		}
		for _, d := range rep.Diagnostics {
			if d.Severity == "info" || IsEnvNoiseDiagnostic(d, rep.Coverage) {
				continue
			}
			lines := changedLines[d.Path]
			if len(lines) == 0 || !nearChangedLine(lines, d.Line, 2) {
				continue
			}
			key := fmt.Sprintf("%s:%d:%s:%s", d.Path, d.Line, d.Code, d.Message)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, d)
			if len(out) >= maxImpactTypeDiags {
				return out
			}
		}
	}
	return out
}

func nearChangedLine(lines map[int]bool, line, window int) bool {
	if line <= 0 {
		return false
	}
	for delta := -window; delta <= window; delta++ {
		if lines[line+delta] {
			return true
		}
	}
	return false
}

func detectDuplicateDefinitions(filePath string, baseFI, headFI *FileIndex) []SemanticDefect {
	if headFI == nil {
		return nil
	}
	allowOverload := headFI.Language == LangJava || headFI.Language == LangTypeScript || headFI.Language == LangCSharp

	keyOf := func(s SymbolDef) string {
		if s.Kind != "function" && s.Kind != "method" {
			return ""
		}
		if s.IsAbstract {
			return ""
		}
		// Skip Python @overload / @property setters and Go init() functions.
		if headFI.Language == LangGo && s.Name == "init" {
			return ""
		}
		if headFI.Language == LangPython && (strings.Contains(s.Signature, "@overload") || strings.Contains(s.Signature, ".setter") || strings.Contains(s.Signature, ".deleter")) {
			return ""
		}
		staticTag := "inst"
		if s.IsStatic {
			staticTag = "static"
		}
		k := fmt.Sprintf("%s|%s|%s", s.Receiver, s.Name, staticTag)
		if allowOverload {
			k += "|" + strings.Join(s.Params, ",")
		}
		return k
	}

	baseCounts := map[string]int{}
	if baseFI != nil {
		for _, s := range baseFI.Symbols {
			if k := keyOf(s); k != "" {
				baseCounts[k]++
			}
		}
	}

	headByKey := map[string][]SymbolDef{}
	for _, s := range headFI.Symbols {
		if k := keyOf(s); k != "" {
			headByKey[k] = append(headByKey[k], s)
		}
	}

	var defects []SemanticDefect
	for k, list := range headByKey {
		if len(list) < 2 {
			continue
		}
		// Only report duplicates introduced or expanded by this change.
		if baseFI != nil && baseCounts[k] >= len(list) {
			continue
		}
		first := list[0]
		dup := list[len(list)-1]
		qual := dup.Name
		if dup.Receiver != "" {
			qual = dup.Receiver + "." + dup.Name
		}
		defects = append(defects, SemanticDefect{
			Kind:   "duplicate_definition",
			Path:   filePath,
			Line:   dup.Line,
			Symbol: qual,
			Title:  fmt.Sprintf("Duplicate definition of %s shadows earlier definition at line %d", qual, first.Line),
			Detail: fmt.Sprintf("%s is defined at %s:%d and again at %s:%d in the same scope, shadowing the earlier definition.", qual, filePath, first.Line, filePath, dup.Line),
			Evidence: []string{
				fmt.Sprintf("%s:%d (%s)", filePath, first.Line, first.Signature),
				fmt.Sprintf("%s:%d (%s)", filePath, dup.Line, dup.Signature),
			},
		})
	}
	return defects
}

type arityDelta struct {
	base SymbolDef
	head SymbolDef
}

func detectRequiredArityChanges(baseFI, headFI *FileIndex) []arityDelta {
	if baseFI == nil || headFI == nil {
		return nil
	}
	indexUnique := func(fi *FileIndex) map[string]SymbolDef {
		counts := map[string]int{}
		byKey := map[string]SymbolDef{}
		for _, s := range fi.Symbols {
			if (s.Kind != "function" && s.Kind != "method") || !s.ParamKnown || s.IsAbstract {
				continue
			}
			if len(s.Name) < 4 {
				continue
			}
			k := s.Receiver + "|" + s.Name
			counts[k]++
			byKey[k] = s
		}
		out := map[string]SymbolDef{}
		for k, s := range byKey {
			if counts[k] == 1 {
				out[k] = s
			}
		}
		return out
	}

	baseMap := indexUnique(baseFI)
	headMap := indexUnique(headFI)

	var out []arityDelta
	for k, headSym := range headMap {
		baseSym, ok := baseMap[k]
		if !ok || baseSym.IsVariadic || headSym.IsVariadic {
			continue
		}
		minChanged := headSym.MinParams > baseSym.MinParams
		maxShrank := headSym.MaxParams >= 0 && (baseSym.MaxParams < 0 || headSym.MaxParams < baseSym.MaxParams)
		if minChanged || maxShrank {
			out = append(out, arityDelta{base: baseSym, head: headSym})
		}
	}
	return out
}

func detectAddedAbstractMethods(baseFI, headFI *FileIndex) []SymbolDef {
	if baseFI == nil || headFI == nil {
		return nil
	}
	baseAbstract := map[string]bool{}
	for _, s := range baseFI.Symbols {
		if s.Kind == "method" && s.Receiver != "" {
			baseAbstract[s.Receiver+"|"+s.Name] = true
		}
	}
	var added []SymbolDef
	for _, s := range headFI.Symbols {
		if s.Kind == "method" && s.IsAbstract && s.Receiver != "" {
			if !baseAbstract[s.Receiver+"|"+s.Name] {
				added = append(added, s)
			}
		}
	}
	return added
}

func formatArityRange(s SymbolDef) string {
	if s.IsVariadic || s.MaxParams < 0 {
		return fmt.Sprintf("%d+", s.MinParams)
	}
	if s.MinParams == s.MaxParams {
		return fmt.Sprintf("%d", s.MinParams)
	}
	return fmt.Sprintf("%d..%d", s.MinParams, s.MaxParams)
}

// FormatImpactBrief renders a compact diff-anchored Semantic Impact Brief
// (at most 3 KB), returning empty when no semantic hits apply to filterPaths.
func FormatImpactBrief(brief *ImpactBrief, filterPaths []string) string {
	if brief == nil {
		return ""
	}
	var filter map[string]bool
	if len(filterPaths) > 0 {
		filter = make(map[string]bool, len(filterPaths))
		for _, p := range filterPaths {
			filter[p] = true
		}
	}

	var defects []SemanticDefect
	for _, d := range brief.Defects {
		if filter == nil || filter[d.Path] {
			defects = append(defects, d)
		}
	}
	var callers []string
	for _, c := range brief.ChangedCallers {
		if filter == nil || mentionsAnyPath(c, filter) {
			callers = append(callers, c)
		}
	}
	var impls []string
	for _, im := range brief.ChangedImpls {
		if filter == nil || mentionsAnyPath(im, filter) {
			impls = append(impls, im)
		}
	}
	var typeDiags []Diagnostic
	for _, d := range brief.TypeDiagnostics {
		if filter == nil || filter[d.Path] {
			typeDiags = append(typeDiags, d)
		}
	}
	var callees []string
	for _, cs := range brief.CalleeSignatures {
		if filter == nil || mentionsAnyPath(cs, filter) {
			callees = append(callees, cs)
		}
	}
	if len(defects) == 0 && len(callers) == 0 && len(impls) == 0 && len(typeDiags) == 0 && len(callees) == 0 {
		return ""
	}

	var b strings.Builder
	b.WriteString("\n\n## Semantic Impact Brief (built-in LSP & diff-filtered typecheck; verify cited files before filing)\n")
	if len(defects) > 0 {
		b.WriteString("\n### Base-vs-head structural checks\n")
		for _, d := range defects {
			fmt.Fprintf(&b, "- [%s] %s:%d (%s): %s\n", d.Kind, d.Path, d.Line, d.Symbol, d.Detail)
		}
	}
	if len(typeDiags) > 0 {
		b.WriteString("\n### Typechecker diagnostics on changed lines\n")
		for _, d := range typeDiags {
			code := ""
			if d.Code != "" {
				code = " [" + d.Code + "]"
			}
			fmt.Fprintf(&b, "- (%s)%s %s:%d: %s\n", d.Tool, code, d.Path, d.Line, d.Message)
		}
	}
	if len(callees) > 0 {
		b.WriteString("\n### Referenced in-repo signatures\n")
		for _, cs := range callees {
			fmt.Fprintf(&b, "- %s\n", cs)
		}
	}
	if len(callers) > 0 {
		b.WriteString("\n### Changed signatures with untouched callers\n")
		for _, c := range callers {
			fmt.Fprintf(&b, "- %s\n", c)
		}
	}
	if len(impls) > 0 {
		b.WriteString("\n### Modified interfaces/base types with implementers\n")
		for _, im := range impls {
			fmt.Fprintf(&b, "- %s\n", im)
		}
	}
	out := b.String()
	if len(out) > maxImpactBriefChars {
		out = out[:maxImpactBriefChars] + "\n…"
	}
	return out
}

func mentionsAnyPath(s string, filter map[string]bool) bool {
	for p := range filter {
		if strings.Contains(s, p) {
			return true
		}
	}
	return false
}
