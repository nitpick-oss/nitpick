package grounding

import (
	"regexp"
	"strings"

	"github.com/odvcencio/gotreesitter"
)

// isMinifiedSource reports whether src looks like a minified or generated
// single-line bundle (such as bundle.global.js or *.min.js) where AST checks
// over 1-letter mangled names produce only noise.
func isMinifiedSource(filePath string, src []byte) bool {
	lower := strings.ToLower(filePath)
	if strings.HasSuffix(lower, ".min.js") || strings.HasSuffix(lower, ".min.mjs") || strings.HasSuffix(lower, ".min.cjs") {
		return true
	}
	if len(src) < 1024 {
		return false
	}
	nl := strings.Count(string(src), "\n")
	return nl <= 5 || len(src)/(nl+1) > 400
}

// recordSyntaxError captures parser ERROR or MISSING nodes inside a file.
func (w *astWalker) recordSyntaxError(node *gotreesitter.Node) {
	if node == nil || (!node.IsError() && !node.IsMissing()) {
		return
	}
	w.out.HasSyntaxError = true
	if len(w.out.SyntaxErrors) >= 16 {
		return
	}
	ln := int(node.StartPoint().Row) + 1
	for _, existing := range w.out.SyntaxErrors {
		if existing.Line == ln {
			return
		}
	}
	w.out.SyntaxErrors = append(w.out.SyntaxErrors, SyntaxErrorInfo{
		Line:    ln,
		Snippet: w.lineText(ln),
	})
}

// recordUnreachableInBlock scans direct statement children of a block node for
// statements that immediately follow an unconditional control-flow terminator.
func (w *astWalker) recordUnreachableInBlock(node *gotreesitter.Node, kind, enclosingFn string) {
	if !isBlockNodeKind(w.lang, kind) {
		return
	}
	terminated := false
	termKind := ""
	for i := range node.NamedChildCount() {
		ch := node.NamedChild(i)
		if ch == nil {
			continue
		}
		ct := ch.Type(w.tsLang)
		if isIgnoredAfterTerminator(w.lang, ct) {
			if isLabelOrBranchTarget(ct) {
				terminated = false
			}
			continue
		}
		if terminated {
			ln := int(ch.StartPoint().Row) + 1
			// Skip already-broken syntax nodes so parse errors do not cascade into
			// spurious unreachable_code reports.
			if !ch.HasErrorOrMissing() && ln > 0 && len(w.out.Unreachable) < 16 {
				w.out.Unreachable = append(w.out.Unreachable, UnreachableSite{
					Line:       ln,
					Enclosing:  enclosingFn,
					Terminator: termKind,
					Snippet:    w.lineText(ln),
				})
			}
			break
		}
		if tk, ok := unconditionalTerminatorKind(w.lang, ct, ch, w.src); ok {
			terminated = true
			termKind = tk
		}
	}
}

func isBlockNodeKind(lang Language, kind string) bool {
	switch lang {
	case LangGo:
		return kind == "block"
	case LangTypeScript, LangJavaScript:
		return kind == "statement_block"
	case LangPython:
		return kind == "block"
	case LangJava, LangCSharp:
		return kind == "block"
	case LangRuby:
		return kind == "body_statement"
	case LangRust:
		return kind == "block"
	default:
		return false
	}
}

func isIgnoredAfterTerminator(lang Language, kind string) bool {
	if kind == "comment" || kind == "line_comment" || kind == "block_comment" || kind == "empty_statement" {
		return true
	}
	if isLabelOrBranchTarget(kind) {
		return true
	}
	// Hoisted declarations in JS/TS/Rust/Python nested defs can legally appear
	// after a return (e.g. `return helper(); function helper() {}`).
	switch lang {
	case LangTypeScript, LangJavaScript:
		return kind == "function_declaration" || kind == "generator_function_declaration" ||
			kind == "type_alias_declaration" || kind == "interface_declaration"
	case LangRust:
		return kind == "function_item" || kind == "struct_item" || kind == "enum_item" || kind == "impl_item" || kind == "type_item"
	}
	return false
}

func isLabelOrBranchTarget(kind string) bool {
	switch kind {
	case "labeled_statement", "switch_case", "switch_default", "case_clause", "default_clause",
		"switch_section", "switch_label", "rescue", "ensure", "else", "elif_clause",
		"except_clause", "finally_clause", "catch_clause":
		return true
	default:
		return false
	}
}

func unconditionalTerminatorKind(lang Language, kind string, node *gotreesitter.Node, src []byte) (string, bool) {
	switch kind {
	case "return_statement", "return":
		return "return", true
	case "throw_statement":
		return "throw", true
	case "raise_statement":
		return "raise", true
	case "break_statement", "break":
		return "break", true
	case "continue_statement", "continue", "next":
		return "continue", true
	case "goto_statement":
		return "goto", true
	case "return_expression":
		if lang == LangRust {
			return "return", true
		}
	case "expression_statement":
		if lang == LangRuby {
			txt := strings.TrimSpace(node.Text(src))
			if strings.HasPrefix(txt, "raise ") || txt == "raise" {
				return "raise", true
			}
		}
	}
	return "", false
}

var (
	typedColonParamRe = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)\s*\??:\s*([A-Za-z_][A-Za-z0-9_.]*)`)
	goTypedParamRe    = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)\s+\*?([A-Za-z_][A-Za-z0-9_.]*)`)
	javaTypedParamRe  = regexp.MustCompile(`^(?:final\s+)?([A-Z][A-Za-z0-9_.]*)(?:<[^>]+>)?\s+([A-Za-z_][A-Za-z0-9_]*)$`)
	newCtorRe         = regexp.MustCompile(`\bnew\s+([A-Z][A-Za-z0-9_]*)\s*(?:<[^>]+>)?\s*\(`)
	pyCtorCallRe      = regexp.MustCompile(`^([A-Z][A-Za-z0-9_]*)\s*\(`)
	tsVarDeclRe       = regexp.MustCompile(`^(?:const|let|var)\s+([A-Za-z_][A-Za-z0-9_]*)\s*(?::\s*([A-Za-z_][A-Za-z0-9_.]*))?\s*(?:=\s*(.+))?$`)
	pyAssignRe        = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)\s*(?::\s*([A-Za-z_][A-Za-z0-9_.]*))?\s*=\s*(.+)$`)
	goShortDeclRe     = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)\s*:=\s*(.+)$`)
	goCompositeLitRe  = regexp.MustCompile(`^&?([A-Za-z_][A-Za-z0-9_.]*)\s*\{`)
	goNewFuncRe       = regexp.MustCompile(`^(?:[a-z_][A-Za-z0-9_]*\.)?New([A-Z][A-Za-z0-9_]*)\s*\(`)
)

func (w *astWalker) addBinding(scope, name, typeName string, line int) {
	name = strings.TrimSpace(name)
	typeName = cleanReceiver(typeName)
	if name == "" || typeName == "" || isPrimitiveTypeName(typeName) || len(w.out.Bindings) >= 128 {
		return
	}
	for _, b := range w.out.Bindings {
		if b.Scope == scope && b.Name == name && b.TypeName == typeName {
			return
		}
	}
	w.out.Bindings = append(w.out.Bindings, LocalBinding{
		Scope:    scope,
		Name:     name,
		TypeName: typeName,
		Line:     line,
	})
}

func (w *astWalker) recordBindingsFromParams(scope, enclosingFn string, params []string, line int) {
	if scope != "" && enclosingFn != "" {
		switch w.lang {
		case LangPython:
			w.addBinding(enclosingFn, "self", scope, line)
			w.addBinding(enclosingFn, "cls", scope, line)
		case LangTypeScript, LangJavaScript, LangJava, LangCSharp:
			w.addBinding(enclosingFn, "this", scope, line)
		case LangRuby:
			w.addBinding(enclosingFn, "self", scope, line)
		case LangRust:
			w.addBinding(enclosingFn, "self", scope, line)
		}
	}
	for _, raw := range params {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		switch w.lang {
		case LangTypeScript, LangJavaScript, LangPython, LangRust:
			if m := typedColonParamRe.FindStringSubmatch(p); len(m) == 3 {
				w.addBinding(enclosingFn, m[1], m[2], line)
			}
		case LangGo:
			if m := goTypedParamRe.FindStringSubmatch(p); len(m) == 3 {
				w.addBinding(enclosingFn, m[1], m[2], line)
			}
		case LangJava, LangCSharp:
			if m := javaTypedParamRe.FindStringSubmatch(p); len(m) == 3 {
				w.addBinding(enclosingFn, m[2], m[1], line)
			}
		}
	}
}

// recordLocalBinding extracts variable-to-type bindings from declarations and
// constructor assignments inside enclosingFn.
func (w *astWalker) recordLocalBinding(node *gotreesitter.Node, kind, enclosingFn string) {
	if enclosingFn == "" || node == nil {
		return
	}
	ln := int(node.StartPoint().Row) + 1
	switch w.lang {
	case LangTypeScript, LangJavaScript:
		if kind == "lexical_declaration" || kind == "variable_declaration" {
			txt := strings.TrimSuffix(strings.TrimSpace(node.Text(w.src)), ";")
			if m := tsVarDeclRe.FindStringSubmatch(txt); len(m) >= 3 {
				if m[2] != "" {
					w.addBinding(enclosingFn, m[1], m[2], ln)
				} else if len(m) > 3 {
					if cm := newCtorRe.FindStringSubmatch(m[3]); len(cm) == 2 {
						w.addBinding(enclosingFn, m[1], cm[1], ln)
					}
				}
			}
		}
	case LangPython:
		if kind == "assignment" {
			txt := strings.TrimSpace(node.Text(w.src))
			if m := pyAssignRe.FindStringSubmatch(txt); len(m) >= 4 {
				if m[2] != "" {
					w.addBinding(enclosingFn, m[1], m[2], ln)
				} else if cm := pyCtorCallRe.FindStringSubmatch(strings.TrimSpace(m[3])); len(cm) == 2 {
					w.addBinding(enclosingFn, m[1], cm[1], ln)
				}
			}
		}
	case LangGo:
		if kind == "short_var_declaration" {
			txt := strings.TrimSpace(node.Text(w.src))
			if m := goShortDeclRe.FindStringSubmatch(txt); len(m) == 3 {
				rhs := strings.TrimSpace(m[2])
				if cm := goCompositeLitRe.FindStringSubmatch(rhs); len(cm) == 2 {
					w.addBinding(enclosingFn, m[1], lastDotSegment(cm[1]), ln)
				} else if nm := goNewFuncRe.FindStringSubmatch(rhs); len(nm) == 2 {
					w.addBinding(enclosingFn, m[1], nm[1], ln)
				}
			}
		}
	case LangJava, LangCSharp:
		if kind == "local_variable_declaration" {
			txt := strings.TrimSuffix(strings.TrimSpace(node.Text(w.src)), ";")
			left, rhs, _ := strings.Cut(txt, "=")
			if m := javaTypedParamRe.FindStringSubmatch(strings.TrimSpace(left)); len(m) == 3 {
				w.addBinding(enclosingFn, m[2], m[1], ln)
			} else if cm := newCtorRe.FindStringSubmatch(rhs); len(cm) == 2 {
				fields := strings.Fields(left)
				if len(fields) >= 2 {
					w.addBinding(enclosingFn, fields[len(fields)-1], cm[1], ln)
				}
			}
		}
	}
}

// ResolveBindingType maps a receiver identifier (such as self, this, or a local
// variable) inside enclosingFn to its declared or inferred in-repo type name.
func ResolveBindingType(fi *FileIndex, enclosingFn, receiver string) string {
	if fi == nil || receiver == "" {
		return ""
	}
	clean := cleanReceiver(receiver)
	for _, b := range fi.Bindings {
		if b.Scope == enclosingFn && b.Name == clean {
			return b.TypeName
		}
	}
	if dot := strings.IndexByte(enclosingFn, '.'); dot > 0 && (clean == "self" || clean == "this" || clean == "cls") {
		return enclosingFn[:dot]
	}
	return ""
}

func isPrimitiveTypeName(t string) bool {
	switch strings.ToLower(t) {
	case "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64",
		"float", "float32", "float64", "double", "decimal", "number", "bool", "boolean",
		"str", "string", "byte", "rune", "char", "void", "any", "unknown", "object",
		"dict", "list", "set", "tuple", "none", "null", "undefined", "error", "var", "auto":
		return true
	default:
		return false
	}
}

func lastDotSegment(s string) string {
	if i := strings.LastIndexByte(s, '.'); i >= 0 {
		return s[i+1:]
	}
	return s
}

func extractReturnTypeFromSignature(lang Language, sig string) string {
	switch lang {
	case LangPython, LangRust:
		if _, after, ok := strings.Cut(sig, "->"); ok {
			t := strings.TrimSpace(strings.TrimSuffix(after, ":"))
			t = strings.TrimSpace(strings.TrimSuffix(t, "{"))
			return cleanReceiver(t)
		}
	case LangTypeScript:
		if idx := strings.LastIndex(sig, "):"); idx > 0 {
			t := strings.TrimSpace(strings.TrimSuffix(sig[idx+2:], "{"))
			t = strings.TrimSpace(strings.TrimPrefix(t, "Promise<"))
			t = strings.TrimSuffix(t, ">")
			return cleanReceiver(t)
		}
	case LangGo:
		if idx := strings.LastIndex(sig, ")"); idx > 0 && idx+1 < len(sig) {
			rest := strings.TrimSpace(strings.TrimSuffix(sig[idx+1:], "{"))
			rest = strings.Trim(rest, "()")
			first, _, _ := strings.Cut(rest, ",")
			return cleanReceiver(lastDotSegment(strings.TrimSpace(first)))
		}
	}
	return ""
}
