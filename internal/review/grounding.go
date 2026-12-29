package review

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	llms "github.com/nocturnium/llm-go-sdk/v6"

	"github.com/nitpick-oss/nitpick/internal/bundle"
	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/diff"
	"github.com/nitpick-oss/nitpick/internal/grounding"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

// repoToolsReader adapts repoTools to grounding.FileReader and
// grounding.BaseFileReader without introducing a package cycle.
type repoToolsReader struct {
	tools *repoTools
}

func (r repoToolsReader) ReadFile(ctx context.Context, path string) ([]byte, error) {
	if r.tools == nil {
		return nil, vcs.ErrNotFound
	}
	return r.tools.fileBytes(ctx, path)
}

func (r repoToolsReader) ReadBaseFile(ctx context.Context, path string) ([]byte, error) {
	if r.tools == nil {
		return nil, vcs.ErrNotFound
	}
	base := strings.TrimSpace(r.tools.ref.Base)
	if base == "" || strings.HasPrefix(base, "-") {
		return nil, vcs.ErrNotFound
	}
	if r.tools.root != "" {
		showCtx, cancel := context.WithTimeout(ctx, toolGrepTimeout)
		defer cancel()
		cmd := exec.CommandContext(showCtx, "git", "--no-pager", "show", base+":"+path)
		cmd.Dir = r.tools.root
		if out, err := cmd.Output(); err == nil {
			return out, nil
		}
	}
	if r.tools.provider != nil && r.tools.provider.Name() != "local" {
		baseRef := r.tools.ref
		baseRef.Head = base
		return r.tools.provider.FileContent(ctx, baseRef, path)
	}
	return nil, vcs.ErrNotFound
}

func (r repoToolsReader) Grep(ctx context.Context, pattern, pathGlob string) ([]grounding.GrepMatch, error) {
	if r.tools == nil || !r.tools.canSearch() {
		return nil, nil
	}
	raw := r.tools.grep(ctx, pattern, pathGlob)
	if raw == "(no matches)" || strings.HasPrefix(raw, "search is unavailable") || strings.HasPrefix(raw, "the search ") {
		return nil, nil
	}
	var out []grounding.GrepMatch
	for _, line := range strings.Split(raw, "\n") {
		p, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		numStr, text, ok := strings.Cut(rest, ":")
		if !ok {
			continue
		}
		num, err := strconv.Atoi(numStr)
		if err != nil {
			continue
		}
		out = append(out, grounding.GrepMatch{Path: p, Line: num, Text: text})
	}
	return out, nil
}

func (r repoToolsReader) CanSearch() bool {
	return r.tools != nil && r.tools.canSearch()
}

// worktreeMatchesHead reports whether root's working tree matches the reviewed
// revision so CLI typecheckers and LSP servers never inspect the wrong commit.
func worktreeMatchesHead(root string, ref vcs.Ref) bool {
	if strings.TrimSpace(root) == "" {
		return false
	}
	if ref.Head == "" || ref.Head == vcs.Worktree {
		return true
	}
	cmd := exec.Command("git", "rev-parse", "HEAD")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(out)) == strings.TrimSpace(ref.Head)
}

func (e *Engine) groundingConfig() config.Grounding {
	if e != nil && e.Config != nil {
		return e.Config.Review.Grounding
	}
	return config.DefaultGrounding()
}

func (e *Engine) buildGroundingVerifier(tools *repoTools) *grounding.Verifier {
	cfg := e.groundingConfig()
	if !cfg.IsEnabled() {
		return grounding.NewVerifier(cfg, grounding.Options{})
	}
	wt := ""
	if tools != nil && tools.canSearch() && worktreeMatchesHead(tools.root, tools.ref) {
		wt = tools.root
	}
	trusted := e != nil && e.Config != nil && (slices.Contains(e.Config.Linters.Trusted, "*") || slices.Contains(e.Config.Linters.Trusted, "jdtls"))
	var reader grounding.FileReader
	var baseReader grounding.BaseFileReader
	if tools != nil && tools.canRead() {
		adapter := repoToolsReader{tools: tools}
		reader = adapter
		baseReader = adapter
	}
	return grounding.NewVerifier(cfg, grounding.Options{
		WorktreeRoot: wt,
		Trusted:      trusted,
		Reader:       reader,
		BaseReader:   baseReader,
	})
}

func (e *Engine) activeGrounding(tools *repoTools) (*grounding.Verifier, func()) {
	if e != nil && e.grounding != nil {
		return e.grounding, func() {}
	}
	ge := e.buildGroundingVerifier(tools)
	return ge, ge.Close
}

// lspNavigationTools returns the three single-turn built-in LSP navigation
// tools exposed to generation agents, swarm peers/overseer, critique, and verify.
func lspNavigationTools(canGround bool) []llms.Tool {
	if !canGround {
		return nil
	}
	return []llms.Tool{
		toolDef("goto_definition",
			"Resolve a function, method, class, or type definition via import graph, built-in AST, or external LSP, returning exact path:line, signature, and up to 40 lines of implementation body in one call.",
			`{"type":"object","properties":{"symbol":{"type":"string","description":"Symbol or receiver.method name (e.g. safe_urlopen, KeyStore.getProvider, Tempfile#size)"},"path":{"type":"string","description":"Optional repository-relative path where the symbol is referenced"},"line":{"type":"integer","description":"Optional 1-based line number of the reference"}},"required":["symbol"]}`),
		toolDef("find_references",
			"Find AST-verified cross-file call sites for a function or method (filtering out comments and strings), returning enclosing function names and parsed argument counts.",
			`{"type":"object","properties":{"symbol":{"type":"string","description":"Function or receiver.method name to find callers for"},"path":{"type":"string","description":"Optional repository-relative path to scope language"}},"required":["symbol"]}`),
		toolDef("find_implementations",
			"Find subclasses, interface/trait implementers, and overrides of a type or interface across the repository, noting which required abstract/interface methods each concrete implementer defines or misses.",
			`{"type":"object","properties":{"type_name":{"type":"string","description":"Interface, abstract class, trait, or base class name"},"path":{"type":"string","description":"Optional repository-relative path where the type is declared or referenced"}},"required":["type_name"]}`),
	}
}

// groundingTools returns the LSP navigation tools plus check_types for
// deep_critique and verifyFindings.
func groundingTools(canGround bool) []llms.Tool {
	if !canGround {
		return nil
	}
	return append(lspNavigationTools(true), toolDef("check_types",
		"Run or read cached deterministic typechecker/LSP diagnostics (go vet, tsc, pyright, LSP) for one or more repository paths. Returns explicit coverage=complete, partial, or unavailable.",
		`{"type":"object","properties":{"paths":{"type":"array","items":{"type":"string"},"description":"Repository-relative file paths to typecheck"}},"required":["paths"]}`))
}

func isGroundingTool(name string) bool {
	switch name {
	case "goto_definition", "find_references", "find_implementations", "check_types", "resolve_symbol":
		return true
	default:
		return false
	}
}

func runGroundingTool(ctx context.Context, ge *grounding.Verifier, name string, args map[string]any) (string, bool) {
	if ge == nil || !ge.Enabled() {
		return "", false
	}
	switch name {
	case "goto_definition", "resolve_symbol":
		p := str(args["path"])
		if p == "" {
			p = str(args["path_hint"])
		}
		return ge.GotoDefinitionTool(ctx, str(args["symbol"]), p, intArg(args["line"])), true
	case "find_references":
		p := str(args["path"])
		if p == "" {
			p = str(args["path_hint"])
		}
		return ge.FindReferencesTool(ctx, str(args["symbol"]), p), true
	case "find_implementations":
		typ := str(args["type_name"])
		if typ == "" {
			typ = str(args["symbol"])
		}
		p := str(args["path"])
		if p == "" {
			p = str(args["path_hint"])
		}
		return ge.FindImplementationsTool(ctx, typ, p), true
	case "check_types":
		paths := stringSliceArg(args["paths"])
		if len(paths) == 0 {
			if single := strings.TrimSpace(str(args["path"])); single != "" {
				paths = []string{single}
			}
		}
		return ge.CheckTypesTool(ctx, paths), true
	default:
		return "", false
	}
}

func stringSliceArg(v any) []string {
	switch x := v.(type) {
	case []any:
		out := make([]string, 0, len(x))
		for _, item := range x {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	case []string:
		return x
	case string:
		if strings.TrimSpace(x) == "" {
			return nil
		}
		parts := strings.Split(x, ",")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			if trimmed := strings.TrimSpace(p); trimmed != "" {
				out = append(out, trimmed)
			}
		}
		return out
	default:
		return nil
	}
}

func (e *Engine) batchImpactBrief(ctx context.Context, ge *grounding.Verifier, b bundle.Batch) *grounding.ImpactBrief {
	if ge == nil || !ge.Enabled() || len(b.Entries) == 0 {
		return nil
	}
	paths := make([]string, 0, len(b.Entries))
	sources := make(map[string]string, len(b.Entries))
	changedLines := make(map[string]map[int]bool, len(b.Entries))
	for _, entry := range b.Entries {
		if entry.File == nil {
			continue
		}
		p := entry.File.Path
		paths = append(paths, p)
		if entry.Content != "" && !entry.Truncated {
			sources[p] = entry.Content
		}
		for _, h := range entry.File.Hunks {
			for _, ln := range h.Lines {
				if ln.Kind == diff.LineAdded && ln.NewLine > 0 {
					if changedLines[p] == nil {
						changedLines[p] = map[int]bool{}
					}
					changedLines[p][ln.NewLine] = true
				}
			}
		}
	}
	start := time.Now()
	brief := ge.AnalyzeImpactWithLines(ctx, paths, sources, changedLines)
	if brief != nil && (len(brief.Defects) > 0 || len(brief.ChangedCallers) > 0 || len(brief.ChangedImpls) > 0 || len(brief.TypeDiagnostics) > 0 || len(brief.CalleeSignatures) > 0) {
		e.log().Info("built-in LSP impact brief ready",
			"elapsed", time.Since(start).Round(time.Millisecond),
			"defects", len(brief.Defects),
			"changed_callers", len(brief.ChangedCallers),
			"changed_impls", len(brief.ChangedImpls),
			"type_diags", len(brief.TypeDiagnostics),
			"callees", len(brief.CalleeSignatures))
	}
	return brief
}

func claimInputsFor(findings []Finding) []grounding.ClaimInput {
	out := make([]grounding.ClaimInput, len(findings))
	for i, f := range findings {
		out[i] = grounding.ClaimInput{
			Path:      f.Path,
			Line:      f.Line,
			EndLine:   f.EndLine,
			Title:     f.Title,
			Rationale: f.Rationale,
			Citation:  f.Citation,
		}
	}
	return out
}

func changedPathsForGrounding(plan *bundle.Plan, findings []Finding) []string {
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	if plan != nil {
		for _, b := range plan.Batches {
			for _, entry := range b.Entries {
				if entry.File != nil {
					add(entry.File.Path)
				}
			}
		}
	}
	for _, f := range findings {
		add(f.Path)
	}
	return out
}

// logDegradedGrounding logs degraded optional external typecheckers or LSP
// servers as warnings without marking the review incomplete, because the
// in-process built-in LSP remains active.
func (e *Engine) logDegradedGrounding(snap *grounding.Snapshot) {
	if snap == nil || len(snap.Statuses) == 0 {
		return
	}
	for _, st := range snap.Statuses {
		if !st.Degraded {
			continue
		}
		e.log().Warn("optional grounding checker degraded",
			"checker", st.Name,
			"language", string(st.Language),
			"coverage", string(st.Coverage),
			"reason", st.Reason)
	}
}

type crossFileSymbol struct {
	name      string
	targetDir string
}

// critiqueVerifyTracker tracks per-finding repository verification coverage
// during deepCritique so premature unsupported rejections or unverified
// cross-file approvals trigger targeted lookup turns only when concrete
// unverified targets exist.
type critiqueVerifyTracker struct {
	findings         []Finding
	claims           []grounding.ClaimInput
	externalSymbols  [][]string
	repoCrossSymbols [][]crossFileSymbol
	prepass          *grounding.Snapshot
	inspectedPaths   map[string]bool
	inspectedSymbols map[string]bool
	totalLookups     int
}

func newCritiqueVerifyTracker(ctx context.Context, tools *repoTools, findings []Finding, files map[string]*diff.File, sources map[string]string, prepass *grounding.Snapshot) *critiqueVerifyTracker {
	claims := claimInputsFor(findings)
	extSyms := make([][]string, len(findings))
	crossSyms := make([][]crossFileSymbol, len(findings))

	type pendingSym struct {
		idx        int
		sym        string
		base       string
		originPath string
	}
	var pending []pendingSym
	uniqueBases := map[string]bool{}
	for i, f := range findings {
		shown := ""
		if file := files[f.Path]; file != nil {
			shown += diffWindow(file, f.Line, deepEvidenceLines) + "\n"
		}
		if src := sources[f.Path]; src != "" && f.Line > 0 {
			shown += sourceWindow(src, f.Line, deepSourceLines) + "\n"
		}
		for _, sym := range grounding.ExtractClaimSymbols(claims[i]) {
			if symbolDefinedInWindow(sym, shown) {
				continue
			}
			extSyms[i] = append(extSyms[i], sym)
			if target := prepassCrossFileTarget(prepass, sym, f.Path); target != "" {
				crossSyms[i] = append(crossSyms[i], crossFileSymbol{name: sym, targetDir: target})
				continue
			}
			if base := symbolBaseName(sym); len(base) >= 3 && len(uniqueBases) < 24 {
				uniqueBases[base] = true
				pending = append(pending, pendingSym{idx: i, sym: sym, base: base, originPath: f.Path})
			}
		}
	}

	reader := repoToolsReader{tools: tools}
	if len(pending) > 0 && reader.CanSearch() {
		matchesByBase := batchFindCrossFileTargets(ctx, reader, uniqueBases)
		for _, item := range pending {
			for _, candidatePath := range matchesByBase[item.base] {
				if candidatePath != "" && candidatePath != item.originPath {
					crossSyms[item.idx] = append(crossSyms[item.idx], crossFileSymbol{name: item.sym, targetDir: candidatePath})
					break
				}
			}
		}
	}

	return &critiqueVerifyTracker{
		findings:         findings,
		claims:           claims,
		externalSymbols:  extSyms,
		repoCrossSymbols: crossSyms,
		prepass:          prepass,
		inspectedPaths:   map[string]bool{},
		inspectedSymbols: map[string]bool{},
	}
}

func prepassCrossFileTarget(prepass *grounding.Snapshot, sym, originPath string) string {
	if prepass == nil {
		return ""
	}
	for _, d := range prepass.Symbols[sym] {
		if d.Path != "" && d.Path != originPath {
			return d.Path
		}
	}
	return ""
}

func symbolBaseName(sym string) string {
	base := sym
	for _, sep := range []string{"#", "::", "."} {
		if idx := strings.LastIndex(base, sep); idx >= 0 {
			base = base[idx+len(sep):]
		}
	}
	return strings.TrimSpace(base)
}

const batchCrossFileGrepTimeout = 1500 * time.Millisecond

func batchFindCrossFileTargets(ctx context.Context, reader repoToolsReader, bases map[string]bool) map[string][]string {
	out := map[string][]string{}
	if len(bases) == 0 {
		return out
	}
	names := make([]string, 0, len(bases))
	for b := range bases {
		names = append(names, regexp.QuoteMeta(b))
	}
	slices.Sort(names)
	pattern := `(func|def|class|function|interface|type)[[:space:]]+.*(` + strings.Join(names, "|") + `)([^[:alnum:]_]|$)`
	grepCtx, cancel := context.WithTimeout(ctx, batchCrossFileGrepTimeout)
	defer cancel()
	matches, err := reader.Grep(grepCtx, pattern, "")
	if err != nil {
		return out
	}
	for _, m := range matches {
		for b := range bases {
			if strings.Contains(m.Text, b) && !slices.Contains(out[b], m.Path) {
				out[b] = append(out[b], m.Path)
			}
		}
	}
	return out
}

var defPatternInWindow = regexp.MustCompile(`(?m)\b(?:func|def|class|interface|type|function|const|let|var|public|private|protected)\b`)

func symbolDefinedInWindow(sym, shown string) bool {
	if strings.TrimSpace(shown) == "" {
		return false
	}
	name := symbolBaseName(sym)
	if name == "" {
		return false
	}
	for _, line := range strings.Split(shown, "\n") {
		if strings.Contains(line, name) && defPatternInWindow.MatchString(line) {
			return true
		}
	}
	return false
}

func (t *critiqueVerifyTracker) recordToolCall(name string, args map[string]any, result string) {
	if t == nil {
		return
	}
	t.totalLookups++
	switch name {
	case "read_file":
		if p := strings.TrimSpace(str(args["path"])); p != "" {
			t.inspectedPaths[p] = true
		}
	case "grep_repo":
		if pat := strings.TrimSpace(str(args["pattern"])); pat != "" {
			t.inspectedSymbols[strings.ToLower(pat)] = true
		}
		for _, line := range strings.Split(result, "\n") {
			if p, _, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(p) != "" {
				t.inspectedPaths[strings.TrimSpace(p)] = true
			}
		}
	case "goto_definition", "resolve_symbol", "find_references", "find_implementations":
		for _, key := range []string{"symbol", "type_name"} {
			if sym := strings.TrimSpace(str(args[key])); sym != "" {
				t.inspectedSymbols[strings.ToLower(sym)] = true
				if base := symbolBaseName(sym); base != "" {
					t.inspectedSymbols[strings.ToLower(base)] = true
				}
			}
		}
		for _, key := range []string{"path", "path_hint"} {
			if hint := strings.TrimSpace(str(args[key])); hint != "" {
				t.inspectedPaths[hint] = true
			}
		}
	case "check_types":
		for _, p := range stringSliceArg(args["paths"]) {
			t.inspectedPaths[p] = true
		}
		if p := strings.TrimSpace(str(args["path"])); p != "" {
			t.inspectedPaths[p] = true
		}
	}
}

func (t *critiqueVerifyTracker) symbolInspected(sym string) bool {
	lower := strings.ToLower(strings.TrimSpace(sym))
	if lower == "" {
		return false
	}
	if t.inspectedSymbols[lower] {
		return true
	}
	base := strings.ToLower(symbolBaseName(sym))
	if len(base) < 3 {
		return false
	}
	for k := range t.inspectedSymbols {
		if k == base || containsIdentToken(k, base) {
			return true
		}
	}
	return false
}

func containsIdentToken(haystack, needle string) bool {
	if needle == "" || len(haystack) < len(needle) {
		return false
	}
	isWord := func(b byte) bool {
		return (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_'
	}
	off := 0
	for {
		idx := strings.Index(haystack[off:], needle)
		if idx < 0 {
			return false
		}
		pos := off + idx
		end := pos + len(needle)
		leftOK := pos == 0 || !isWord(haystack[pos-1])
		rightOK := end == len(haystack) || !isWord(haystack[end])
		if leftOK && rightOK {
			return true
		}
		off = pos + 1
		if off >= len(haystack) {
			return false
		}
	}
}

// unverifiedPrompt lists individual comments whose proposed grade contradicts
// or skips concrete built-in LSP targets, returning empty when every grade is
// adequately grounded. Narrowed to high-precision triggers so diff-local
// findings do not waste extra critique turns.
func (t *critiqueVerifyTracker) unverifiedPrompt(grades []critiqueGrade, overrides []grounding.OverrideDecision) string {
	if t == nil || len(grades) == 0 {
		return ""
	}
	byNum := make(map[int]critiqueGrade, len(grades))
	for _, g := range grades {
		if g.Number >= 0 && g.Number < len(t.findings) {
			byNum[g.Number] = g
		}
	}

	var issues []string
	for i, f := range t.findings {
		if i < len(overrides) && overrides[i].Kind != grounding.OverrideNone {
			continue
		}
		g, ok := byNum[i]
		if !ok {
			continue
		}
		ev := normalizeEvidence(g.Evidence)
		imp := normalizeImpact(g.Impact)
		ext := t.externalSymbols[i]
		num := i + 1

		var missingSyms []string
		for _, sym := range ext {
			if !t.symbolInspected(sym) {
				missingSyms = append(missingSyms, sym)
			}
		}

		// 1. False-rejection guard: grading unsupported with 0 lookups on a
		// finding citing an external/stdlib symbol without checking the file.
		if ev == "unsupported" && len(missingSyms) > 0 && !t.inspectedPaths[f.Path] {
			issues = append(issues, fmt.Sprintf("[%d] (%s:%d) was graded unsupported without verifying %s; call goto_definition/read_file before rejecting (do not reject stdlib semantics from assumption alone)",
				num, f.Path, f.Line, strings.Join(missingSyms, ", ")))
			continue
		}

		// 2. False-approval guard: approving a cross-file claim whose
		// repo-defined callee/symbol has never been inspected.
		if (ev == "proven" || ev == "plausible") && imp != "low" && len(t.repoCrossSymbols[i]) > 0 {
			var unread []string
			for _, cs := range t.repoCrossSymbols[i] {
				if !t.inspectedPaths[cs.targetDir] && !t.symbolInspected(cs.name) {
					unread = append(unread, fmt.Sprintf("%s (%s)", cs.name, cs.targetDir))
				}
			}
			if len(unread) > 0 {
				issues = append(issues, fmt.Sprintf("[%d] (%s:%d) was graded %s/%s without inspecting cross-file definition(s) %s; call goto_definition/read_file and cite verified_via before approving",
					num, f.Path, f.Line, ev, imp, strings.Join(unread, ", ")))
			}
		}
	}
	if len(issues) == 0 {
		return ""
	}
	return "Verification required before accepting submit_grades:\n- " + strings.Join(issues, "\n- ") +
		"\nBatch independent lookup calls now, then call submit_grades with verified_via citing the file:line or tool check you relied on."
}

// applyGroundingOverrides enforces narrow positive deterministic overrides
// backed by complete evidence while preserving Rule 10.
func applyGroundingOverrides(findings []Finding, grades []critiqueGrade, overrides []grounding.OverrideDecision) ([]critiqueGrade, int) {
	if len(overrides) == 0 || len(grades) == 0 {
		return grades, 0
	}
	out := make([]critiqueGrade, len(grades))
	copy(out, grades)
	applied := 0
	for i := range out {
		idx := out[i].Number
		if idx < 0 || idx >= len(overrides) || idx >= len(findings) {
			continue
		}
		dec := overrides[idx]
		switch dec.Kind {
		case grounding.OverrideFloorProven:
			if normalizeEvidence(out[i].Evidence) != "proven" || impactRank(out[i].Impact) < impactRank("medium") {
				out[i].Evidence = "proven"
				if impactRank(out[i].Impact) < impactRank("medium") {
					out[i].Impact = "medium"
				}
				if dec.Citation != "" && strings.TrimSpace(out[i].VerifiedVia) == "" {
					out[i].VerifiedVia = dec.Citation
				}
				if !strings.Contains(out[i].Reason, dec.Reason) {
					out[i].Reason = strings.TrimSpace(dec.Reason + "; " + out[i].Reason)
				}
				applied++
			}
		case grounding.OverrideRefute:
			if normalizeEvidence(out[i].Evidence) != "unsupported" {
				out[i].Evidence = "unsupported"
				out[i].Reason = dec.Reason
				if dec.Citation != "" {
					out[i].VerifiedVia = dec.Citation
				}
				applied++
			}
		}
	}
	return out, applied
}
