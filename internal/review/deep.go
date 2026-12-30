package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	llms "github.com/nocturnium/llm-go-sdk/v6"

	"github.com/nitpick-oss/nitpick/internal/bundle"
	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/diff"
	"github.com/nitpick-oss/nitpick/internal/grounding"
	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/prompt"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

// nitpick deep-review reads each batch with several agents at once. Each agent
// reads files and searches the repository while it decides what to file, then
// submits its findings, so a claim that depends on code outside the diff is
// checked before it is filed. One call over a whole large pull request does not
// work with a reasoning model: on the R12 smoke, DeepSeek V4.1 Flash thought past
// 131,072 tokens on 115,000-token prompts and answered nothing. Spread over loop
// turns, each call stays short enough for the reasoning to finish.

const (
	// deepToolBytes bounds what the lookups of one agent may return in total,
	// so an agent that reads freely cannot fill its own context.
	deepToolBytes = 180_000

	// deepSweepShardFiles and deepSweepSoloLines size the parallel microscope
	// shards: up to deepSweepMaxShards balanced production-file shards so
	// large diffs keep full-file coverage without flooding critique or
	// spiraling on solo test-file shards.
	deepSweepShardFiles = 2
	deepSweepSoloLines  = 120
	deepSweepMaxShards  = 6

	// deepSweepMaxTurns caps each microscope shard so it can inspect callees
	// and changed hunks without triggering multi-minute reasoning spirals.
	deepSweepMaxTurns = 6

	// compactSweepShardFiles, compactSweepMaxShards, compactSweepMaxTurns,
	// and compactForcedOffMaxTokens bound the parallel microscope wave and
	// reasoning-off forced submissions so every shard finishes cleanly without
	// reasoning spirals.
	compactSweepShardFiles    = 2
	compactSweepMaxShards     = 3
	compactSweepMaxTurns      = 5
	compactForcedOffMaxTokens = 8192

	// deepMaxConcurrency bounds simultaneous agent LLM calls per batch across
	// whole-PR telescope and per-file microscope agents.
	deepMaxConcurrency = 8

	// deepCallTimeout bounds one agent turn. A turn that submits findings
	// writes them all out, after a reasoning model has thought.
	deepCallTimeout = 4 * time.Minute

	submitFindings = "submit_findings"

	// deepTurnMaxTokens bounds a single agent turn when review.deep.max_tokens
	// is unset so a reasoning model cannot spend 30k-65k tokens spiraling on
	// one lookup turn.
	deepTurnMaxTokens = 16384

	// deepForcedTimeout bounds a forced submit_findings call after turns run out.
	deepForcedTimeout = 10 * time.Minute
)

// deepAgent is one reviewer in a deep review: a name for the logs and the
// system prompt it reviews under.
type deepAgent struct {
	name   string
	system string
}

// deepToolNote is appended to every agent's system prompt. It adds the means
// and the one instruction about using them, and leaves what counts as a finding
// to the prompt it extends.
func deepToolNote(maxTurns int, canSearch, canLSP bool) string {
	var tools, pronoun, lspHint string
	switch {
	case canSearch && canLSP:
		tools = "read_file(path, start_line, end_line), grep_repo(pattern, path_glob), list_files(path), goto_definition(symbol, path, line), find_references(symbol, path), and find_implementations(type_name, path)"
		pronoun = "them"
		lspHint = ": prefer goto_definition (returns file:line, signature, and implementation body in one call), find_references (AST-verified callers with arg counts), and find_implementations (subclasses/interface impls with missing methods) over raw grep_repo when tracing callees, callers, or interface contracts"
	case canSearch:
		tools = "read_file(path, start_line, end_line), grep_repo(pattern, path_glob), and list_files(path)"
		pronoun = "them"
	case canLSP:
		tools = "read_file(path, start_line, end_line) and goto_definition(symbol, path, line)"
		pronoun = "them"
	default:
		tools = "read_file(path, start_line, end_line)"
		pronoun = "it"
	}
	return fmt.Sprintf(`

## Looking things up

You can inspect the repository before you file anything:
%s. Use %s
to check a claim that depends on code outside the diff before you file it%s.
Batch multiple independent lookups in the same turn instead of issuing one call
per turn so you inspect every changed file without running out of turns, and skip
%s when the diff settles the question. You have at most %d turns; when they run
out you will be asked to file what you have. Finish by calling submit_findings
once with every finding you can defend, or with an empty list when there is none.
A finding written in prose is lost.`, tools, pronoun, lspHint, pronoun, maxTurns)
}

// deepAgents builds the configured agents over the review's system prompt.
// Under the default prompts the security agent extends that prompt instead of
// replacing it, so both agents file findings in the same shape. Under
// review.deep.prompts: mira each agent has its own prompt, built over the same
// layers.
func (e *Engine) deepAgents(client *llm.Client, system string, canSearch bool) ([]deepAgent, error) {
	deep := e.Config.Review.Deep
	agents := make([]deepAgent, 0, len(deep.Agents))
	for _, name := range deep.Agents {
		text, err := e.deepAgentPrompt(client, name, system)
		if err != nil {
			return nil, err
		}
		agents = append(agents, deepAgent{name: name, system: text + deepToolNote(deep.MaxTurns, canSearch, e.groundingConfig().IsEnabled())})
	}
	return agents, nil
}

// deepAgentPrompt is the system prompt one agent reviews under, before the
// tool note is appended.
func (e *Engine) deepAgentPrompt(client *llm.Client, agent, system string) (string, error) {
	security := agent == config.DeepAgentSecurity
	if e.Config.Review.Deep.Prompts == config.DeepPromptsMira {
		base, err := prompt.DeepMiraGeneral()
		persona := prompt.Persona(e.Config.Persona)
		if security {
			base, err = prompt.DeepMiraSecurity()
			// Keep voice and house style without pulling in the general
			// reviewer's scope (missing tests, maintainability), which
			// contradicts the security pass's own focus.
			persona = prompt.VoiceOnly(e.Config.Persona)
		}
		if err != nil {
			return "", err
		}
		return e.reviewPromptWith(client, base, persona)
	}
	if !security {
		return system, nil
	}
	focus, err := prompt.DeepSecurity()
	if err != nil {
		return "", err
	}
	return strings.TrimRight(system, "\n") + "\n\n" + focus, nil
}

// securitySkipSegments are directory segments whose files are test fixtures or
// test suites rather than production attack surface.
var securitySkipSegments = []string{
	"/tests/", "/test/", "/testsuite/", "/spec/", "/__tests__/", "/__fixtures__/", "/fixtures/",
}

// securitySkipSuffixes are file extensions and test suffixes excluded from the
// dedicated security pass so its attention stays on production code.
var securitySkipSuffixes = []string{
	"_test.go", "_test.py", "_spec.rb", "_spec.js", "_spec.ts",
	".test.js", ".test.jsx", ".test.ts", ".test.tsx",
	".spec.js", ".spec.jsx", ".spec.ts", ".spec.tsx",
	".md", ".rst", ".txt",
	".css", ".scss", ".less", ".sass",
	".lock",
}

// securityRelevantPath reports whether path can plausibly carry a production
// security defect. Stripping tests, docs, styles, lockfiles and locale files
// keeps the security agent's context and turn budget on executable code.
func securityRelevantPath(p string) bool {
	lower := strings.ToLower(strings.TrimPrefix(path.Clean(strings.ReplaceAll(p, "\\", "/")), "./"))
	wrapped := "/" + lower
	for _, seg := range securitySkipSegments {
		if strings.Contains(wrapped, seg) {
			return false
		}
	}
	for _, suffix := range securitySkipSuffixes {
		if strings.HasSuffix(lower, suffix) {
			return false
		}
	}
	base := path.Base(lower)
	if strings.HasPrefix(base, "test_") && strings.HasSuffix(base, ".py") {
		return false
	}
	if strings.HasPrefix(base, "changelog") || strings.HasPrefix(base, "license") {
		return false
	}
	switch base {
	case "package-lock.json", "yarn.lock", "pnpm-lock.yaml", "pipfile.lock", "poetry.lock", "go.sum", "go.work.sum", "cargo.lock":
		return false
	}
	if strings.Contains(wrapped, "/locales/") && (strings.HasSuffix(lower, ".yml") || strings.HasSuffix(lower, ".yaml") || strings.HasSuffix(lower, ".json")) {
		return false
	}
	return true
}

// securityRelevantBatch returns the subset of b's entries that carry security
// attack surface.
func securityRelevantBatch(b bundle.Batch) bundle.Batch {
	out := b
	out.Entries = make([]bundle.Entry, 0, len(b.Entries))
	for _, entry := range b.Entries {
		if entry.File != nil && securityRelevantPath(entry.File.Path) {
			out.Entries = append(out.Entries, entry)
		}
	}
	return out
}

// deepSecurityUserBody builds the user message for the security agent over only
// the security-relevant files in b. When every file is relevant, fullBody is
// reused verbatim; when none is relevant, ok is false and the security agent is
// skipped for the batch.
func (e *Engine) deepSecurityUserBody(prContext string, b bundle.Batch, trailing, fullBody string) (string, bool) {
	filtered := securityRelevantBatch(b)
	if len(filtered.Entries) == 0 {
		return "", false
	}
	if len(filtered.Entries) == len(b.Entries) {
		return fullBody, true
	}
	var body strings.Builder
	if prContext != "" {
		body.WriteString(prContext)
		body.WriteString("\n")
	}
	body.WriteString("Review the following changes.\n\n")
	rendered := bundle.RenderBatch(filtered)
	if e.Config.Review.FenceDiff {
		body.WriteString(fencedDiff(rendered))
	} else {
		body.WriteString(rendered)
	}
	body.WriteString(trailing)
	return body.String(), true
}

// deepOutcome says how a batch's deep review went, beyond its findings.
type deepOutcome struct {
	// reviewed is true when at least one agent produced a result. When it is
	// false the batch has no result yet and the ordinary single call runs.
	reviewed bool

	// degraded is true when the batch's result is not the whole deep review:
	// an agent failed, or no agent ran. A degraded result is reported and is
	// not saved for a resumed run, which would otherwise serve it back without
	// the agent that failed.
	degraded bool

	// fatal ends the batch without attempting a diff-only fallback when every
	// agent failed for a non-recoverable reason such as budget exhaustion.
	fatal error

	// board carries a completed swarm batch's coordination board so the caller
	// registers and caches it only when the attempt is adopted.
	board *swarmBoard
}

// deepNotes collects what went wrong in one deep review, so the report names it.
// Silence from a security agent that never answered is not silence from one
// that found nothing, and the two must not read alike.
type deepNotes struct {
	mu               sync.Mutex
	failures         map[string]string
	warnings         map[string]string
	fellBack         map[string]bool
	batchesRecorded  int
	maxAgentsSucceed int
}

func newDeepNotes() *deepNotes {
	return &deepNotes{
		failures: map[string]string{},
		warnings: map[string]string{},
		fellBack: map[string]bool{},
	}
}

// deepNotesKey carries one attempt's notes, so a batch that a second model or
// a split went on to review does not report the attempt it replaced.
type deepNotesKey struct{}

// notes returns the attempt's notes when ctx carries one, and the review's
// otherwise.
func (e *Engine) notes(ctx context.Context) *deepNotes {
	if n, ok := ctx.Value(deepNotesKey{}).(*deepNotes); ok {
		return n
	}
	return e.deepNotes
}

// add copies an attempt's notes into the review's.
func (n *deepNotes) add(attempt *deepNotes) {
	if n == nil || attempt == nil {
		return
	}
	attempt.mu.Lock()
	defer attempt.mu.Unlock()
	n.mu.Lock()
	defer n.mu.Unlock()
	for agent, reason := range attempt.failures {
		if _, ok := n.failures[agent]; !ok {
			n.failures[agent] = reason
		}
	}
	for agent, reason := range attempt.warnings {
		if _, ok := n.warnings[agent]; !ok {
			n.warnings[agent] = reason
		}
	}
	maps.Copy(n.fellBack, attempt.fellBack)
	n.batchesRecorded += attempt.batchesRecorded
	if attempt.maxAgentsSucceed > n.maxAgentsSucceed {
		n.maxAgentsSucceed = attempt.maxAgentsSucceed
	}
}

// recordBatchAgents records how many deep agents completed for one batch so
// multi-agent corroboration thresholds reflect actual execution rather than
// config alone.
func (n *deepNotes) recordBatchAgents(completed int) {
	if n == nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.batchesRecorded++
	if completed > n.maxAgentsSucceed {
		n.maxAgentsSucceed = completed
	}
}

// actualMultiAgent reports whether recorded batches ran multiple agents. ok is
// false when no batch has been recorded (for example in direct unit tests of
// selection).
func (n *deepNotes) actualMultiAgent() (multi, ok bool) {
	if n == nil {
		return false, false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.batchesRecorded == 0 {
		return false, false
	}
	return n.maxAgentsSucceed > 1, true
}

// agentFailed records that an agent did not finish a batch. The first reason
// seen for an agent is the one reported.
func (n *deepNotes) agentFailed(agent string, err error) {
	if n == nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if _, ok := n.failures[agent]; !ok {
		n.failures[agent] = errorKind(err)
	}
}

// agentWarning records a non-fatal failure on an auxiliary shard after the
// batch already received primary coverage.
func (n *deepNotes) agentWarning(agent string, err error) {
	if n == nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if _, ok := n.warnings[agent]; !ok {
		n.warnings[agent] = errorKind(err)
	}
}

// ranWithoutTools records that a batch was reviewed in one call without tools.
func (n *deepNotes) ranWithoutTools(why string) {
	if n == nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.fellBack[why] = true
}

// stages turns the notes into stage statuses, in a fixed order so a report does
// not change between runs of the same review.
func (n *deepNotes) stages() []StageStatus {
	if n == nil {
		return nil
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []StageStatus
	for _, agent := range slices.Sorted(maps.Keys(n.failures)) {
		out = append(out, StageStatus{Stage: "deep-review " + agent + " agent", Reason: n.failures[agent]})
	}
	for _, why := range slices.Sorted(maps.Keys(n.fellBack)) {
		out = append(out, StageStatus{Stage: "deep-review", Reason: why})
	}
	return out
}

func (n *deepNotes) stageWarnings() []StageStatus {
	if n == nil {
		return nil
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []StageStatus
	for _, agent := range slices.Sorted(maps.Keys(n.warnings)) {
		out = append(out, StageStatus{Stage: "deep-review " + agent + " agent", Reason: n.warnings[agent]})
	}
	return out
}

func isSweepJob(name string) bool {
	return name == "sweep" || strings.HasPrefix(name, "sweep-")
}

// deepJob is one agent invocation scheduled in deepReviewBatch's parallel wave.
type deepJob struct {
	name      string
	system    string
	userBody  string
	maxTurns  int
	reasoning config.ReasoningLevel
}

// deepReviewBatch reviews one batch with every configured whole-PR agent and,
// when CoverageSweep is enabled, parallel per-file microscope shards in one
// concurrent wave bounded by deepMaxConcurrency. One agent failing does not
// cost the batch the others' findings. A batch no agent could review, for want
// of a checkout to search or because every agent failed, is left to the
// ordinary single call. Either way the report says so.
func (e *Engine) deepReviewBatch(ctx context.Context, client *llm.Client, msgs []llms.Message, prContext string, b bundle.Batch, trailing, secBody string, hasSec bool, classes []string) (Result, deepOutcome) {
	tools := e.repositoryTools(vcs.Ref{})
	if !tools.canRead() {
		e.log().Warn("deep-review needs a git checkout to search; reviewing from the diff alone")
		e.notes(ctx).ranWithoutTools("no git checkout to search")
		return Result{}, deepOutcome{degraded: true}
	}
	if !tools.canSearch() {
		e.log().Info("no local git checkout for reviewed commit; agent reading files via provider without grep_repo")
	}
	at := slices.IndexFunc(msgs, func(m llms.Message) bool { return m.Role == llms.RoleSystem })
	if at < 0 {
		e.log().Warn("deep-review found no system prompt to extend; reviewing from the diff alone")
		e.notes(ctx).ranWithoutTools("no system prompt")
		return Result{}, deepOutcome{degraded: true}
	}
	agents, err := e.deepAgents(client, msgs[at].Content, tools.canSearch())
	if err != nil {
		e.log().Warn("deep-review agents could not be built; reviewing from the diff alone", "error", err)
		e.notes(ctx).ranWithoutTools("agents could not be built")
		return Result{}, deepOutcome{degraded: true}
	}
	// Under CompactDeep with CoverageSweep, partition multi-file batches across
	// compact sweep shards instead of duplicating the entire diff in a whole-PR
	// general pass, and skip sweep on tiny batches (<= compactSweepShardFiles)
	// that general already covers without attention dilution.
	compactPartition := e.CompactDeep && e.Config.Review.Deep.CoverageSweep && len(b.Entries) > compactSweepShardFiles
	runSweep := e.Config.Review.Deep.CoverageSweep && len(b.Entries) > 0 && (!e.CompactDeep || compactPartition)

	ge, closeGE := e.activeGrounding(tools)
	defer closeGE()
	impact := e.batchImpactBrief(ctx, ge, b)
	fullImpactText := grounding.FormatImpactBrief(impact, nil)

	userAt := slices.IndexFunc(msgs, func(m llms.Message) bool { return m.Role == llms.RoleUser })
	baseUser := ""
	if userAt >= 0 {
		baseUser = msgs[userAt].Content
	}

	jobs := make([]deepJob, 0, len(agents)+deepSweepMaxShards)
	for _, agent := range agents {
		if compactPartition && agent.name == config.DeepAgentGeneral {
			continue
		}
		if agent.name == config.DeepAgentSecurity && !hasSec {
			e.log().Info("skipping deep-review security agent for batch with no security-relevant files")
			continue
		}
		body := ""
		if agent.name == config.DeepAgentSecurity && secBody != "" {
			body = secBody
		} else if agent.name == config.DeepAgentGeneral && fullImpactText != "" && baseUser != "" {
			body = baseUser + fullImpactText
		}
		jobs = append(jobs, deepJob{
			name:     agent.name,
			system:   agent.system,
			userBody: body,
			maxTurns: e.Config.Review.Deep.MaxTurns,
		})
	}

	degraded := false
	if runSweep {
		sweepJobs, err := e.deepMicroscopeJobs(client, prContext, b, trailing, tools.canSearch(), impact)
		if err != nil {
			e.log().Warn("deep-review microscope prompt unavailable; running whole-PR agents only", "error", err)
			e.notes(ctx).agentFailed("sweep", err)
			degraded = true
			if compactPartition {
				for _, agent := range agents {
					if agent.name == config.DeepAgentGeneral {
						jobs = append(jobs, deepJob{
							name:     agent.name,
							system:   agent.system,
							maxTurns: e.Config.Review.Deep.MaxTurns,
						})
					}
				}
			}
		} else {
			jobs = append(jobs, sweepJobs...)
		}
	}
	if len(jobs) == 0 {
		// Only a security-only roster gets here. Skipping its agent saves a
		// call when another agent reads the batch; with none, the skip would
		// report a batch nobody read as a clean one.
		for _, agent := range agents {
			jobs = append(jobs, deepJob{name: agent.name, system: agent.system, maxTurns: e.Config.Review.Deep.MaxTurns})
		}
	}

	results := make([]Result, len(jobs))
	errs := make([]error, len(jobs))
	workers := deepMaxConcurrency
	if e.Config != nil && e.Config.Review.Concurrency > 0 && e.Config.Review.Concurrency < workers {
		workers = e.Config.Review.Concurrency
	}
	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup
	runJob := func(i int, job deepJob) {
		defer wg.Done()
		select {
		case sem <- struct{}{}:
			defer func() { <-sem }()
		case <-ctx.Done():
			errs[i] = ctx.Err()
			return
		}
		convo := slices.Clone(msgs)
		convo[at].Content = job.system
		if userAt >= 0 && job.userBody != "" {
			convo[userAt].Content = job.userBody
		}
		results[i], errs[i] = e.runDeepAgentWith(ctx, client, job.name, convo, classes, tools, ge, job.maxTurns, job.reasoning)
	}
	for i, job := range jobs {
		wg.Add(1)
		go runJob(i, job)
	}
	wg.Wait()

	var retryIdxs []int
	for i := range jobs {
		if shouldRetryAgentFailure(ctx, errs[i]) {
			e.log().Warn("a deep-review agent failed; retrying once before degrading", "agent", jobs[i].name, "error", errs[i])
			retryIdxs = append(retryIdxs, i)
		}
	}
	for _, i := range retryIdxs {
		wg.Add(1)
		go runJob(i, jobs[i])
	}
	wg.Wait()

	var merged Result
	var budgetErr error
	finished := 0
	generalSucceeded := false
	for i, job := range jobs {
		if job.name == config.DeepAgentGeneral && errs[i] == nil {
			generalSucceeded = true
			break
		}
	}
	for i, job := range jobs {
		if errs[i] != nil {
			if generalSucceeded && isSweepJob(job.name) {
				e.log().Warn("auxiliary deep-review sweep shard failed after general succeeded; recording non-fatal warning",
					"agent", job.name, "error", errs[i])
				e.notes(ctx).agentWarning(job.name, errs[i])
				continue
			}
			e.log().Warn("a deep-review agent failed; keeping the other agents' findings", "agent", job.name, "error", errs[i])
			e.notes(ctx).agentFailed(job.name, errs[i])
			if budgetErr == nil {
				if r, ok := llm.AsBudgetRefusal(errs[i]); ok {
					budgetErr = r
				} else if q, ok := llm.AsProviderBudgetError(errs[i]); ok {
					budgetErr = q
				}
			}
			degraded = true
			continue
		}
		finished++
		for j := range results[i].Findings {
			results[i].Findings[j].deepAgents = union(results[i].Findings[j].deepAgents, []string{job.name})
		}
		merged.Findings = append(merged.Findings, results[i].Findings...)
	}
	if finished == 0 {
		if budgetErr != nil {
			e.log().Error("every deep-review agent was refused for budget; skipping diff-only fallback", "agents", len(jobs), "error", budgetErr)
			return Result{}, deepOutcome{degraded: true, fatal: budgetErr}
		}
		e.log().Warn("every deep-review agent failed; reviewing the batch from the diff alone", "agents", len(jobs))
		e.notes(ctx).ranWithoutTools("every agent failed")
		return Result{}, deepOutcome{degraded: true}
	}
	e.notes(ctx).recordBatchAgents(finished)
	return merged, deepOutcome{reviewed: true, degraded: degraded}
}

// shouldRetryAgentFailure reports whether a failed deep/swarm agent or
// critique call should be retried once before marking the review degraded.
// Context cancellation and budget refusals are final and never retried.
func shouldRetryAgentFailure(ctx context.Context, err error) bool {
	if err == nil || ctx.Err() != nil {
		return false
	}
	if _, ok := llm.AsBudgetRefusal(err); ok {
		return false
	}
	if _, ok := llm.AsProviderBudgetError(err); ok {
		return false
	}
	return true
}

// entryChangedLines counts added and removed lines in e's diff hunks.
func entryChangedLines(e bundle.Entry) int {
	if e.File == nil {
		return 0
	}
	n := 0
	for _, h := range e.File.Hunks {
		for _, l := range h.Lines {
			if l.Kind == diff.LineAdded || l.Kind == diff.LineRemoved {
				n++
			}
		}
	}
	return n
}

// shardForMicroscope splits b into small focused shards for per-file audits:
// large files (>= soloLines changed lines) get solo shards, smaller files pair
// up to maxFiles per shard, and very large batches fall back to balanced
// shardBatch so total shards never exceed maxShards.
func shardForMicroscope(b bundle.Batch, maxFiles, soloLines, maxShards int) []bundle.Batch {
	n := len(b.Entries)
	if n == 0 {
		return nil
	}
	if maxFiles <= 0 {
		maxFiles = 1
	}
	var out []bundle.Batch
	var cur []bundle.Entry
	flush := func() {
		if len(cur) == 0 {
			return
		}
		sub := b
		sub.Entries = cur
		out = append(out, sub)
		cur = nil
	}
	for _, entry := range b.Entries {
		if soloLines > 0 && entryChangedLines(entry) >= soloLines {
			flush()
			sub := b
			sub.Entries = []bundle.Entry{entry}
			out = append(out, sub)
			continue
		}
		cur = append(cur, entry)
		if len(cur) >= maxFiles {
			flush()
		}
	}
	flush()
	if maxShards > 0 && len(out) > maxShards {
		per := (n + maxShards - 1) / maxShards
		return shardBatch(b, per)
	}
	return out
}

// shardBatch splits b into balanced shards of at most maxFiles entries so a
// large pull request does not suffer lost-in-the-middle attention dilution.
func shardBatch(b bundle.Batch, maxFiles int) []bundle.Batch {
	n := len(b.Entries)
	if maxFiles <= 0 || n <= maxFiles {
		return []bundle.Batch{b}
	}
	shardsCount := (n + maxFiles - 1) / maxFiles
	out := make([]bundle.Batch, 0, shardsCount)
	start := 0
	for i := range shardsCount {
		rem := n - start
		groups := shardsCount - i
		size := (rem + groups - 1) / groups
		sub := b
		sub.Entries = b.Entries[start : start+size]
		out = append(out, sub)
		start += size
	}
	return out
}

// deepMicroscopeJobs constructs parallel per-file audit jobs for b.
func (e *Engine) deepMicroscopeJobs(
	client *llm.Client,
	prContext string,
	b bundle.Batch,
	trailing string,
	canSearch bool,
	impact *grounding.ImpactBrief,
) ([]deepJob, error) {
	base, err := prompt.DeepSweep()
	if err != nil {
		return nil, err
	}
	sweepPrompt, err := e.reviewPromptWith(client, base, prompt.Persona(e.Config.Persona))
	if err != nil {
		return nil, err
	}
	maxSweepTurns := deepSweepMaxTurns
	if e.CompactDeep {
		maxSweepTurns = compactSweepMaxTurns
	}
	sweepTurns := min(e.Config.Review.Deep.MaxTurns, maxSweepTurns)
	sweepSystem := sweepPrompt + deepToolNote(sweepTurns, canSearch, e.groundingConfig().IsEnabled())
	var shards []bundle.Batch
	if e.CompactDeep {
		shards = shardForMicroscope(b, compactSweepShardFiles, 0, compactSweepMaxShards)
	} else {
		sweepBatch := sweepRelevantBatch(b)
		if len(sweepBatch.Entries) == 0 {
			sweepBatch = b
		}
		shards = shardForMicroscope(sweepBatch, deepSweepShardFiles, deepSweepSoloLines, deepSweepMaxShards)
	}
	allPaths := b.Paths()

	sweepReasoning := compactSweepReasoning(e.Config.Review.Deep.Reasoning)
	jobs := make([]deepJob, 0, len(shards))
	for i, shard := range shards {
		name := "sweep"
		if len(shards) > 1 {
			name = fmt.Sprintf("sweep-%d", i+1)
		}
		shardBody := e.deepSweepUserBody(prContext, shard, allPaths, trailing)
		if brief := grounding.FormatImpactBrief(impact, shard.Paths()); brief != "" {
			shardBody += brief
		}
		jobs = append(jobs, deepJob{
			name:      name,
			system:    sweepSystem,
			userBody:  shardBody,
			maxTurns:  sweepTurns,
			reasoning: sweepReasoning,
		})
	}
	return jobs, nil
}

// sweepRelevantBatch keeps source, style, config, and changed test files for
// dedicated microscope shards while dropping docs, lockfiles, and locale
// translation bundles.
func sweepRelevantBatch(b bundle.Batch) bundle.Batch {
	out := b
	out.Entries = make([]bundle.Entry, 0, len(b.Entries))
	for _, entry := range b.Entries {
		if entry.File != nil && !isSweepExcludedPath(entry.File.Path) {
			out.Entries = append(out.Entries, entry)
		}
	}
	return out
}

func isTestPath(p string) bool {
	lower := strings.ToLower(strings.TrimPrefix(path.Clean(strings.ReplaceAll(p, "\\", "/")), "./"))
	wrapped := "/" + lower
	for _, seg := range securitySkipSegments {
		if strings.Contains(wrapped, seg) {
			return true
		}
	}
	for _, suffix := range []string{
		"_test.go", "_test.py", "_spec.rb", "_spec.js", "_spec.ts",
		".test.js", ".test.jsx", ".test.ts", ".test.tsx",
		".spec.js", ".spec.jsx", ".spec.ts", ".spec.tsx",
	} {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	base := path.Base(lower)
	return strings.HasPrefix(base, "test_") && strings.HasSuffix(base, ".py")
}

func isSweepExcludedPath(p string) bool {
	lower := strings.ToLower(strings.TrimPrefix(path.Clean(strings.ReplaceAll(p, "\\", "/")), "./"))
	wrapped := "/" + lower
	if strings.Contains(wrapped, "/locales/") && (strings.HasSuffix(lower, ".yml") || strings.HasSuffix(lower, ".yaml") || strings.HasSuffix(lower, ".json")) {
		return true
	}
	for _, suffix := range []string{
		".md", ".rst", ".txt", ".lock",
	} {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	switch path.Base(lower) {
	case "package-lock.json", "yarn.lock", "pnpm-lock.yaml", "pipfile.lock", "poetry.lock", "go.sum", "go.work.sum", "cargo.lock":
		return true
	}
	return false
}

// compactSweepReasoning picks the reasoning effort for microscope shards:
// low when the configured level is higher, without ever upgrading an
// operator's explicit off or low setting.
func compactSweepReasoning(configured config.ReasoningLevel) config.ReasoningLevel {
	if configured == config.ReasoningOff || configured == config.ReasoningLow {
		return configured
	}
	return config.ReasoningLow
}

// deepSweepUserBody builds the user message for one per-file microscope shard,
// listing sibling changed files in the PR for cross-file lookup context and
// rendering only the shard's assigned diff(s).
func (e *Engine) deepSweepUserBody(prContext string, shard bundle.Batch, allPaths []string, trailing string) string {
	shardPaths := shard.Paths()
	inShard := make(map[string]bool, len(shardPaths))
	for _, p := range shardPaths {
		inShard[p] = true
	}

	var body strings.Builder
	if prContext != "" {
		body.WriteString(prContext)
		body.WriteString("\n")
	}
	if len(allPaths) > len(shardPaths) {
		fmt.Fprintf(&body, "This pull request touches %d files total. Your focused audit covers %d of them:\n", len(allPaths), len(shardPaths))
		for _, p := range shardPaths {
			fmt.Fprintf(&body, "- %s\n", defang(clip(oneLine(p), 300)))
		}
		body.WriteString("\nOther changed files in this pull request (use read_file/grep_repo if your assigned file interacts with them):\n")
		for _, p := range allPaths {
			if !inShard[p] {
				fmt.Fprintf(&body, "- %s\n", defang(clip(oneLine(p), 300)))
			}
		}
		body.WriteString("\n")
	}
	body.WriteString("Perform a thorough line-by-line audit of every changed hunk in the following file(s).\n\n")
	rendered := bundle.RenderBatch(shard)
	if e.Config.Review.FenceDiff {
		body.WriteString(fencedDiff(rendered))
	} else {
		body.WriteString(rendered)
	}
	body.WriteString(trailing)
	return body.String()
}

// agentRun is what one agent's loop reports beside its findings.
type agentRun struct {
	turns, lookups, bytes int
	forced                bool
	reasoningLow          int
	reasoningOff          int
	usage                 llms.Usage
}

func (r *agentRun) add(u llms.Usage) {
	r.usage.PromptTokens += u.PromptTokens
	r.usage.CompletionTokens += u.CompletionTokens
	r.usage.ReasoningTokens += u.ReasoningTokens
}

// publishableClasses narrows classes to those the configured nitpick level and
// slop switch will publish, so deep-review agents cannot file a proven
// defect under an unpublishable class (such as style at normal level) that
// FilterWith would silently discard after critique.
func publishableClasses(classes []string, level config.NitpickLevel, slop bool) []string {
	out := make([]string, 0, len(classes))
	for _, c := range classes {
		cls := config.Class(c)
		if cls == config.ClassSlop {
			if slop {
				out = append(out, c)
			}
			continue
		}
		if level.Publishes(cls) {
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		return classes
	}
	return out
}

// runDeepAgentWith runs one agent's tool loop over a batch.
//
// An agent that stops calling tools, runs out of turns, or whose later turn
// fails is asked to submit over the transcript it has, because what it read is
// in that transcript. Only a first turn that fails outright fails the agent.
func (e *Engine) runDeepAgentWith(ctx context.Context, client *llm.Client, name string, msgs []llms.Message, classes []string, tools *repoTools, ge *grounding.Verifier, maxTurns int, reasoning config.ReasoningLevel) (Result, error) {
	ctx = llm.WithCallRole(ctx, "deep_agent")
	allowed := publishableClasses(classes, e.Config.Persona.Nitpick, e.Config.Review.Slop)
	schema, err := findingsSchemaFor(allowed, e.Config.Review.MinSeverity)
	if err != nil {
		return Result{}, err
	}
	deep := e.Config.Review.Deep
	if maxTurns <= 0 {
		maxTurns = deep.MaxTurns
	}
	if reasoning == "" {
		reasoning = deep.Reasoning
	}
	temperature := e.deepAgentTemperature(client)
	canLSP := ge != nil && ge.Enabled() && tools.canRead()
	offered := llms.WithTools(deepToolsWithLSP(tools.canSearch(), canLSP, schema))
	opts := client.CallOptionsWith(&temperature, reasoning)
	turnMaxTokens := deep.MaxTokens
	if turnMaxTokens == 0 {
		turnMaxTokens = deepTurnMaxTokens
	}
	opts = append(opts, llms.WithMaxTokens(turnMaxTokens))
	opts = append(opts, offered, llms.WithToolChoiceAuto())
	submit := llms.WithToolChoiceTool(submitFindings)
	ladder := forcedSubmissionLadder(client, temperature, offered, submit, deep.MaxTokens)

	var run agentRun
	finish := func(r Result) (Result, error) {
		e.log().Info("deep-review agent finished", "agent", name, "turns", run.turns, "lookups", run.lookups,
			"forced", run.forced, "reasoning_low", run.reasoningLow, "reasoning_off", run.reasoningOff, "findings", len(r.Findings),
			"prompt_tokens", run.usage.PromptTokens, "completion_tokens", run.usage.CompletionTokens,
			"reasoning_tokens", run.usage.ReasoningTokens)
		return r, nil
	}
	started := time.Now()
	for run.turns < maxTurns {
		if run.turns > 0 && deep.Timeout > 0 && time.Since(started) >= deep.Timeout {
			e.log().Warn("a deep-review agent used its time budget; asking it to submit what it has",
				"agent", name, "budget", deep.Timeout, "turns", run.turns)
			break
		}
		run.turns++
		resp, err := e.generateDeep(ctx, client, msgs, opts, deepCallTimeout)
		if err != nil {
			if run.turns == 1 {
				return Result{}, err
			}
			e.log().Warn("a deep-review turn failed; asking the agent to submit what it has", "agent", name, "error", err)
			break
		}
		run.add(resp.Usage)
		if len(resp.ToolCalls) == 0 {
			if strings.TrimSpace(resp.Content) != "" {
				msgs = append(msgs, llms.Message{Role: llms.RoleAssistant, Content: resp.Content, Reasoning: resp.Reasoning})
			}
			break
		}
		submitted, filed, parseErr := submittedFindings(resp.ToolCalls)
		if filed {
			if parseErr != nil {
				e.log().Warn("one of an agent's submit calls did not parse; keeping the others", "agent", name, "error", parseErr)
			}
			return finish(submitted)
		}
		if resp.FinishReason == llms.FinishReasonLength && hasSubmitFindingsCall(resp.ToolCalls) {
			e.log().Warn("an agent's submission was cut off at the output cap; forcing reasoning-off submission",
				"agent", name, "turns", run.turns)
			break
		}
		msgs = append(msgs, llms.Message{Role: llms.RoleAssistant, Content: resp.Content, ToolCalls: resp.ToolCalls, Reasoning: resp.Reasoning})
		answers := lookupTurn(ctx, tools, resp.ToolCalls, len(resp.ToolCalls))
		for i, call := range resp.ToolCalls {
			fn, args, raw := "", map[string]any{}, ""
			if call.Function != nil {
				fn, raw = call.Function.Name, call.Function.Arguments
				_ = unmarshalToolJSON(raw, &args)
			}
			if fn == submitFindings {
				_, err := parseSubmission(raw)
				// A tool call needs an answer or the next request is invalid, and
				// the answer that lets the agent repair its submission is the
				// error. Failing here would cost the batch the whole agent over
				// one malformed call.
				e.log().Warn("an agent's findings did not parse; asking it to send them again", "agent", name, "error", err)
				msgs = append(msgs, llms.Message{Role: llms.RoleTool, ToolCallID: call.ID,
					Content: "The findings did not parse as JSON (" + err.Error() + "). Call " + submitFindings + " again with valid JSON."})
				continue
			}
			run.lookups++
			var result string
			var ok bool
			switch {
			case isGroundingTool(fn):
				result, ok = runGroundingTool(ctx, ge, fn, args)
			case i < len(answers):
				result, ok = answers[i], true
			default:
				result, ok = runLookup(ctx, tools, fn, args)
			}
			switch {
			case !ok:
				result = "unknown tool " + fn
			case run.bytes >= deepToolBytes:
				result = "the lookup budget is spent: call " + submitFindings + " now"
			}
			// What the model is shown is what counts against the budget.
			shown := bound(result)
			run.bytes += len(shown)
			if i == len(resp.ToolCalls)-1 {
				switch {
				case maxTurns >= 4 && run.turns == maxTurns-2:
					shown += "\n[Note: 2 turns remain before submission. Finish any remaining lookups and prepare to call " + submitFindings + ".]"
				case maxTurns >= 3 && run.turns == maxTurns-1:
					shown += "\n[Note: 1 turn remains. Finish scanning every remaining changed hunk and call " + submitFindings + " on your next turn with every concrete defect you found.]"
				}
			}
			msgs = append(msgs, llms.Message{Role: llms.RoleTool, ToolCallID: call.ID, Content: shown})
		}
	}

	run.forced = true
	r, err := e.forceSubmission(ctx, client, msgs, ladder, run.turns >= maxTurns, &run)
	if err != nil {
		return Result{}, err
	}
	return finish(r)
}

// generateDeep is generateBounded for a deep-review call. It adds the one thing
// the client's own retry layer does and a bare SDK call does not: when the model
// takes no temperature, the call is sent again without it. The client remembers
// the refusal, so later calls leave the temperature out from the start.
type deepCallSemKey struct{}

// withDeepCallSem bounds concurrent LLM calls made through generateDeep under
// ctx so peers interleaving over a shared board still obey review.concurrency.
func withDeepCallSem(ctx context.Context, sem chan struct{}) context.Context {
	if sem == nil {
		return ctx
	}
	return context.WithValue(ctx, deepCallSemKey{}, sem)
}

func (e *Engine) generateDeep(ctx context.Context, client *llm.Client, msgs []llms.Message, opts []llms.CallOption, timeout time.Duration) (*llms.Response, error) {
	if sem, ok := ctx.Value(deepCallSemKey{}).(chan struct{}); ok && sem != nil {
		select {
		case sem <- struct{}{}:
			defer func() { <-sem }()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if client.OmitsTemperature() {
		opts = llm.WithoutTemperature(opts)
	}
	resp, err := generateAdapting(ctx, client, msgs, opts, timeout)
	if client.RejectsTemperature(err, opts) {
		e.log().Warn("the model accepts no temperature; sending again without it", "model", client.String())
		resp, err = generateAdapting(ctx, client, msgs, llm.WithoutTemperature(opts), timeout)
		if err == nil {
			client.NoteNoTemperature()
		}
	}
	return resp, err
}

// deepTools are the lookups plus the one way to finish.
func deepTools(canSearch bool, schema json.RawMessage) []llms.Tool {
	return deepToolsWithLSP(canSearch, false, schema)
}

func deepToolsWithLSP(canSearch, canLSP bool, schema json.RawMessage) []llms.Tool {
	out := append(lookupTools(canSearch), lspNavigationTools(canLSP)...)
	return append(out, toolDef(submitFindings,
		"Finish. Submit every finding, or an empty list.", string(schema)))
}

// forcedSubmitPrompt asks for the findings over a transcript whose
// investigation is over.
const forcedSubmitPrompt = "Your investigation is over and no further lookups will be answered. " +
	"Using everything in this conversation, the diff and every file and search result you " +
	"fetched, call submit_findings now with all the findings you can defend. Do not drop a " +
	"finding only because you could not read one more file: if the evidence you have supports " +
	"it, file it with a confidence that reflects what is still uncertain."

// forcedRung is one step of the forced submission's ladder.
type forcedRung struct {
	opts     []llms.CallOption
	low, off bool
}

// hasSubmitFindingsCall reports whether any tool call in calls targets
// submit_findings.
func hasSubmitFindingsCall(calls []llms.ToolCall) bool {
	for _, call := range calls {
		if call.Function != nil && call.Function.Name == submitFindings {
			return true
		}
	}
	return false
}

// deepAgentTemperature keeps a model-specific temperature configured on a
// role, route, or ensemble entry while letting Models.Default's built-in 0.0
// yield to review.deep.temperature.
func (e *Engine) deepAgentTemperature(client *llm.Client) float64 {
	deep := e.Config.Review.Deep
	if client == nil || client.Spec.Temperature == nil {
		return deep.Temperature
	}
	if client.Spec.HasExplicitTemperature() {
		return *client.Spec.Temperature
	}
	if *client.Spec.Temperature != 0 && (e.Roles == nil || client != e.Roles.Review) {
		return *client.Spec.Temperature
	}
	return deep.Temperature
}

// forcedSubmissionLadder builds the reasoning-off calls for a forced
// submit_findings turn. Investigation turns already ran with reasoning enabled,
// so emitting findings without reasoning avoids length-limit stalls. A second
// escalated rung backs up the initial cap so large submissions that truncate at
// the configured cap can still file instead of failing on a single-rung ladder.
func forcedSubmissionLadder(client *llm.Client, temperature float64, offered, submit llms.CallOption, maxTokens int) []forcedRung {
	offCap := compactForcedOffMaxTokens
	if maxTokens > 0 {
		offCap = maxTokens
	}
	escalatedCap := max(offCap*2, deepTurnMaxTokens)
	return []forcedRung{
		{
			opts: append(client.CallOptionsWith(&temperature, config.ReasoningOff), offered, submit, llms.WithMaxTokens(offCap)),
			off:  true,
		},
		{
			opts: append(client.CallOptionsWith(&temperature, config.ReasoningOff), offered, submit, llms.WithMaxTokens(escalatedCap)),
			off:  true,
		},
	}
}

// forceSubmission makes the model call submit_findings over the transcript. A
// reply cut at the output cap, empty or mid-answer, steps down the ladder; a
// reply in prose gets one more request at the same step. The agent is given up
// only when the ladder runs out or the call itself fails.
func (e *Engine) forceSubmission(ctx context.Context, client *llm.Client, msgs []llms.Message, ladder []forcedRung, outOfTurns bool, run *agentRun) (Result, error) {
	ctx = llm.WithCallRole(ctx, "deep_forced_submission")
	text := forcedSubmitPrompt
	if outOfTurns {
		text = "You have used your turns. " + text
	}
	convo := append(slices.Clone(msgs), llms.Message{Role: llms.RoleUser, Content: text})
	last := errors.New("the forced submission never made a tool call")
	nudged := false
	retriedEmpty := false
	lastStep := -1
	for step := 0; step < len(ladder); {
		rung := ladder[step]
		if step != lastStep {
			lastStep = step
			if rung.low {
				run.reasoningLow++
			}
			if rung.off {
				run.reasoningOff++
			}
		}
		reqMsgs := convo
		if rung.off {
			reqMsgs = stripMessageReasoning(convo)
		}
		resp, err := e.generateDeep(ctx, client, reqMsgs, rung.opts, deepForcedTimeout)
		if err != nil {
			return Result{}, fmt.Errorf("forced submission: %w", err)
		}
		run.add(resp.Usage)
		var unparsed error
		if resp.FinishReason != llms.FinishReasonLength {
			submitted, filed, parseErr := submittedFindings(resp.ToolCalls)
			if filed {
				if parseErr != nil {
					e.log().Warn("one of the forced submit calls did not parse; keeping the others", "error", parseErr)
				}
				return submitted, nil
			}
			unparsed = parseErr
		}
		e.log().Warn("a forced submission made no usable tool call",
			"step", step+1, "finish", resp.FinishReason, "content_bytes", len(resp.Content), "unparsed", unparsed != nil)
		switch {
		case resp.FinishReason == llms.FinishReasonLength:
			last = errors.New("the forced submission ran out of output budget")
			step++
		case strings.EqualFold(string(resp.FinishReason), "error") || (len(resp.ToolCalls) == 0 && strings.TrimSpace(resp.Content) == ""):
			// An upstream stream abort (e.g. OpenRouter finish_reason="error"
			// with 0 bytes) is not prose. Step down the ladder to strip
			// reasoning, or retry the final rung once cleanly.
			last = fmt.Errorf("the forced submission returned an empty %s reply", resp.FinishReason)
			switch {
			case step+1 < len(ladder):
				step++
			case !retriedEmpty:
				retriedEmpty = true
			default:
				return Result{}, last
			}
		case !nudged:
			nudged = true
			if len(resp.ToolCalls) > 0 && unparsed == nil {
				// When forced tool_choice was downgraded to "auto", the model
				// may still issue a lookup or board tool call. Answer every
				// call with a tool message so the transcript stays valid for
				// OpenAI-compatible servers and ask only for submit_findings.
				last = errors.New("the forced submission called another tool instead of " + submitFindings)
				convo = append(convo, llms.Message{
					Role:      llms.RoleAssistant,
					Content:   resp.Content,
					ToolCalls: resp.ToolCalls,
					Reasoning: resp.Reasoning,
				})
				for _, call := range resp.ToolCalls {
					convo = append(convo, llms.Message{
						Role:       llms.RoleTool,
						ToolCallID: call.ID,
						Content:    "Investigation is over; no further lookups or board actions will be executed. Call " + submitFindings + " now with the findings you have.",
					})
				}
				continue
			}
			last = errors.New("the forced submission came back as prose")
			ask := "That was prose, not a tool call. Call " + submitFindings + " now with the findings you have."
			said := resp.Content
			if unparsed != nil {
				last = unparsed
				ask = "The findings did not parse as JSON (" + unparsed.Error() + "). Call " + submitFindings + " now with valid JSON."
				if strings.TrimSpace(said) == "" {
					said = "I called " + submitFindings + "."
				}
			}
			convo = append(convo,
				llms.Message{Role: llms.RoleAssistant, Content: said, Reasoning: resp.Reasoning},
				llms.Message{Role: llms.RoleUser, Content: ask})
		default:
			if unparsed != nil {
				return Result{}, unparsed
			}
			return Result{}, errors.New("the forced submission came back as prose")
		}
	}
	return Result{}, last
}

// stripMessageReasoning returns a shallow copy of msgs with assistant
// Reasoning traces cleared so a reasoning-off fallback call does not stay
// trapped in thinking mode on models that key off prior reasoning_content.
func stripMessageReasoning(msgs []llms.Message) []llms.Message {
	out := slices.Clone(msgs)
	for i := range out {
		out[i].Reasoning = nil
	}
	return out
}

// extractLeadingJSONObject recovers a complete top-level JSON object when a
// model appends a trailing stop or markup tag (such as <｜DSML｜...> or
// </tool_call>) after valid tool-call JSON. Arbitrary non-tag trailers are
// rejected so truncated or corrupted JSON still triggers repair.
func extractLeadingJSONObject(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "{") {
		return "", false
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	var obj json.RawMessage
	if err := dec.Decode(&obj); err != nil {
		return "", false
	}
	rest := strings.TrimSpace(trimmed[dec.InputOffset():])
	if rest == "" || strings.HasPrefix(rest, "<") || strings.HasPrefix(rest, "```") {
		return string(obj), true
	}
	return "", false
}

// unmarshalToolJSON decodes a tool-call JSON object, falling back to the
// leading JSON object when a model appends a trailing stop or markup tag.
func unmarshalToolJSON(raw string, dst any) error {
	err := json.Unmarshal([]byte(raw), dst)
	if err == nil {
		return nil
	}
	clean, ok := extractLeadingJSONObject(raw)
	if !ok {
		return err
	}
	return json.Unmarshal([]byte(clean), dst)
}

// submittedFindings merges every submit_findings call of one reply. A model
// that calls tools in parallel may file one finding per call, and the first
// call alone would drop the rest. It reports whether any call parsed, and the
// first parse failure.
func submittedFindings(calls []llms.ToolCall) (Result, bool, error) {
	var merged Result
	var firstErr error
	filed := false
	for _, call := range calls {
		if call.Function == nil || call.Function.Name != submitFindings {
			continue
		}
		r, err := parseSubmission(call.Function.Arguments)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		filed = true
		merged.Findings = append(merged.Findings, r.Findings...)
	}
	return merged, filed, firstErr
}

// parseSubmission reads the arguments of a submit_findings call, rejecting
// empty or wrong-key JSON objects so malformed tool calls trigger repair.
func parseSubmission(raw string) (Result, error) {
	var envelope map[string]json.RawMessage
	if err := unmarshalToolJSON(raw, &envelope); err != nil {
		return Result{}, fmt.Errorf("the submitted findings did not parse: %w", err)
	}
	if envelope == nil {
		return Result{}, errors.New("the submitted findings must be a JSON object")
	}
	if _, ok := envelope["findings"]; !ok {
		return Result{}, errors.New("the submitted findings object is missing the required \"findings\" field")
	}
	var r Result
	if err := unmarshalToolJSON(raw, &r); err != nil {
		return Result{}, fmt.Errorf("the submitted findings did not parse: %w", err)
	}
	return r, nil
}
