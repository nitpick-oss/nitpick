package grounding

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// detectIntroducedSyntaxErrors reports parser ERROR/MISSING nodes that were
// newly introduced on changed lines in head compared to base.
func detectIntroducedSyntaxErrors(filePath string, baseFI, headFI *FileIndex, changed map[int]bool) []SemanticDefect {
	if headFI == nil || !headFI.HasSyntaxError || len(headFI.SyntaxErrors) == 0 {
		return nil
	}
	baseSnippets := map[string]bool{}
	if baseFI != nil {
		for _, se := range baseFI.SyntaxErrors {
			baseSnippets[se.Snippet] = true
		}
	}
	var out []SemanticDefect
	for _, se := range headFI.SyntaxErrors {
		if len(changed) > 0 && !changed[se.Line] {
			continue
		}
		if se.Snippet != "" && baseSnippets[se.Snippet] {
			continue
		}
		out = append(out, SemanticDefect{
			Kind:   "syntax_error",
			Path:   filePath,
			Line:   se.Line,
			Symbol: "syntax",
			Title:  fmt.Sprintf("Syntax error detected at %s:%d", filePath, se.Line),
			Detail: fmt.Sprintf("Parser reported a syntax error at %s:%d: %s", filePath, se.Line, se.Snippet),
		})
		if len(out) >= 3 {
			break
		}
	}
	return out
}

// detectIntroducedUnreachable reports statements placed immediately after an
// unconditional return/throw/raise/break/continue in the same block when newly
// introduced in head compared to base.
func detectIntroducedUnreachable(filePath string, baseFI, headFI *FileIndex, changed map[int]bool) []SemanticDefect {
	if headFI == nil || len(headFI.Unreachable) == 0 {
		return nil
	}
	baseKeys := map[string]bool{}
	if baseFI != nil {
		for _, u := range baseFI.Unreachable {
			baseKeys[u.Enclosing+"|"+u.Snippet] = true
		}
	}
	var out []SemanticDefect
	for _, u := range headFI.Unreachable {
		if len(changed) > 0 && !nearChangedLine(changed, u.Line, 2) {
			continue
		}
		if baseKeys[u.Enclosing+"|"+u.Snippet] {
			continue
		}
		sym := u.Enclosing
		if sym == "" {
			sym = u.Terminator
		}
		out = append(out, SemanticDefect{
			Kind:   "unreachable_code",
			Path:   filePath,
			Line:   u.Line,
			Symbol: sym,
			Title:  fmt.Sprintf("Unreachable statement after %s at %s:%d", u.Terminator, filePath, u.Line),
			Detail: fmt.Sprintf("Statement at %s:%d follows unconditional %s in the same block: %s", filePath, u.Line, u.Terminator, u.Snippet),
		})
		if len(out) >= 3 {
			break
		}
	}
	return out
}

// detectIncompatibleOverrides checks newly added or modified subclass methods
// against uniquely resolved in-repo base-class method signatures.
func (v *Verifier) detectIncompatibleOverrides(ctx context.Context, filePath string, baseFI, headFI *FileIndex) []SemanticDefect {
	if v.symbols == nil || headFI == nil || len(headFI.TypeImpls) == 0 {
		return nil
	}
	// Java, C#, and TypeScript allow method overloading with distinct parameter lists.
	if headFI.Language == LangJava || headFI.Language == LangCSharp || headFI.Language == LangTypeScript {
		return nil
	}
	baseSigs := map[string]SymbolDef{}
	if baseFI != nil {
		for _, s := range baseFI.Symbols {
			if s.Kind == "method" && s.Receiver != "" {
				baseSigs[s.Receiver+"|"+s.Name] = s
			}
		}
	}
	basesByClass := map[string][]string{}
	for _, ti := range headFI.TypeImpls {
		if ti.TypeName != "" && ti.Implements != "" {
			basesByClass[ti.TypeName] = appendUnique(basesByClass[ti.TypeName], ti.Implements)
		}
	}

	var out []SemanticDefect
	for _, s := range headFI.Symbols {
		if ctx.Err() != nil || len(out) >= 3 {
			break
		}
		if s.Kind != "method" || s.Receiver == "" || !s.ParamKnown || s.IsVariadic || s.IsAbstract || s.Name == "__init__" || s.Name == "initialize" || s.Name == "constructor" {
			continue
		}
		bases := basesByClass[s.Receiver]
		if len(bases) == 0 {
			continue
		}
		// Skip methods whose signature was unchanged from base.
		if prev, existed := baseSigs[s.Receiver+"|"+s.Name]; existed && prev.MinParams == s.MinParams && prev.MaxParams == s.MaxParams && prev.IsVariadic == s.IsVariadic {
			continue
		}
		for _, baseClass := range bases {
			if baseClass == "ABC" || baseClass == "Protocol" || baseClass == "object" || baseClass == "Exception" {
				continue
			}
			parentDef, ok := v.resolveUniqueInRepoMethod(ctx, filePath, headFI, baseClass, s.Name)
			if !ok || !parentDef.ParamKnown || parentDef.IsVariadic {
				continue
			}
			// A subclass override breaks Liskov substitutability when it requires more
			// positional arguments than the parent or accepts fewer than the parent.
			requiresMore := s.MinParams > parentDef.MinParams
			acceptsFewer := s.MaxParams >= 0 && (parentDef.MaxParams < 0 || s.MaxParams < parentDef.MaxParams)
			if requiresMore || acceptsFewer {
				out = append(out, SemanticDefect{
					Kind:   "incompatible_override",
					Path:   filePath,
					Line:   s.Line,
					Symbol: s.Receiver + "." + s.Name,
					Title:  fmt.Sprintf("%s.%s overrides %s.%s with incompatible arity", s.Receiver, s.Name, baseClass, s.Name),
					Detail: fmt.Sprintf("%s.%s accepts %s arg(s) while %s.%s (%s:%d) accepts %s arg(s)",
						s.Receiver, s.Name, formatArityRange(s), baseClass, s.Name, parentDef.Path, parentDef.Line, formatArityRange(parentDef)),
				})
				break
			}
		}
	}
	return out
}

func (v *Verifier) resolveUniqueInRepoMethod(ctx context.Context, fromPath string, fromFI *FileIndex, className, methodName string) (SymbolDef, bool) {
	candidates := v.importScopedFiles(ctx, fromPath, fromFI, className+"."+methodName)
	var found []SymbolDef
	for _, p := range candidates {
		fi := v.symbols.FileIndexFor(ctx, p)
		if fi == nil {
			continue
		}
		for _, s := range fi.Symbols {
			if s.Name == methodName && strings.EqualFold(cleanReceiver(s.Receiver), cleanReceiver(className)) {
				found = append(found, s)
			}
		}
	}
	if len(found) != 1 {
		return SymbolDef{}, false
	}
	return found[0], true
}

// checkAddedCallsAndPrefetch validates newly added call sites against uniquely
// resolved in-repo definitions (arity and Python keyword-argument names) and
// prefetches concise 1-line signatures for top cross-file callees.
func (v *Verifier) checkAddedCallsAndPrefetch(ctx context.Context, filePath string, baseFI, headFI *FileIndex, changed map[int]bool, prefetchCap int) ([]SemanticDefect, []string) {
	if v.symbols == nil || headFI == nil || len(headFI.Calls) == 0 {
		return nil, nil
	}
	baseCallKeys := map[string]bool{}
	if baseFI != nil {
		for _, c := range baseFI.Calls {
			baseCallKeys[fmt.Sprintf("%s|%s|%d|%s", c.Enclosing, c.Callee, c.ArgCount, strings.Join(c.KeywordArgs, ","))] = true
		}
	}

	var defects []SemanticDefect
	var prefetched []string
	seenPrefetch := map[string]bool{}

	for _, site := range headFI.Calls {
		if ctx.Err() != nil {
			break
		}
		if len(changed) > 0 && !changed[site.Line] {
			continue
		}
		if baseCallKeys[fmt.Sprintf("%s|%s|%d|%s", site.Enclosing, site.Callee, site.ArgCount, strings.Join(site.KeywordArgs, ","))] {
			continue
		}
		if len(site.Callee) < 3 || isCommonTrivialCall(site.Callee) {
			continue
		}

		// Map local receiver variable (e.g. client, self, this) to its bound type.
		resolvedRecv := ResolveBindingType(headFI, site.Enclosing, site.Receiver)
		query := site.Callee
		if resolvedRecv != "" {
			query = resolvedRecv + "." + site.Callee
		} else if site.Receiver != "" {
			query = site.Receiver + "." + site.Callee
		}

		defs := v.resolveImportScopedDefs(ctx, filePath, headFI, resolvedRecv, site.Receiver, site.Callee)
		if len(defs) == 0 {
			continue
		}

		// Prefetch cross-file signatures for newly added non-trivial calls.
		if prefetchCap > 0 && len(prefetched) < prefetchCap {
			d := defs[0]
			if d.Path != filePath && !seenPrefetch[d.Path+":"+d.Name] {
				seenPrefetch[d.Path+":"+d.Name] = true
				prefetched = append(prefetched, fmt.Sprintf("%s (called at %s:%d) -> %s:%d: %s",
					query, filePath, site.Line, d.Path, d.Line, d.Signature))
			}
		}

		// Arity / keyword-arg defect checks require an unambiguous single in-repo
		// definition and a call without spread/unpacking.
		if site.HasSpread || len(defs) != 1 || len(defects) >= 3 {
			continue
		}
		def := defs[0]
		if !def.ParamKnown || def.IsVariadic {
			continue
		}
		// Require proven receiver match whenever the call has a receiver so an
		// untyped variable call (e.g. x.emit()) never collides with an unrelated
		// method or function of the same name.
		if site.Receiver != "" {
			if def.Receiver != "" {
				if resolvedRecv == "" || !strings.EqualFold(cleanReceiver(def.Receiver), cleanReceiver(resolvedRecv)) {
					continue
				}
			} else if def.Path == filePath {
				continue
			}
		}
		// Avoid false positives on overloaded languages or dynamic Ruby blocks.
		if headFI.Language == LangJava || headFI.Language == LangCSharp || headFI.Language == LangRuby {
			continue
		}

		if site.ArgCount < def.MinParams || (def.MaxParams >= 0 && site.ArgCount > def.MaxParams) {
			defects = append(defects, SemanticDefect{
				Kind:   "callsite_arity_mismatch",
				Path:   filePath,
				Line:   site.Line,
				Symbol: query,
				Title:  fmt.Sprintf("Call to %s passes %d arg(s), expected %s", query, site.ArgCount, formatArityRange(def)),
				Detail: fmt.Sprintf("%s at %s:%d passes %d argument(s), but %s (%s:%d) expects %s argument(s)",
					query, filePath, site.Line, site.ArgCount, def.Name, def.Path, def.Line, formatArityRange(def)),
			})
			continue
		}

		// Python unknown keyword argument check against non-**kwargs signature.
		if headFI.Language == LangPython && len(site.KeywordArgs) > 0 && len(def.Params) > 0 {
			paramNames := extractParamNames(def.Params)
			for _, kw := range site.KeywordArgs {
				if !slices.Contains(paramNames, kw) {
					defects = append(defects, SemanticDefect{
						Kind:   "callsite_arity_mismatch",
						Path:   filePath,
						Line:   site.Line,
						Symbol: query,
						Title:  fmt.Sprintf("Call to %s passes unexpected keyword argument %q", query, kw),
						Detail: fmt.Sprintf("%s at %s:%d passes keyword argument %q which is not declared on %s (%s:%d: %s)",
							query, filePath, site.Line, kw, def.Name, def.Path, def.Line, def.Signature),
					})
					break
				}
			}
		}
	}
	return defects, prefetched
}

func (v *Verifier) importScopedFiles(ctx context.Context, fromPath string, fromFI *FileIndex, symbol string) []string {
	files := []string{fromPath}
	if fromFI == nil || len(fromFI.Imports) == 0 {
		return files
	}
	for _, target := range ResolveImportTargets(ctx, v.reader, fromPath, fromFI.Imports, symbol) {
		files = appendUniqueCap(files, target, 8)
		if tfi := v.symbols.FileIndexFor(ctx, target); tfi != nil {
			reSpecs := tfi.ReExports
			if len(reSpecs) == 0 && strings.HasSuffix(target, "__init__.py") {
				reSpecs = tfi.Imports
			}
			for _, hop := range ResolveImportTargets(ctx, v.reader, target, reSpecs, symbol) {
				files = appendUniqueCap(files, hop, 10)
			}
		}
	}
	return files
}

func (v *Verifier) resolveImportScopedDefs(ctx context.Context, fromPath string, fromFI *FileIndex, resolvedRecv, rawRecv, name string) []SymbolDef {
	query := name
	if resolvedRecv != "" {
		query = resolvedRecv + "." + name
	} else if rawRecv != "" {
		query = rawRecv + "." + name
	}
	files := v.importScopedFiles(ctx, fromPath, fromFI, query)
	var exact, plain []SymbolDef
	seen := map[string]bool{}
	wantRecv := resolvedRecv
	if wantRecv == "" {
		wantRecv = rawRecv
	}
	for _, p := range files {
		fi := v.symbols.FileIndexFor(ctx, p)
		if fi == nil {
			continue
		}
		for _, s := range fi.Symbols {
			if s.Name != name || (s.Kind != "function" && s.Kind != "method") || s.IsAbstract {
				continue
			}
			key := s.Path + ":" + s.Receiver + "." + s.Name + ":" + fmt.Sprint(s.Line)
			if seen[key] {
				continue
			}
			seen[key] = true
			switch {
			case wantRecv != "" && s.Receiver != "" && strings.EqualFold(cleanReceiver(s.Receiver), cleanReceiver(wantRecv)):
				exact = append(exact, s)
			case rawRecv == "" && s.Receiver == "":
				plain = append(plain, s)
			case rawRecv != "" && s.Receiver == "" && p != fromPath:
				// Module/namespace-qualified call (e.g. pkg.Helper() or mod.func()).
				plain = append(plain, s)
			}
		}
	}
	if len(exact) > 0 {
		return exact
	}
	return plain
}

func extractParamNames(params []string) []string {
	out := make([]string, 0, len(params))
	for _, raw := range params {
		p := strings.TrimSpace(raw)
		if i := strings.IndexAny(p, ":= "); i > 0 {
			p = p[:i]
		}
		p = strings.TrimLeft(p, "*")
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func isCommonTrivialCall(name string) bool {
	switch strings.ToLower(name) {
	case "len", "cap", "make", "new", "append", "delete", "copy", "close", "panic", "recover",
		"print", "println", "printf", "sprintf", "errorf", "fprintf", "log", "info", "warn", "error", "debug",
		"str", "int", "float", "bool", "list", "dict", "set", "tuple", "range", "isinstance", "getattr", "setattr", "hasattr",
		"push", "pop", "map", "filter", "reduce", "foreach", "slice", "split", "join", "trim", "replace", "includes",
		"tostring", "valueof", "equals", "get", "has", "add", "remove", "size", "keys", "values", "entries",
		"expect", "assert", "assertequals", "require", "describe", "test", "it":
		return true
	default:
		return false
	}
}
