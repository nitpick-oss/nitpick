package grounding

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// TypecheckRunner executes flag-isolated CLI typecheckers (go vet, tsc,
// pyright) over changed production and test files and memoizes each language
// run for the duration of a review.
type TypecheckRunner struct {
	repoRoot string
	timeout  time.Duration
	lookPath func(string) (string, error)

	mu    sync.Mutex
	cache map[string]TypecheckReport
}

// NewTypecheckRunner builds a TypecheckRunner bound to repoRoot.
// Passing an empty repoRoot disables CLI execution cleanly so commit-pinned
// mismatches never attribute diagnostics from the wrong checkout revision.
func NewTypecheckRunner(repoRoot string, timeout time.Duration, lookPath func(string) (string, error)) *TypecheckRunner {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	return &TypecheckRunner{
		repoRoot: strings.TrimSpace(repoRoot),
		timeout:  timeout,
		lookPath: lookPath,
		cache:    map[string]TypecheckReport{},
	}
}

// CheckFiles runs applicable CLI typecheckers for paths, returning one report
// per touched supported language.
func (r *TypecheckRunner) CheckFiles(ctx context.Context, paths []string) []TypecheckReport {
	if r == nil || len(paths) == 0 {
		return nil
	}
	byLang := map[Language][]string{}
	for _, p := range paths {
		clean := filepath.ToSlash(filepath.Clean(strings.TrimSpace(p)))
		if clean == "" || clean == "." || strings.HasPrefix(clean, "../") || filepath.IsAbs(clean) {
			continue
		}
		lang := DetectLanguage(clean)
		switch lang {
		case LangGo:
			byLang[LangGo] = appendUnique(byLang[LangGo], clean)
		case LangTypeScript, LangJavaScript:
			byLang[LangTypeScript] = appendUnique(byLang[LangTypeScript], clean)
		case LangPython:
			byLang[LangPython] = appendUnique(byLang[LangPython], clean)
		}
	}

	var reports []TypecheckReport
	for _, lang := range []Language{LangGo, LangTypeScript, LangPython} {
		files := byLang[lang]
		if len(files) == 0 {
			continue
		}
		slices.Sort(files)
		key := string(lang) + ":" + strings.Join(files, "|")
		if cached, ok := r.loadCache(key); ok {
			reports = append(reports, cached)
			continue
		}
		var rep TypecheckReport
		if r.repoRoot == "" {
			rep = TypecheckReport{
				Tool:     toolNameForLang(lang),
				Language: lang,
				Coverage: CoverageUnavailable,
				Reason:   "no local worktree matching reviewed revision",
			}
		} else {
			switch lang {
			case LangGo:
				rep = r.runGoVet(ctx, files)
			case LangTypeScript:
				rep = r.runTSC(ctx, files)
			case LangPython:
				rep = r.runPyright(ctx, files)
			}
		}
		r.storeCache(key, rep)
		reports = append(reports, rep)
	}
	return reports
}

func (r *TypecheckRunner) loadCache(key string) (TypecheckReport, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rep, ok := r.cache[key]
	return rep, ok
}

func (r *TypecheckRunner) storeCache(key string, rep TypecheckReport) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cache[key] = rep
}

func toolNameForLang(lang Language) string {
	switch lang {
	case LangGo:
		return "go vet"
	case LangTypeScript, LangJavaScript:
		return "tsc"
	case LangPython:
		return "pyright"
	default:
		return string(lang)
	}
}

func (r *TypecheckRunner) runGoVet(ctx context.Context, files []string) TypecheckReport {
	rep := TypecheckReport{Tool: "go vet", Language: LangGo, Coverage: CoverageUnavailable}
	bin, err := r.lookPath("go")
	if err != nil {
		rep.Absent = true
		rep.Reason = "go binary not installed on PATH"
		return rep
	}
	// Group changed Go files by their nearest module root inside repoRoot.
	pkgByMod := map[string][]string{}
	for _, f := range files {
		dir := filepath.Dir(filepath.Join(r.repoRoot, filepath.FromSlash(f)))
		modRoot := findNearestFile(dir, r.repoRoot, "go.mod")
		if modRoot == "" {
			continue
		}
		relDir, relErr := filepath.Rel(modRoot, dir)
		if relErr != nil {
			continue
		}
		pkg := "./"
		if relDir != "." {
			pkg = "./" + filepath.ToSlash(relDir)
		}
		pkgByMod[modRoot] = appendUnique(pkgByMod[modRoot], pkg)
	}
	if len(pkgByMod) == 0 {
		rep.Coverage = CoveragePartial
		rep.Reason = "no go.mod found for changed Go files"
		return rep
	}

	rep.Coverage = CoverageComplete
	var partialReasons []string
	for _, modRoot := range sortedKeys(pkgByMod) {
		pkgs := pkgByMod[modRoot]
		runCtx, cancel := context.WithTimeout(ctx, r.timeout)
		args := append([]string{"vet", "-mod=readonly", "-json"}, pkgs...)
		cmd := exec.CommandContext(runCtx, bin, args...)
		cmd.Dir = modRoot
		// Disable network module downloads and auto-toolchain lookups under GOSUMDB=off.
		cmd.Env = append(os.Environ(), "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local")
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		runErr := cmd.Run()
		timedOut := runCtx.Err() != nil
		cancel()

		if timedOut {
			rep.Coverage = CoverageUnavailable
			rep.Degraded = true
			rep.Reason = "go vet timed out"
			return rep
		}
		combined := stdout.String() + "\n" + stderr.String()
		diags := parseGoVetOutput(r.repoRoot, modRoot, stdout.Bytes(), stderr.Bytes())
		rep.Diagnostics = append(rep.Diagnostics, diags...)
		if runErr != nil && isGoEnvIncomplete(combined) {
			rep.Coverage = CoveragePartial
			rep.Degraded = true
			partialReasons = appendUnique(partialReasons, "incomplete Go module cache under -mod=readonly")
		} else if runErr != nil && len(diags) == 0 {
			rep.Coverage = CoveragePartial
			rep.Degraded = true
			partialReasons = appendUnique(partialReasons, "go vet exited with unparsed error")
		}
	}
	if len(partialReasons) > 0 {
		rep.Reason = strings.Join(partialReasons, "; ")
	}
	return rep
}

func isGoEnvIncomplete(output string) bool {
	lower := strings.ToLower(output)
	for _, marker := range []string{
		"cannot find module",
		"no required module provides",
		"missing go.sum entry",
		"updates to go.mod needed",
		"go.mod file not found",
		"goproxy=off",
		"lookup disabled via goproxy=off",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

var goLineDiagRe = regexp.MustCompile(`^([^:\s]+\.go):(\d+)(?::(\d+))?:\s*(.+)$`)

func parseGoVetOutput(repoRoot, modRoot string, stdout, stderr []byte) []Diagnostic {
	var out []Diagnostic
	seen := map[string]bool{}
	add := func(d Diagnostic) {
		key := fmt.Sprintf("%s:%d:%s:%s", d.Path, d.Line, d.Code, d.Message)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, d)
	}

	// go vet -json emits a stream of JSON objects mapping package to analyzer to findings.
	for _, raw := range [][]byte{stdout, stderr} {
		dec := json.NewDecoder(bytes.NewReader(raw))
		for {
			var pkgMap map[string]map[string][]struct {
				Posn    string `json:"posn"`
				Message string `json:"message"`
			}
			if err := dec.Decode(&pkgMap); err != nil {
				if errors.Is(err, io.EOF) {
					break
				}
				break
			}
			for _, analyzers := range pkgMap {
				for analyzer, items := range analyzers {
					for _, item := range items {
						p, line, col := parsePosn(repoRoot, modRoot, item.Posn)
						if p == "" || line <= 0 {
							continue
						}
						add(Diagnostic{
							Tool:     "go vet",
							Path:     p,
							Line:     line,
							Column:   col,
							Severity: "error",
							Code:     analyzer,
							Message:  strings.TrimSpace(item.Message),
						})
					}
				}
			}
		}
	}

	// Compiler errors from go vet appear as plain path:line:col: message lines on stderr.
	for _, raw := range []string{string(stderr), string(stdout)} {
		for _, line := range strings.Split(raw, "\n") {
			line = strings.TrimSpace(line)
			m := goLineDiagRe.FindStringSubmatch(line)
			if len(m) == 0 {
				continue
			}
			lineNum, _ := strconv.Atoi(m[2])
			colNum, _ := strconv.Atoi(m[3])
			rel := normalizeRepoPath(repoRoot, modRoot, m[1])
			if rel == "" || lineNum <= 0 {
				continue
			}
			add(Diagnostic{
				Tool:     "go vet",
				Path:     rel,
				Line:     lineNum,
				Column:   colNum,
				Severity: "error",
				Code:     "compile",
				Message:  strings.TrimSpace(m[4]),
			})
		}
	}
	return out
}

func parsePosn(repoRoot, baseDir, posn string) (string, int, int) {
	parts := strings.Split(posn, ":")
	if len(parts) < 2 {
		return "", 0, 0
	}
	col := 0
	lineIdx := len(parts) - 1
	if len(parts) >= 3 {
		if c, err := strconv.Atoi(parts[len(parts)-1]); err == nil {
			col = c
			lineIdx = len(parts) - 2
		}
	}
	line, err := strconv.Atoi(parts[lineIdx])
	if err != nil {
		return "", 0, 0
	}
	filePath := strings.Join(parts[:lineIdx], ":")
	return normalizeRepoPath(repoRoot, baseDir, filePath), line, col
}

func (r *TypecheckRunner) runTSC(ctx context.Context, files []string) TypecheckReport {
	rep := TypecheckReport{Tool: "tsc", Language: LangTypeScript, Coverage: CoverageUnavailable}

	configs := map[string]bool{}
	for _, f := range files {
		dir := filepath.Dir(filepath.Join(r.repoRoot, filepath.FromSlash(f)))
		if cfgDir := findNearestFile(dir, r.repoRoot, "tsconfig.json"); cfgDir != "" {
			configs[cfgDir] = true
		}
	}
	if len(configs) == 0 {
		if r.findTSCBinary("") == "" {
			rep.Absent = true
			rep.Reason = "tsc binary not installed on PATH"
			return rep
		}
		rep.Coverage = CoveragePartial
		rep.Reason = "no tsconfig.json found for changed TypeScript/JavaScript files"
		return rep
	}

	hasNodeModules := false
	for cfgDir := range configs {
		if info, err := os.Stat(filepath.Join(cfgDir, "node_modules")); err == nil && info.IsDir() {
			hasNodeModules = true
			break
		}
	}
	if !hasNodeModules {
		if info, err := os.Stat(filepath.Join(r.repoRoot, "node_modules")); err == nil && info.IsDir() {
			hasNodeModules = true
		}
	}

	rep.Coverage = CoverageComplete
	if !hasNodeModules {
		rep.Coverage = CoveragePartial
		rep.Reason = "node_modules absent; external module types unverified"
	}

	fileSet := map[string]bool{}
	for _, f := range files {
		fileSet[f] = true
	}

	ranAny := false
	configMismatch := false
	for _, cfgDir := range sortedMapKeys(configs) {
		bin := r.findTSCBinary(cfgDir)
		if bin == "" {
			continue
		}
		ranAny = true
		runCtx, cancel := context.WithTimeout(ctx, r.timeout)
		cfgPath := filepath.Join(cfgDir, "tsconfig.json")
		cmd := exec.CommandContext(runCtx, bin, "--noEmit", "--skipLibCheck", "--incremental", "false", "--pretty", "false", "-p", cfgPath)
		cmd.Dir = cfgDir
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		runErr := cmd.Run()
		timedOut := runCtx.Err() != nil
		cancel()

		if timedOut {
			rep.Coverage = CoverageUnavailable
			rep.Degraded = true
			rep.Reason = "tsc timed out"
			return rep
		}
		diags := parseTSCOutput(r.repoRoot, cfgDir, stdout.String()+"\n"+stderr.String())
		for _, d := range diags {
			if d.Code == "TS6053" || d.Code == "TS5102" {
				configMismatch = true
			}
			if d.Code == "TS2307" || d.Code == "TS2688" {
				rep.Coverage = CoveragePartial
				if rep.Reason == "" {
					rep.Reason = "tsc reported missing external module/type definitions"
				}
			}
			if fileSet[d.Path] {
				rep.Diagnostics = append(rep.Diagnostics, d)
			}
		}
		if runErr != nil && len(diags) == 0 {
			rep.Coverage = CoveragePartial
			rep.Degraded = true
			rep.Reason = "tsc failed without structured diagnostics"
		}
	}
	if !ranAny {
		rep.Absent = true
		rep.Coverage = CoverageUnavailable
		rep.Reason = "tsc binary not installed on PATH"
		return rep
	}
	if configMismatch && len(rep.Diagnostics) == 0 {
		rep.Coverage = CoverageUnavailable
		rep.Reason = "tsconfig extends or TypeScript version mismatch without node_modules"
	}
	return rep
}

func (r *TypecheckRunner) findTSCBinary(startDir string) string {
	if r.repoRoot != "" {
		cur := startDir
		if cur == "" {
			cur = r.repoRoot
		}
		cur = filepath.Clean(cur)
		stop := filepath.Clean(r.repoRoot)
		for {
			local := filepath.Join(cur, "node_modules", ".bin", "tsc")
			if info, err := os.Stat(local); err == nil && !info.IsDir() {
				return local
			}
			if cur == stop || cur == filepath.Dir(cur) {
				break
			}
			cur = filepath.Dir(cur)
		}
	}
	bin, err := r.lookPath("tsc")
	if err != nil {
		return ""
	}
	return bin
}

var tscLineRe = regexp.MustCompile(`^(.+?)\((\d+),(\d+)\):\s+(error|warning)\s+(TS\d+):\s*(.+)$`)

func parseTSCOutput(repoRoot, baseDir, output string) []Diagnostic {
	var out []Diagnostic
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		m := tscLineRe.FindStringSubmatch(line)
		if len(m) == 0 {
			continue
		}
		lineNum, _ := strconv.Atoi(m[2])
		colNum, _ := strconv.Atoi(m[3])
		rel := normalizeRepoPath(repoRoot, baseDir, m[1])
		if rel == "" || lineNum <= 0 {
			continue
		}
		out = append(out, Diagnostic{
			Tool:     "tsc",
			Path:     rel,
			Line:     lineNum,
			Column:   colNum,
			Severity: m[4],
			Code:     m[5],
			Message:  strings.TrimSpace(m[6]),
		})
	}
	return out
}

func (r *TypecheckRunner) runPyright(ctx context.Context, files []string) TypecheckReport {
	rep := TypecheckReport{Tool: "pyright", Language: LangPython, Coverage: CoverageUnavailable}
	bin, err := r.lookPath("pyright")
	if err != nil {
		rep.Absent = true
		rep.Reason = "pyright binary not installed on PATH"
		return rep
	}

	var existing []string
	for _, f := range files {
		full := filepath.Join(r.repoRoot, filepath.FromSlash(f))
		if info, statErr := os.Stat(full); statErr == nil && !info.IsDir() {
			existing = append(existing, f)
		}
	}
	if len(existing) == 0 {
		rep.Coverage = CoverageUnavailable
		rep.Reason = "no changed Python files present in worktree"
		return rep
	}

	runCtx, cancel := context.WithTimeout(ctx, r.timeout)
	args := []string{"--outputjson"}
	if venvPython := findRepoVenvPython(r.repoRoot); venvPython != "" {
		args = append(args, "--pythonpath", venvPython)
	}
	args = append(args, existing...)
	cmd := exec.CommandContext(runCtx, bin, args...)
	cmd.Dir = r.repoRoot
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()
	timedOut := runCtx.Err() != nil
	cancel()

	if timedOut {
		rep.Coverage = CoverageUnavailable
		rep.Degraded = true
		rep.Reason = "pyright timed out"
		return rep
	}

	diags, missingImports, parsed := parsePyrightJSON(r.repoRoot, stdout.Bytes())
	if !parsed {
		rep.Coverage = CoverageUnavailable
		rep.Degraded = runErr != nil
		rep.Reason = "pyright returned non-JSON output"
		return rep
	}
	rep.Diagnostics = diags
	if missingImports {
		rep.Coverage = CoveragePartial
		rep.Reason = "pyright reported missing third-party imports (incomplete environment)"
	} else {
		rep.Coverage = CoverageComplete
	}
	return rep
}

func parsePyrightJSON(repoRoot string, raw []byte) ([]Diagnostic, bool, bool) {
	var payload struct {
		GeneralDiagnostics []struct {
			File     string `json:"file"`
			Severity string `json:"severity"`
			Message  string `json:"message"`
			Rule     string `json:"rule"`
			Range    struct {
				Start struct {
					Line      int `json:"line"`
					Character int `json:"character"`
				} `json:"start"`
				End struct {
					Line int `json:"line"`
				} `json:"end"`
			} `json:"range"`
		} `json:"generalDiagnostics"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, false, false
	}
	var out []Diagnostic
	missingImports := false
	for _, item := range payload.GeneralDiagnostics {
		if item.Rule == "reportMissingImports" || item.Rule == "reportMissingModuleSource" {
			missingImports = true
		}
		rel := normalizeRepoPath(repoRoot, repoRoot, item.File)
		if rel == "" {
			continue
		}
		out = append(out, Diagnostic{
			Tool:     "pyright",
			Path:     rel,
			Line:     item.Range.Start.Line + 1,
			EndLine:  item.Range.End.Line + 1,
			Column:   item.Range.Start.Character + 1,
			Severity: strings.ToLower(strings.TrimSpace(item.Severity)),
			Code:     item.Rule,
			Message:  strings.TrimSpace(item.Message),
		})
	}
	return out, missingImports, true
}

func findRepoVenvPython(repoRoot string) string {
	if repoRoot == "" {
		return ""
	}
	for _, rel := range []string{
		filepath.Join(".venv", "bin", "python"),
		filepath.Join(".venv", "bin", "python3"),
		filepath.Join("venv", "bin", "python"),
		filepath.Join("venv", "bin", "python3"),
		filepath.Join(".venv", "Scripts", "python.exe"),
	} {
		cand := filepath.Join(repoRoot, rel)
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			return cand
		}
	}
	return ""
}

func findNearestFile(startDir, stopRoot, name string) string {
	cur := filepath.Clean(startDir)
	stop := filepath.Clean(stopRoot)
	for {
		if info, err := os.Stat(filepath.Join(cur, name)); err == nil && !info.IsDir() {
			return cur
		}
		if cur == stop || cur == filepath.Dir(cur) {
			return ""
		}
		cur = filepath.Dir(cur)
	}
}

func normalizeRepoPath(repoRoot, baseDir, p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	abs := p
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(baseDir, filepath.FromSlash(p))
	}
	rel, err := filepath.Rel(repoRoot, abs)
	if err != nil {
		return ""
	}
	rel = filepath.ToSlash(filepath.Clean(rel))
	if rel == "." || strings.HasPrefix(rel, "../") {
		return ""
	}
	return rel
}

func appendUnique(items []string, v string) []string {
	if slices.Contains(items, v) {
		return items
	}
	return append(items, v)
}

func sortedKeys(m map[string][]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func sortedMapKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
