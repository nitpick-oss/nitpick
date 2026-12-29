package grounding

import (
	"context"
	"encoding/json"
	"path"
	"strings"
	"unicode"
)

// ResolveImportTargets maps parsed imports in fromPath to concrete candidate
// repository-relative files that may define symbol, avoiding repo-wide greps
// whenever local module paths settle the target deterministically.
func ResolveImportTargets(ctx context.Context, reader FileReader, fromPath string, imports []ImportSpec, symbol string) []string {
	if reader == nil || fromPath == "" {
		return nil
	}
	lang := DetectLanguage(fromPath)
	recv, name := splitSymbolQuery(symbol)
	want := name
	if recv != "" {
		want = recv
	}
	dir := path.Dir(fromPath)
	if dir == "." {
		dir = ""
	}

	var candidates []string
	tryFile := func(p string) {
		p = strings.TrimPrefix(path.Clean(p), "./")
		if p == "" || p == "." || strings.HasPrefix(p, "../") {
			return
		}
		if len(candidates) >= 8 {
			return
		}
		if data, err := reader.ReadFile(ctx, p); err == nil && len(data) > 0 {
			candidates = appendUniqueCap(candidates, p, 8)
		}
	}

	switch lang {
	case LangTypeScript, LangJavaScript:
		tsAliases := loadTSAliases(ctx, reader, dir)
		for _, imp := range imports {
			if !importRelevant(imp, want, name) {
				continue
			}
			for _, base := range expandTSModule(dir, imp.Module, tsAliases) {
				for _, ext := range []string{"", ".ts", ".tsx", ".js", ".jsx", "/index.ts", "/index.tsx", "/index.js"} {
					tryFile(base + ext)
				}
			}
		}

	case LangPython:
		for _, imp := range imports {
			if !importRelevant(imp, want, name) {
				continue
			}
			for _, p := range expandPythonModule(dir, imp.Module, name) {
				tryFile(p)
			}
		}

	case LangGo:
		modPath := loadGoModulePath(ctx, reader, dir)
		for _, imp := range imports {
			if modPath == "" || !strings.HasPrefix(imp.Module, modPath) {
				continue
			}
			if imp.Alias != "" && recv != "" && imp.Alias != recv {
				continue
			}
			if imp.Alias == "" && recv != "" && path.Base(imp.Module) != recv {
				continue
			}
			sub := strings.TrimPrefix(strings.TrimPrefix(imp.Module, modPath), "/")
			if sub != "" {
				tryFile(path.Join(sub, strings.ToLower(name)+".go"))
				tryFile(path.Join(sub, path.Base(sub)+".go"))
			}
		}

	case LangJava:
		srcRoot := javaSourceRoot(fromPath)
		for _, imp := range imports {
			if !strings.HasSuffix(imp.Module, "."+want) && !strings.HasSuffix(imp.Module, "."+name) && !strings.HasSuffix(imp.Module, ".*") {
				continue
			}
			rel := strings.ReplaceAll(strings.TrimSuffix(imp.Module, ".*"), ".", "/")
			if strings.HasSuffix(imp.Module, ".*") {
				rel = path.Join(rel, want)
			}
			if srcRoot != "" {
				tryFile(path.Join(srcRoot, rel+".java"))
			}
			tryFile(rel + ".java")
		}
		if want != "" && dir != "" {
			tryFile(path.Join(dir, want+".java"))
		}

	case LangRuby:
		for _, imp := range imports {
			if imp.Relative {
				tryFile(path.Join(dir, imp.Module+".rb"))
				tryFile(path.Join(dir, imp.Module))
			} else {
				tryFile(path.Join("lib", imp.Module+".rb"))
				tryFile(path.Join("app", "models", imp.Module+".rb"))
			}
		}
		if want != "" {
			snake := camelToSnake(want)
			for _, prefix := range []string{"app/models", "app/services", "app/controllers", "lib"} {
				tryFile(path.Join(prefix, snake+".rb"))
			}
		}

	case LangRust:
		for _, imp := range imports {
			if imp.Relative {
				tryFile(path.Join(dir, imp.Module+".rs"))
				tryFile(path.Join(dir, imp.Module, "mod.rs"))
				continue
			}
			if strings.HasPrefix(imp.Module, "crate::") {
				rel := strings.TrimPrefix(imp.Module, "crate::")
				if brace := strings.IndexByte(rel, '{'); brace > 0 {
					rel = strings.TrimSuffix(rel[:brace], "::")
				}
				parts := strings.Split(rel, "::")
				if len(parts) >= 2 {
					stem := strings.Join(parts[:len(parts)-1], "/")
					tryFile(path.Join("src", stem+".rs"))
					tryFile(path.Join("src", stem, "mod.rs"))
				}
			}
		}

	case LangCSharp:
		if want != "" && dir != "" {
			tryFile(path.Join(dir, want+".cs"))
		}
	}

	return candidates
}

func importRelevant(imp ImportSpec, want, name string) bool {
	if len(imp.Names) == 0 && imp.Alias == "" {
		return true
	}
	if imp.Alias != "" && (imp.Alias == want || imp.Alias == name) {
		return true
	}
	for _, n := range imp.Names {
		if n == want || n == name {
			return true
		}
	}
	return len(imp.Names) == 0
}

type tsAliasMap struct {
	baseDir string
	paths   map[string][]string
}

func loadTSAliases(ctx context.Context, reader FileReader, startDir string) *tsAliasMap {
	cur := startDir
	for range 6 {
		cfgPath := "tsconfig.json"
		if cur != "" {
			cfgPath = path.Join(cur, "tsconfig.json")
		}
		if m := parseTSConfigAliases(ctx, reader, cfgPath, 0); m != nil && len(m.paths) > 0 {
			return m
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
	return nil
}

func parseTSConfigAliases(ctx context.Context, reader FileReader, cfgPath string, depth int) *tsAliasMap {
	if depth > 4 || reader == nil {
		return nil
	}
	raw, err := reader.ReadFile(ctx, cfgPath)
	if err != nil || len(raw) == 0 {
		return nil
	}
	var parsed struct {
		Extends         string `json:"extends"`
		CompilerOptions struct {
			BaseURL string              `json:"baseUrl"`
			Paths   map[string][]string `json:"paths"`
		} `json:"compilerOptions"`
	}
	if json.Unmarshal(stripJSONComments(raw), &parsed) != nil {
		return nil
	}
	cfgDir := path.Dir(cfgPath)
	if cfgDir == "." {
		cfgDir = ""
	}
	merged := map[string][]string{}
	baseDir := cfgDir
	// Follow relative or workspace tsconfig extends chains before merging local overrides.
	if ext := strings.TrimSpace(parsed.Extends); ext != "" {
		var extCandidates []string
		if strings.HasPrefix(ext, ".") {
			joined := path.Join(cfgDir, ext)
			extCandidates = append(extCandidates, joined, joined+".json")
		} else if strings.HasPrefix(ext, "@") {
			parts := strings.SplitN(strings.TrimPrefix(ext, "@"), "/", 3)
			if len(parts) >= 2 {
				pkg := parts[1]
				rest := "tsconfig.json"
				if len(parts) == 3 {
					rest = parts[2]
				}
				extCandidates = append(extCandidates,
					path.Join("packages", pkg, rest),
					path.Join("packages", pkg, rest+".json"),
				)
			}
		}
		for _, cand := range extCandidates {
			if parentMap := parseTSConfigAliases(ctx, reader, cand, depth+1); parentMap != nil {
				for k, v := range parentMap.paths {
					merged[k] = v
				}
				if parentMap.baseDir != "" {
					baseDir = parentMap.baseDir
				}
				break
			}
		}
	}
	if parsed.CompilerOptions.BaseURL != "" && parsed.CompilerOptions.BaseURL != "." {
		baseDir = path.Join(cfgDir, parsed.CompilerOptions.BaseURL)
	}
	for k, v := range parsed.CompilerOptions.Paths {
		merged[k] = v
	}
	if len(merged) == 0 {
		return nil
	}
	return &tsAliasMap{baseDir: baseDir, paths: merged}
}

func stripJSONComments(raw []byte) []byte {
	var out strings.Builder
	for _, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "//") {
			continue
		}
		out.WriteString(line)
		out.WriteByte('\n')
	}
	return []byte(out.String())
}

func expandTSModule(dir, mod string, aliases *tsAliasMap) []string {
	if strings.HasPrefix(mod, ".") {
		return []string{path.Join(dir, mod)}
	}
	var out []string
	if aliases != nil {
		for pat, targets := range aliases.paths {
			prefix, suffix, hasStar := strings.Cut(pat, "*")
			if !hasStar {
				if mod == pat {
					for _, t := range targets {
						out = append(out, path.Join(aliases.baseDir, t))
						if aliases.baseDir != "" && !strings.HasPrefix(t, ".") {
							out = append(out, t)
						}
					}
				}
				continue
			}
			if strings.HasPrefix(mod, prefix) && strings.HasSuffix(mod, suffix) {
				mid := strings.TrimSuffix(strings.TrimPrefix(mod, prefix), suffix)
				for _, t := range targets {
					replaced := strings.Replace(t, "*", mid, 1)
					out = append(out, path.Join(aliases.baseDir, replaced))
					if aliases.baseDir != "" && !strings.HasPrefix(replaced, ".") {
						out = append(out, replaced)
					}
				}
			}
		}
	}
	// Resolve scoped monorepo workspace imports such as @calcom/lib/foo to packages/lib/foo.
	if strings.HasPrefix(mod, "@") {
		parts := strings.SplitN(strings.TrimPrefix(mod, "@"), "/", 3)
		if len(parts) >= 2 {
			pkg := parts[1]
			rest := ""
			if len(parts) == 3 {
				rest = parts[2]
			}
			for _, root := range []string{"packages", "apps", "libs"} {
				if rest == "" {
					out = append(out, path.Join(root, pkg, "index"), path.Join(root, pkg, "src", "index"))
				} else {
					out = append(out, path.Join(root, pkg, rest), path.Join(root, pkg, "src", rest))
				}
			}
		}
	}
	return out
}

func expandPythonModule(dir, mod, symName string) []string {
	var out []string
	if strings.HasPrefix(mod, ".") {
		dots := 0
		for dots < len(mod) && mod[dots] == '.' {
			dots++
		}
		baseDir := dir
		for range dots - 1 {
			baseDir = path.Dir(baseDir)
			if baseDir == "." {
				baseDir = ""
			}
		}
		rest := strings.ReplaceAll(mod[dots:], ".", "/")
		joined := path.Join(baseDir, rest)
		out = append(out, joined+".py", path.Join(joined, "__init__.py"))
		if symName != "" {
			out = append(out, path.Join(joined, symName+".py"))
		}
		return out
	}
	rel := strings.ReplaceAll(mod, ".", "/")
	for _, root := range []string{"", "src"} {
		joined := path.Join(root, rel)
		out = append(out, joined+".py", path.Join(joined, "__init__.py"))
		if symName != "" {
			out = append(out, path.Join(joined, symName+".py"))
		}
	}
	return out
}

func loadGoModulePath(ctx context.Context, reader FileReader, startDir string) string {
	cur := startDir
	for range 6 {
		gm := "go.mod"
		if cur != "" {
			gm = path.Join(cur, "go.mod")
		}
		if raw, err := reader.ReadFile(ctx, gm); err == nil {
			for _, line := range strings.Split(string(raw), "\n") {
				if mod, ok := strings.CutPrefix(strings.TrimSpace(line), "module "); ok {
					return strings.TrimSpace(mod)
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
	return ""
}

func javaSourceRoot(filePath string) string {
	for _, marker := range []string{"/src/main/java/", "/src/test/java/", "src/main/java/", "src/test/java/"} {
		if idx := strings.Index(filePath, marker); idx >= 0 {
			return strings.TrimSuffix(filePath[:idx+len(marker)], "/")
		}
	}
	return ""
}

func camelToSnake(s string) string {
	var b strings.Builder
	for i, r := range s {
		if unicode.IsUpper(r) && i > 0 {
			b.WriteByte('_')
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}
