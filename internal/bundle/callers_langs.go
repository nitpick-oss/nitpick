package bundle

import (
	"path"
	"regexp"
	"strings"

	"github.com/nitpick-oss/nitpick/internal/diff"
)

// --- Rust callers -------------------------------------------------------------

var (
	rustPubFn    = regexp.MustCompile(`^\s*pub(?:\([^)]*\))?\s+(?:(?:async|const|unsafe|extern\s+"[^"]*")\s+)*fn\s+([A-Za-z_]\w*)`)
	rustAnyFn    = regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?(?:(?:async|const|unsafe|extern\s+"[^"]*")\s+)*fn\s+([A-Za-z_]\w*)`)
	rustImplHead = regexp.MustCompile(`^\s*impl(?:<[^>]*>)?\s+(?:[A-Za-z_][\w:]*\s+for\s+)?([A-Za-z_]\w*)`)
	rustConstDef = regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?(?:const|static)\s+([A-Z][A-Z0-9_]*)\b`)
)

func rustRedefined(content string, ranges [][2]int) []redefined {
	lines := splitLines(content)
	var out []redefined
	seen := map[redefined]bool{}
	currentImpl := ""
	implEnd := -1
	for i := 0; i < len(lines); i++ {
		if i >= implEnd {
			currentImpl = ""
			implEnd = -1
		}
		if m := rustImplHead.FindStringSubmatch(lines[i]); m != nil && strings.Contains(lines[i], "{") {
			currentImpl = m[1]
			implEnd = braceExtent(lines, i)
			continue
		}
		m := rustPubFn.FindStringSubmatch(lines[i])
		if m == nil {
			continue
		}
		lo := withLeadingComments(lines, i, "///", "//!", "#[")
		end := braceExtent(lines, i)
		if overlaps(ranges, lo+1, end) {
			r := redefined{name: m[1], receiver: currentImpl}
			if !seen[r] {
				seen[r] = true
				out = append(out, r)
			}
		}
		i = end - 1
	}
	return out
}

func rustEnclosingDef(lines []string, i int) int {
	if rustAnyFn.MatchString(lines[i]) {
		return i
	}
	indent := indentOf(lines[i])
	for j := i - 1; j >= 0; j-- {
		line := lines[j]
		if strings.TrimSpace(line) == "" {
			continue
		}
		if rustAnyFn.MatchString(line) && len(indentOf(line)) <= len(indent) {
			return j
		}
		if len(indentOf(line)) < len(indent) {
			indent = indentOf(line)
		}
		if len(line) > 0 && line[0] == '}' {
			return -1
		}
	}
	return -1
}

func rustPathCallRegexp(mod, name string) *regexp.Regexp {
	return regexp.MustCompile(`\b` + regexp.QuoteMeta(mod) + `\s*::\s*` + regexp.QuoteMeta(name) + `\s*(?:::<[^>]*>)?\s*\(`)
}

func rustMethodCallRegexp(name string) *regexp.Regexp {
	return regexp.MustCompile(`(?:\.|::)\s*` + regexp.QuoteMeta(name) + `\s*(?:::<[^>]*>)?\s*\(`)
}

func (c *relatedCollector) rustCallerWants(e *Entry) []want {
	source, ranges := redefinedSource(e)
	syms := rustRedefined(source, ranges)
	if len(syms) == 0 {
		return nil
	}
	dir := path.Dir(e.File.Path)
	if dir == "." {
		dir = ""
	}
	root := c.rustCrateRoot(dir)
	if root == "" {
		return nil
	}
	targets := sourcePaths(e)
	files := c.walkFiles(root, func(name string) bool {
		return strings.HasSuffix(name, ".rs") &&
			!strings.HasSuffix(name, "_test.rs") &&
			!strings.HasSuffix(name, "_tests.rs") &&
			name != "tests.rs"
	})

	var wants []want
	attached := map[string]int{}
	modName := strings.TrimSuffix(path.Base(e.File.Path), ".rs")
	for _, file := range files {
		content, ok := c.read(file)
		if !ok {
			continue
		}
		lines := splitLines(content)
		nonTestLines := make([]string, len(lines))
		copy(nonTestLines, lines)
		// Drop inline #[cfg(test)] blocks before import parsing and call matching
		// so test-only imports and calls are excluded like *_test files.
		for i := 0; i < len(lines); i++ {
			if strings.Contains(lines[i], "#[cfg(test)]") {
				end := braceExtent(lines, i)
				for j := i; j < end && j < len(nonTestLines); j++ {
					nonTestLines[j] = ""
				}
				i = end - 1
			}
		}
		nonTestContent := strings.Join(nonTestLines, "\n")
		uses := c.rustUseTargets(&Entry{File: &diff.File{Path: file}, Content: nonTestContent}, root)
		locals := map[string]string{}
		var mods []string
		importsTarget := false
		for local, target := range uses {
			if !targets[target] {
				continue
			}
			importsTarget = true
			if mod, isMod := strings.CutPrefix(local, "mod:"); isMod {
				mods = append(mods, mod)
			} else {
				locals[local] = local
			}
		}
		if !importsTarget {
			continue
		}
		code := codeLines(nonTestLines, false)
		codeText := strings.Join(code, "\n")
		constAt := regexpConstAt(nonTestLines, rustConstDef)
		for _, s := range syms {
			key := s.receiver + "::" + s.name
			if attached[key] >= maxCallersPerSymbol {
				continue
			}
			var alts []string
			if s.receiver != "" {
				recvRe := regexp.MustCompile(`\b` + regexp.QuoteMeta(s.receiver) + `\b`)
				if _, ok := locals[s.receiver]; ok || (len(mods) > 0 && recvRe.MatchString(codeText)) {
					alts = append(alts, rustMethodCallRegexp(s.name).String())
				}
			} else {
				if local, ok := locals[s.name]; ok {
					alts = append(alts, `\b`+regexp.QuoteMeta(local)+`\s*(?:::<[^>]*>)?\s*\(`)
				}
				for _, mod := range mods {
					alts = append(alts, rustPathCallRegexp(mod, s.name).String())
				}
			}
			if len(alts) == 0 {
				continue
			}
			re := regexp.MustCompile(strings.Join(alts, "|"))
			calls := modName + "::" + s.name
			if s.receiver != "" {
				calls = s.receiver + "::" + s.name
			}
			for _, start := range callSites(code, lines, s.name, re, rustEnclosingDef) {
				if attached[key] >= maxCallersPerSymbol {
					break
				}
				attached[key]++
				caller := callerName(lines[start])
				wants = append(wants, want{file: file, name: caller, line: start, calls: calls, uses: 1, extract: callerExtract(start, "///", "//!", "#[", "//")})
				for _, i := range callerConstants(lines, start, braceExtent(lines, start), constAt) {
					wants = append(wants, want{file: file, name: strings.TrimSpace(lines[i]), line: i, calls: calls, constant: true, caller: caller, callerLine: start, extract: constantExtract(i, "///", "//")})
				}
			}
		}
	}
	return wants
}

// --- Java and Kotlin callers --------------------------------------------------

var (
	jvmTypeDecl   = regexp.MustCompile(`^\s*(?:(?:public|private|protected|internal|abstract|final|open|sealed|data|static|value)\s+)*(?:class|interface|enum\s+class|enum|object|record)\s+([A-Za-z_]\w*)`)
	kotlinFunDecl = regexp.MustCompile(`^\s*(?:(?:public|protected|internal|override|open|final|inline|suspend|operator|infix|tailrec)\s+)*fun\s+(?:<[^>]*>\s*)?(?:[A-Za-z_][\w.<>?]*\.)?([A-Za-z_]\w*)\s*\(`)
	javaMethDecl  = regexp.MustCompile(`^\s*(?:(?:public|protected|static|final|synchronized|abstract|default|native)\s+)+(?:<[^>]*>\s*)?[A-Za-z_][\w.<>\[\]?,\s]*\s+([A-Za-z_]\w*)\s*\([^;]*\)\s*(?:throws\s+[^{]+)?\{`)
	jvmConstDef   = regexp.MustCompile(`^\s*(?:(?:public|private|protected|internal|static|final|const)\s+)+(?:val\s+|[A-Za-z_][\w.<>\[\]]*\s+)([A-Z][A-Z0-9_]*)\s*=`)
)

var jvmSkipNames = map[string]bool{
	"if": true, "for": true, "while": true, "switch": true, "catch": true, "return": true, "new": true,
}

func jvmRedefined(content, ext string, ranges [][2]int) []redefined {
	lines := splitLines(content)
	var out []redefined
	seen := map[redefined]bool{}
	currentType := ""
	typeEnd := -1
	for i := 0; i < len(lines); i++ {
		if i >= typeEnd {
			currentType = ""
			typeEnd = -1
		}
		if m := jvmTypeDecl.FindStringSubmatch(lines[i]); m != nil && strings.Contains(lines[i], "{") {
			currentType = m[1]
			typeEnd = braceExtent(lines, i)
			continue
		}
		var name string
		if ext == ".kt" {
			if strings.Contains(lines[i], "private ") {
				continue
			}
			if m := kotlinFunDecl.FindStringSubmatch(lines[i]); m != nil {
				name = m[1]
			}
		} else {
			if m := javaMethDecl.FindStringSubmatch(lines[i]); m != nil {
				name = m[1]
			}
		}
		if name == "" || jvmSkipNames[name] {
			continue
		}
		lo := withLeadingComments(lines, i, "/**", "*", "*/", "//", "@")
		end := braceExtent(lines, i)
		if overlaps(ranges, lo+1, end) {
			r := redefined{name: name, receiver: currentType}
			if !seen[r] {
				seen[r] = true
				out = append(out, r)
			}
		}
		i = end - 1
	}
	return out
}

func jvmEnclosingDef(lines []string, i int) int {
	isDef := func(line string) bool {
		if m := kotlinFunDecl.FindStringSubmatch(line); m != nil && !jvmSkipNames[m[1]] {
			return true
		}
		if m := javaMethDecl.FindStringSubmatch(line); m != nil && !jvmSkipNames[m[1]] {
			return true
		}
		return false
	}
	if isDef(lines[i]) {
		return i
	}
	indent := indentOf(lines[i])
	for j := i - 1; j >= 0; j-- {
		line := lines[j]
		if strings.TrimSpace(line) == "" {
			continue
		}
		if isDef(line) && len(indentOf(line)) <= len(indent) {
			return j
		}
		if len(indentOf(line)) < len(indent) {
			indent = indentOf(line)
		}
		if len(line) > 0 && line[0] == '}' {
			return -1
		}
	}
	return -1
}

func (c *relatedCollector) jvmCallerWants(e *Entry, ext string) []want {
	source, ranges := redefinedSource(e)
	syms := jvmRedefined(source, ext, ranges)
	if len(syms) == 0 {
		return nil
	}
	pkg := ""
	if m := jvmPackage.FindStringSubmatch(source); m != nil {
		pkg = m[1]
	}
	root := jvmSourceRoot(e.File.Path, pkg)
	baseName := strings.TrimSuffix(path.Base(e.File.Path), path.Ext(e.File.Path))
	files := c.walkFiles(root, func(name string) bool {
		matchedExt := ""
		switch {
		case strings.HasSuffix(name, ext):
			matchedExt = ext
		case ext == ".kt" && strings.HasSuffix(name, ".kts"):
			matchedExt = ".kts"
		default:
			return false
		}
		stem := strings.TrimSuffix(name, matchedExt)
		return !strings.HasSuffix(stem, "Test") && !strings.HasSuffix(stem, "Tests")
	})

	var wants []want
	attached := map[string]int{}
	for _, file := range files {
		content, ok := c.read(file)
		if !ok {
			continue
		}
		filePkg := ""
		if m := jvmPackage.FindStringSubmatch(content); m != nil {
			filePkg = m[1]
		}
		samePkg := pkg != "" && filePkg == pkg
		imported := map[string]bool{}
		wildcardPkg := false
		for _, m := range jvmImport.FindAllStringSubmatch(content, -1) {
			imp := m[1]
			if pkg != "" && imp == pkg {
				wildcardPkg = true
				continue
			}
			if pkg != "" && strings.HasPrefix(imp, pkg+".") {
				rest := strings.TrimPrefix(imp, pkg+".")
				parts := strings.Split(rest, ".")
				imported[parts[0]] = true
				imported[parts[len(parts)-1]] = true
			}
		}
		if !samePkg && !wildcardPkg && len(imported) == 0 {
			continue
		}
		lines := splitLines(content)
		code := codeLines(lines, false)
		codeText := strings.Join(code, "\n")
		constAt := regexpConstAt(lines, jvmConstDef)
		for _, s := range syms {
			key := s.receiver + "." + s.name
			if attached[key] >= maxCallersPerSymbol {
				continue
			}
			canReach := samePkg || wildcardPkg || imported[s.name] || (s.receiver != "" && imported[s.receiver]) || imported[baseName]
			if !canReach {
				continue
			}
			var re *regexp.Regexp
			if s.receiver != "" {
				recvRe := regexp.MustCompile(`\b` + regexp.QuoteMeta(s.receiver) + `\b`)
				if !recvRe.MatchString(codeText) {
					continue
				}
				re = regexp.MustCompile(`(?:\.\s*` + regexp.QuoteMeta(s.name) + `\s*\(|\b` + regexp.QuoteMeta(s.receiver) + `\s*\.\s*` + regexp.QuoteMeta(s.name) + `\s*\()`)
			} else {
				re = callRegexp(s.name)
			}
			calls := baseName + "." + s.name
			if s.receiver != "" {
				calls = s.receiver + "." + s.name
			}
			for _, start := range callSites(code, lines, s.name, re, jvmEnclosingDef) {
				if attached[key] >= maxCallersPerSymbol {
					break
				}
				attached[key]++
				caller := callerName(lines[start])
				wants = append(wants, want{file: file, name: caller, line: start, calls: calls, uses: 1, extract: callerExtract(start, "/**", "*", "*/", "//", "@")})
				for _, i := range callerConstants(lines, start, braceExtent(lines, start), constAt) {
					wants = append(wants, want{file: file, name: strings.TrimSpace(lines[i]), line: i, calls: calls, constant: true, caller: caller, callerLine: start, extract: constantExtract(i, "/**", "//")})
				}
			}
		}
	}
	return wants
}

// --- Ruby callers -------------------------------------------------------------

var (
	rubyClassMod = regexp.MustCompile(`^\s*(?:class|module)\s+([A-Z]\w*(?:::[A-Z]\w*)*)`)
	rubyMethDef  = regexp.MustCompile(`^\s*def\s+(?:self\.)?([A-Za-z_]\w*[?!=]?)`)
	rubyConstDef = regexp.MustCompile(`^\s*([A-Z][A-Z0-9_]*)\s*=`)
)

func rubyBlockEnd(lines []string, start int) int {
	indent := indentOf(lines[start])
	for i := start + 1; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		if t == "end" && indentOf(lines[i]) == indent {
			return i + 1
		}
	}
	return len(lines)
}

func rubyRedefined(content string, ranges [][2]int) []redefined {
	lines := splitLines(content)
	var out []redefined
	seen := map[redefined]bool{}
	currentOwner := ""
	ownerEnd := -1
	for i := 0; i < len(lines); i++ {
		if i >= ownerEnd {
			currentOwner = ""
			ownerEnd = -1
		}
		if m := rubyClassMod.FindStringSubmatch(lines[i]); m != nil {
			currentOwner = m[1]
			ownerEnd = rubyBlockEnd(lines, i)
			continue
		}
		m := rubyMethDef.FindStringSubmatch(lines[i])
		if m == nil {
			continue
		}
		lo := withLeadingComments(lines, i, "#")
		end := rubyBlockEnd(lines, i)
		if overlaps(ranges, lo+1, end) {
			r := redefined{name: m[1], receiver: currentOwner}
			if !seen[r] {
				seen[r] = true
				out = append(out, r)
			}
		}
		i = end - 1
	}
	return out
}

func rubyEnclosingDef(lines []string, i int) int {
	if rubyMethDef.MatchString(lines[i]) {
		return i
	}
	indent := indentOf(lines[i])
	for j := i - 1; j >= 0; j-- {
		line := lines[j]
		if strings.TrimSpace(line) == "" {
			continue
		}
		if rubyMethDef.MatchString(line) && len(indentOf(line)) <= len(indent) {
			return j
		}
		if len(indentOf(line)) < len(indent) {
			indent = indentOf(line)
		}
		if strings.TrimSpace(line) == "end" && len(indentOf(line)) == 0 {
			return -1
		}
	}
	return -1
}

func rubyExtract(start int) func(content, name string) (Related, bool) {
	return func(content, _ string) (Related, bool) {
		lines := splitLines(content)
		if start < 0 || start >= len(lines) {
			return Related{}, false
		}
		lo := withLeadingComments(lines, start, "#")
		hi := min(rubyBlockEnd(lines, start), lo+maxDefinitionLines)
		return Related{Line: lo + 1, Snippet: join(lines[lo:hi])}, true
	}
}

func (c *relatedCollector) rubyRequiresTarget(file, content string, targets map[string]bool) bool {
	dir := path.Dir(file)
	if dir == "." {
		dir = ""
	}
	for _, m := range rubyRequireRel.FindAllStringSubmatch(content, -1) {
		cand := path.Join(dir, m[1])
		if !strings.HasSuffix(cand, ".rb") {
			cand += ".rb"
		}
		if targets[cand] {
			return true
		}
	}
	for _, m := range rubyRequire.FindAllStringSubmatch(content, -1) {
		for _, cand := range []string{"lib/" + m[1] + ".rb", m[1] + ".rb"} {
			if targets[cand] {
				return true
			}
		}
	}
	return false
}

func (c *relatedCollector) rubyCallerWants(e *Entry) []want {
	source, ranges := redefinedSource(e)
	syms := rubyRedefined(source, ranges)
	if len(syms) == 0 {
		return nil
	}
	targets := sourcePaths(e)
	files := c.walkFiles("", func(name string) bool {
		return strings.HasSuffix(name, ".rb") && !strings.HasSuffix(name, "_spec.rb") && !strings.HasSuffix(name, "_test.rb")
	})

	var wants []want
	attached := map[string]int{}
	modName := strings.TrimSuffix(path.Base(e.File.Path), ".rb")
	for _, file := range files {
		content, ok := c.read(file)
		if !ok {
			continue
		}
		required := c.rubyRequiresTarget(file, content, targets)
		lines := splitLines(content)
		code := codeLines(lines, true)
		codeText := strings.Join(code, "\n")
		constAt := regexpConstAt(lines, rubyConstDef)
		for _, s := range syms {
			key := s.receiver + "." + s.name
			if attached[key] >= maxCallersPerSymbol {
				continue
			}
			recvConstMatch := false
			recvVarMatch := false
			if s.receiver != "" {
				recvRe := regexp.MustCompile(`\b` + regexp.QuoteMeta(s.receiver) + `\b`)
				recvConstMatch = recvRe.MatchString(codeText)
				if required && !recvConstMatch {
					varRe := regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(s.receiver) + `\b`)
					recvVarMatch = varRe.MatchString(codeText)
				}
			}
			// Rails autoload resolves class/module constants without require,
			// while an explicit require also allows snake/lower receiver variables
			// (e.g. billing.charge) so unrelated receivers stay excluded.
			if s.receiver != "" && !recvConstMatch && !recvVarMatch {
				continue
			}
			if !required && !recvConstMatch {
				continue
			}
			var re *regexp.Regexp
			if s.receiver != "" {
				re = regexp.MustCompile(`\.\s*` + regexp.QuoteMeta(s.name) + `\b`)
			} else {
				re = regexp.MustCompile(`\b` + regexp.QuoteMeta(s.name) + `\s*(?:\(|\s+[^\s=])`)
			}
			calls := modName + "." + s.name
			if s.receiver != "" {
				calls = s.receiver + "." + s.name
			}
			for _, start := range callSites(code, lines, s.name, re, rubyEnclosingDef) {
				if attached[key] >= maxCallersPerSymbol {
					break
				}
				attached[key]++
				caller := callerName(lines[start])
				wants = append(wants, want{file: file, name: caller, line: start, calls: calls, uses: 1, extract: rubyExtract(start)})
				for _, i := range callerConstants(lines, start, rubyBlockEnd(lines, start), constAt) {
					wants = append(wants, want{file: file, name: strings.TrimSpace(lines[i]), line: i, calls: calls, constant: true, caller: caller, callerLine: start, extract: constantExtract(i, "#")})
				}
			}
		}
	}
	return wants
}

// --- C and C++ callers --------------------------------------------------------

var (
	cFuncDef  = regexp.MustCompile(`^(?:[A-Za-z_][\w:*&<>\s]*?\s+)?(?:([A-Za-z_]\w*)::)?([A-Za-z_]\w*)\s*\([^;]*\)\s*(?:const\s*)?(?:noexcept\s*)?(?:override\s*)?\{`)
	cFuncDecl = regexp.MustCompile(`^(?:extern\s+)?[A-Za-z_][\w:*&<>\s]*?\b([A-Za-z_]\w*)\s*\([^;]*\)\s*;`)
	cConstDef = regexp.MustCompile(`^\s*(?:#\s*define\s+([A-Z][A-Z0-9_]*)\b|(?:static\s+)?(?:constexpr|const)\s+[A-Za-z_][\w:*&<>\s]*?\b([A-Z][A-Z0-9_]*)\s*=)`)
	cExts     = []string{".c", ".cc", ".cpp", ".cxx", ".h", ".hh", ".hpp", ".hxx"}
)

var cSkipNames = map[string]bool{
	"if": true, "for": true, "while": true, "switch": true, "catch": true, "return": true, "sizeof": true, "else": true,
}

func cRedefined(content, ext string, ranges [][2]int) []redefined {
	lines := splitLines(content)
	isHeader := ext == ".h" || ext == ".hh" || ext == ".hpp" || ext == ".hxx"
	var out []redefined
	seen := map[redefined]bool{}
	for i := 0; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if strings.HasPrefix(trimmed, "static ") {
			continue
		}
		if m := cFuncDef.FindStringSubmatch(lines[i]); m != nil && !cSkipNames[m[2]] {
			lo := withLeadingComments(lines, i, "/**", "/*", "*", "*/", "//")
			end := braceExtent(lines, i)
			if overlaps(ranges, lo+1, end) {
				r := redefined{name: m[2], receiver: m[1]}
				if !seen[r] {
					seen[r] = true
					out = append(out, r)
				}
			}
			i = end - 1
			continue
		}
		if isHeader {
			if m := cFuncDecl.FindStringSubmatch(lines[i]); m != nil && !cSkipNames[m[1]] {
				lo := withLeadingComments(lines, i, "/**", "/*", "*", "*/", "//")
				if overlaps(ranges, lo+1, i+1) {
					r := redefined{name: m[1]}
					if !seen[r] {
						seen[r] = true
						out = append(out, r)
					}
				}
			}
		}
	}
	return out
}

func cEnclosingDef(lines []string, i int) int {
	if m := cFuncDef.FindStringSubmatch(lines[i]); m != nil && !cSkipNames[m[2]] {
		return i
	}
	for j := i - 1; j >= 0; j-- {
		line := lines[j]
		if m := cFuncDef.FindStringSubmatch(line); m != nil && !cSkipNames[m[2]] {
			return j
		}
		if len(line) > 0 && line[0] == '}' {
			return -1
		}
	}
	return -1
}

func cHeaderTargets(e *Entry) map[string]bool {
	targets := sourcePaths(e)
	ext := strings.ToLower(path.Ext(e.File.Path))
	stem := strings.TrimSuffix(e.File.Path, ext)
	baseStem := strings.TrimSuffix(path.Base(e.File.Path), ext)
	for _, hdr := range []string{".h", ".hh", ".hpp", ".hxx"} {
		targets[stem+hdr] = true
		targets[path.Join("include", baseStem+hdr)] = true
		targets[baseStem+hdr] = true
	}
	return targets
}

func (c *relatedCollector) cIncludesTarget(file, content string, targets map[string]bool) bool {
	dir := path.Dir(file)
	if dir == "." {
		dir = ""
	}
	for _, m := range cInclude.FindAllStringSubmatch(content, -1) {
		for _, cand := range []string{path.Join(dir, m[1]), m[1], path.Join("include", m[1]), path.Join("src", m[1])} {
			cand = strings.TrimPrefix(cand, "./")
			if targets[cand] {
				return true
			}
		}
	}
	return false
}

func (c *relatedCollector) cCallerWants(e *Entry) []want {
	source, ranges := redefinedSource(e)
	ext := strings.ToLower(path.Ext(e.File.Path))
	syms := cRedefined(source, ext, ranges)
	if len(syms) == 0 {
		return nil
	}
	targets := cHeaderTargets(e)
	files := c.walkFiles("", func(name string) bool {
		if strings.HasPrefix(name, "test_") || strings.Contains(name, "_test.") {
			return false
		}
		for _, ce := range cExts {
			if strings.HasSuffix(name, ce) {
				return true
			}
		}
		return false
	})

	var wants []want
	attached := map[string]int{}
	modName := strings.TrimSuffix(path.Base(e.File.Path), ext)
	for _, file := range files {
		content, ok := c.read(file)
		if !ok {
			continue
		}
		if !c.cIncludesTarget(file, content, targets) {
			continue
		}
		lines := splitLines(content)
		code := codeLines(lines, false)
		constAt := regexpConstAt(lines, cConstDef)
		for _, s := range syms {
			key := s.receiver + "::" + s.name
			if attached[key] >= maxCallersPerSymbol {
				continue
			}
			var re *regexp.Regexp
			if s.receiver != "" {
				re = regexp.MustCompile(`(?:\.|->|::)\s*` + regexp.QuoteMeta(s.name) + `\s*\(`)
			} else {
				re = callRegexp(s.name)
			}
			calls := modName + "." + s.name
			if s.receiver != "" {
				calls = s.receiver + "::" + s.name
			}
			for _, start := range callSites(code, lines, s.name, re, cEnclosingDef) {
				if attached[key] >= maxCallersPerSymbol {
					break
				}
				attached[key]++
				caller := callerName(lines[start])
				wants = append(wants, want{file: file, name: caller, line: start, calls: calls, uses: 1, extract: callerExtract(start, "/**", "/*", "*", "*/", "//")})
				for _, i := range callerConstants(lines, start, braceExtent(lines, start), constAt) {
					wants = append(wants, want{file: file, name: strings.TrimSpace(lines[i]), line: i, calls: calls, constant: true, caller: caller, callerLine: start, extract: constantExtract(i, "//", "/*")})
				}
			}
		}
	}
	return wants
}
