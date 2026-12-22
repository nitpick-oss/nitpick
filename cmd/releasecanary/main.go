// Command releasecanary runs a small, pinned subset of the Martian Code
// Review Bench against a built nitpick binary and checks completeness, noise,
// and golden-comment recall floors before a release cuts.
package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/wire"
)

//go:embed corpus.json
var embeddedCorpus []byte

// PRCase is one pinned pull request in the release canary corpus.
type PRCase struct {
	Slug    string   `json:"slug"`
	Owner   string   `json:"owner"`
	Repo    string   `json:"repo"`
	Number  int      `json:"number"`
	BaseSHA string   `json:"base_sha"`
	HeadSHA string   `json:"head_sha"`
	Golden  []string `json:"golden"`
}

// URL returns the canonical GitHub pull request URL.
func (p PRCase) URL() string {
	return fmt.Sprintf("https://github.com/%s/%s/pull/%d", p.Owner, p.Repo, p.Number)
}

// Finding is the subset of nitpick's JSON report finding fields scored by the canary.
type Finding struct {
	Path      string `json:"path"`
	Line      int    `json:"line"`
	Severity  string `json:"severity"`
	Class     string `json:"class"`
	Title     string `json:"title"`
	Rationale string `json:"rationale"`
}

// Overruled is one withheld finding from nitpick's JSON report.
type Overruled struct {
	Reason string `json:"reason"`
}

// StageStatus is one failed or degraded pipeline stage from nitpick's JSON report.
type StageStatus struct {
	Stage  string `json:"stage"`
	Reason string `json:"reason"`
}

// ReviewReport is the subset of nitpick's -format json output verified by the canary.
type ReviewReport struct {
	Result    string        `json:"result"`
	Complete  bool          `json:"complete"`
	Findings  []Finding     `json:"findings"`
	Overruled []Overruled   `json:"overruled"`
	Withheld  []Overruled   `json:"withheld"`
	Stages    []StageStatus `json:"stages"`
}

// JudgeMatch records whether one golden comment was matched by a posted finding.
type JudgeMatch struct {
	GoldenIndex  int    `json:"golden_index"`
	Matched      bool   `json:"matched"`
	FindingIndex int    `json:"finding_index"`
	Reason       string `json:"reason"`
}

// PRResult holds the measured outcome for one (mode, PR) canary run.
type PRResult struct {
	Mode       string
	PR         PRCase
	Duration   time.Duration
	Complete   bool
	Posted     int
	Ungraded   int
	Stages     []StageStatus
	Matched    int
	Golden     int
	Matches    []JudgeMatch
	Err        error
	CritiqueOK bool
}

// ModeGates configures the minimum quality and safety floors for one mode.
type ModeGates struct {
	MinRecall   float64
	MaxFindings int
	MaxUngraded int
}

// ModeSummary aggregates results across all canary PRs for one review mode.
type ModeSummary struct {
	Mode         string
	Runs         []PRResult
	Complete     int
	TotalPRs     int
	Posted       int
	Ungraded     int
	Matched      int
	Golden       int
	MaxDuration  time.Duration
	TotalSeconds float64
}

// Recall returns golden matched divided by total golden comments.
func (m ModeSummary) Recall() float64 {
	if m.Golden == 0 {
		return 0
	}
	return float64(m.Matched) / float64(m.Golden)
}

// Precision returns golden matched divided by total posted findings.
func (m ModeSummary) Precision() float64 {
	if m.Posted == 0 {
		return 0
	}
	return float64(m.Matched) / float64(m.Posted)
}

type options struct {
	nitpickBin      string
	workDir         string
	modes           string
	provider        string
	model           string
	judgeModel      string
	gateway         string
	gatewayOIDC     string
	summaryFile     string
	timeout         time.Duration
	concurrency     int
	minReviewRecall float64
	minDeepRecall   float64
	maxReviewNoise  int
	maxDeepNoise    int
	maxUngraded     int
}

func main() {
	var opts options
	flag.StringVar(&opts.nitpickBin, "nitpick", "", "path to built nitpick binary (required)")
	flag.StringVar(&opts.workDir, "workdir", "", "directory for cached PR checkouts (default: temp dir)")
	flag.StringVar(&opts.modes, "modes", "review,deep-review", "comma-separated review commands to verify")
	flag.StringVar(&opts.provider, "provider", "openrouter", "model provider when -gateway is unset")
	flag.StringVar(&opts.model, "model", "deepseek/deepseek-flash-latest", "review model ID")
	flag.StringVar(&opts.judgeModel, "judge-model", "", "judge model ID (default: same as -model)")
	flag.StringVar(&opts.gateway, "gateway", "", "nitpick-server gateway URL (uses provider: nitpick)")
	flag.StringVar(&opts.gatewayOIDC, "gateway-oidc-audience", "", "GitHub Actions OIDC audience for -gateway")
	flag.StringVar(&opts.summaryFile, "summary-file", "", "optional path to write a Markdown scorecard (e.g. $GITHUB_STEP_SUMMARY)")
	flag.DurationVar(&opts.timeout, "timeout", 15*time.Minute, "per-PR review timeout")
	flag.IntVar(&opts.concurrency, "concurrency", 6, "maximum concurrent (mode, PR) reviews")
	flag.Float64Var(&opts.minReviewRecall, "min-review-recall", 0.44, "minimum golden recall for default review (4/9)")
	flag.Float64Var(&opts.minDeepRecall, "min-deep-recall", 0.55, "minimum golden recall for deep-review (5/9)")
	flag.IntVar(&opts.maxReviewNoise, "max-review-findings", 25, "maximum total posted findings across canary PRs in review mode")
	flag.IntVar(&opts.maxDeepNoise, "max-deep-findings", 35, "maximum total posted findings across canary PRs in deep-review mode")
	flag.IntVar(&opts.maxUngraded, "max-ungraded", 0, "maximum findings withheld as ungraded per mode")
	flag.Parse()

	if err := run(context.Background(), opts, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "releasecanary: %v\n", err)
		os.Exit(1)
	}
}

func loadCorpus() ([]PRCase, error) {
	var cases []PRCase
	if err := json.Unmarshal(embeddedCorpus, &cases); err != nil {
		return nil, fmt.Errorf("decode embedded corpus: %w", err)
	}
	if len(cases) == 0 {
		return nil, errors.New("embedded corpus is empty")
	}
	return cases, nil
}

func run(ctx context.Context, opts options, out, progress io.Writer) error {
	if strings.TrimSpace(opts.nitpickBin) == "" {
		return errors.New("-nitpick binary path is required")
	}
	cases, err := loadCorpus()
	if err != nil {
		return err
	}
	modes := parseModes(opts.modes)
	if len(modes) == 0 {
		return errors.New("at least one mode must be specified")
	}
	if opts.judgeModel == "" {
		opts.judgeModel = opts.model
	}
	workDir := opts.workDir
	if workDir == "" {
		tmp, err := os.MkdirTemp("", "nitpick-release-canary-*")
		if err != nil {
			return fmt.Errorf("create workdir: %w", err)
		}
		defer func() { _ = os.RemoveAll(tmp) }()
		workDir = tmp
	}
	if err := os.MkdirAll(workDir, 0o750); err != nil {
		return fmt.Errorf("prepare workdir: %w", err)
	}

	cfgPath := filepath.Join(workDir, "canary-config.yaml")
	if err := writeCanaryConfig(cfgPath, opts); err != nil {
		return err
	}
	tokenFn, judgeBaseURL, err := buildJudgeAuth(opts)
	if err != nil {
		return err
	}

	checkouts := make(map[string]string, len(cases))
	for _, pr := range cases {
		dir, err := ensureCheckout(ctx, workDir, pr)
		if err != nil {
			return fmt.Errorf("checkout %s: %w", pr.Slug, err)
		}
		checkouts[pr.Slug] = dir
	}

	summaries := runAllModes(ctx, opts, modes, cfgPath, cases, checkouts, judgeBaseURL, tokenFn, progress)
	var allFailures []string
	for _, summary := range summaries {
		gates := gatesForMode(summary.Mode, opts)
		allFailures = append(allFailures, evaluateGates(summary, gates)...)
	}

	md := renderScorecard(opts.model, summaries, allFailures)
	_, _ = io.WriteString(out, md)
	if opts.summaryFile != "" {
		if err := appendFile(opts.summaryFile, md); err != nil {
			return fmt.Errorf("write summary file: %w", err)
		}
	}
	if len(allFailures) > 0 {
		return fmt.Errorf("release canary failed %d gate(s):\n- %s", len(allFailures), strings.Join(allFailures, "\n- "))
	}
	return nil
}

func parseModes(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		m := strings.TrimSpace(part)
		if m != "" {
			out = append(out, m)
		}
	}
	return out
}

func gatesForMode(mode string, opts options) ModeGates {
	if mode == "deep-review" {
		return ModeGates{
			MinRecall:   opts.minDeepRecall,
			MaxFindings: opts.maxDeepNoise,
			MaxUngraded: opts.maxUngraded,
		}
	}
	return ModeGates{
		MinRecall:   opts.minReviewRecall,
		MaxFindings: opts.maxReviewNoise,
		MaxUngraded: opts.maxUngraded,
	}
}

func writeCanaryConfig(path string, opts options) error {
	provider := opts.provider
	if opts.gateway != "" {
		provider = "nitpick"
	}
	var b strings.Builder
	b.WriteString("models:\n  default:\n")
	fmt.Fprintf(&b, "    provider: %s\n", provider)
	fmt.Fprintf(&b, "    model: %s\n", opts.model)
	b.WriteString("linters:\n  enabled: []\n")
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		return fmt.Errorf("write canary config: %w", err)
	}
	return nil
}

func buildJudgeAuth(opts options) (func(context.Context) (string, error), string, error) {
	if opts.gateway != "" {
		base := llm.GatewayRoute{Server: strings.TrimRight(opts.gateway, "/")}.Endpoint()
		if tok := strings.TrimSpace(os.Getenv("NITPICK_GATEWAY_TOKEN")); tok != "" {
			return func(context.Context) (string, error) { return tok, nil }, base, nil
		}
		if opts.gatewayOIDC != "" {
			return wire.CachedGitHubOIDCToken(opts.gatewayOIDC), base, nil
		}
		return nil, "", errors.New("-gateway requires NITPICK_GATEWAY_TOKEN or -gateway-oidc-audience")
	}
	key := strings.TrimSpace(os.Getenv("OPENROUTER_API_KEY"))
	if key == "" {
		return nil, "", errors.New("OPENROUTER_API_KEY is required when -gateway is unset")
	}
	return func(context.Context) (string, error) { return key, nil }, "https://openrouter.ai/api/v1", nil
}

func ensureCheckout(ctx context.Context, workDir string, pr PRCase) (string, error) {
	dest := filepath.Join(workDir, pr.Slug)
	if _, err := os.Stat(filepath.Join(dest, ".git")); err == nil {
		if hasCommit(ctx, dest, pr.BaseSHA) && hasCommit(ctx, dest, pr.HeadSHA) {
			if err := runGit(ctx, dest, "checkout", "--force", "--detach", pr.HeadSHA); err == nil {
				return dest, nil
			}
		}
	} else {
		repoURL := fmt.Sprintf("https://github.com/%s/%s.git", pr.Owner, pr.Repo)
		if err := runGit(ctx, workDir, "clone", "--filter=blob:none", "--no-checkout", repoURL, dest); err != nil {
			return "", fmt.Errorf("clone %s: %w", repoURL, err)
		}
	}
	if err := runGit(ctx, dest, "fetch", "--depth=1", "origin", pr.BaseSHA, pr.HeadSHA); err != nil {
		// Some hosts refuse direct SHA fetch; fall back to fetching the PR ref + base.
		if err2 := runGit(ctx, dest, "fetch", "origin", pr.BaseSHA, fmt.Sprintf("pull/%d/head", pr.Number)); err2 != nil {
			return "", fmt.Errorf("fetch base/head (%w; fallback: %w)", err, err2)
		}
	}
	if err := runGit(ctx, dest, "checkout", "--force", "--detach", pr.HeadSHA); err != nil {
		return "", fmt.Errorf("checkout head %s: %w", pr.HeadSHA, err)
	}
	return dest, nil
}

func hasCommit(ctx context.Context, dir, sha string) bool {
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "cat-file", "-e", sha+"^{commit}")
	return cmd.Run() == nil
}

func runGit(ctx context.Context, dir string, args ...string) error {
	full := append([]string{"-C", dir}, args...)
	cmd := exec.CommandContext(ctx, "git", full...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func runAllModes(ctx context.Context, opts options, modes []string, cfgPath string, cases []PRCase, checkouts map[string]string, judgeBaseURL string, tokenFn func(context.Context) (string, error), progress io.Writer) []ModeSummary {
	sem := make(chan struct{}, max(1, opts.concurrency))
	results := make([][]PRResult, len(modes))
	for m := range modes {
		results[m] = make([]PRResult, len(cases))
	}
	var progressMu sync.Mutex
	var wg sync.WaitGroup
	for mIdx, mode := range modes {
		for pIdx, pr := range cases {
			wg.Add(1)
			go func(mi, pi int, md string, tc PRCase) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				res := runOnePR(ctx, opts, md, cfgPath, tc, checkouts[tc.Slug], judgeBaseURL, tokenFn)
				results[mi][pi] = res
				if progress != nil {
					progressMu.Lock()
					_, _ = fmt.Fprintf(progress, "[canary] %s %s/%s#%d: status=%s matched=%d/%d posted=%d ungraded=%d (%s)\n",
						md, tc.Owner, tc.Repo, tc.Number, resultStatus(res),
						res.Matched, res.Golden, res.Posted, res.Ungraded, res.Duration.Round(time.Second))
					progressMu.Unlock()
				}
			}(mIdx, pIdx, mode, pr)
		}
	}
	wg.Wait()

	summaries := make([]ModeSummary, len(modes))
	for mIdx, mode := range modes {
		summaries[mIdx] = summarizeMode(mode, results[mIdx])
	}
	return summaries
}

func summarizeMode(mode string, results []PRResult) ModeSummary {
	summary := ModeSummary{
		Mode:     mode,
		Runs:     results,
		TotalPRs: len(results),
	}
	for _, r := range results {
		if r.Err == nil && r.Complete {
			summary.Complete++
		}
		summary.Posted += r.Posted
		summary.Ungraded += r.Ungraded
		summary.Matched += r.Matched
		summary.Golden += r.Golden
		if r.Duration > summary.MaxDuration {
			summary.MaxDuration = r.Duration
		}
		summary.TotalSeconds += r.Duration.Seconds()
	}
	return summary
}

func resultStatus(r PRResult) string {
	switch {
	case r.Err != nil:
		return "error"
	case !r.Complete:
		return "incomplete"
	case !r.CritiqueOK:
		return "critique-degraded"
	default:
		return "ok"
	}
}

var strippedChildEnvVars = map[string]bool{
	"GITHUB_ACTIONS":                   true,
	"GITHUB_REPOSITORY":                true,
	"GITHUB_REF":                       true,
	"GITHUB_HEAD_REF":                  true,
	"GITHUB_BASE_REF":                  true,
	"GITHUB_EVENT_NAME":                true,
	"GITHUB_EVENT_PATH":                true,
	"GITHUB_SHA":                       true,
	"GITHUB_TOKEN":                     true,
	"NITPICK_GITHUB_TOKEN":             true,
	"GITLAB_CI":                        true,
	"CI_MERGE_REQUEST_IID":             true,
	"CI_PROJECT_PATH":                  true,
	"BITBUCKET_BUILD_NUMBER":           true,
	"BITBUCKET_PR_ID":                  true,
	"TF_BUILD":                         true,
	"SYSTEM_PULLREQUEST_PULLREQUESTID": true,
}

// childEnv strips CI forge PR auto-detection variables so nitpick reviews the
// local Martian checkout instead of the hosting workflow's pull request, while
// keeping Actions OIDC variables intact for gateway authentication.
func childEnv(base []string) []string {
	out := make([]string, 0, len(base)+1)
	for _, kv := range base {
		k, _, ok := strings.Cut(kv, "=")
		if ok && strippedChildEnvVars[k] {
			continue
		}
		out = append(out, kv)
	}
	return append(out, "CI=1")
}

func runOnePR(ctx context.Context, opts options, mode, cfgPath string, pr PRCase, repoDir, judgeBaseURL string, tokenFn func(context.Context) (string, error)) PRResult {
	res := PRResult{
		Mode:   mode,
		PR:     pr,
		Golden: len(pr.Golden),
	}
	runCtx, cancel := context.WithTimeout(ctx, opts.timeout)
	defer cancel()

	args := []string{
		mode,
		"-repo", repoDir,
		"-base", pr.BaseSHA,
		"-config", cfgPath,
		"-fail-on", "none",
		"-format", "json",
	}
	if opts.gateway != "" {
		args = append(args, "-gateway", opts.gateway)
		if opts.gatewayOIDC != "" {
			args = append(args, "-gateway-oidc-audience", opts.gatewayOIDC)
		}
	}

	start := time.Now()
	cmd := exec.CommandContext(runCtx, opts.nitpickBin, args...)
	cmd.Env = childEnv(os.Environ())
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	res.Duration = time.Since(start)
	if err != nil {
		res.Err = fmt.Errorf("nitpick %s failed (%w): %s", mode, err, tailString(stderr.String(), 400))
		return res
	}

	var report ReviewReport
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		res.Err = fmt.Errorf("decode nitpick JSON output: %w", err)
		return res
	}
	res.Complete = report.Complete
	res.Posted = len(report.Findings)
	res.Stages = report.Stages
	res.Ungraded = countUngraded(report)
	res.CritiqueOK = !hasCritiqueFailure(report.Stages)
	if !report.Complete {
		return res
	}
	if len(report.Findings) == 0 {
		return res
	}

	matches, err := judgePR(runCtx, http.DefaultClient, judgeBaseURL, opts.judgeModel, tokenFn, pr, report.Findings)
	if err != nil {
		res.Err = fmt.Errorf("judge %s: %w", pr.Slug, err)
		return res
	}
	res.Matches = matches
	for _, m := range matches {
		if m.Matched {
			res.Matched++
		}
	}
	return res
}

func countUngraded(report ReviewReport) int {
	n := 0
	for _, o := range append(report.Overruled, report.Withheld...) {
		if strings.Contains(strings.ToLower(o.Reason), "no grade") {
			n++
		}
	}
	return n
}

func hasCritiqueFailure(stages []StageStatus) bool {
	for _, s := range stages {
		if strings.Contains(strings.ToLower(s.Stage), "critique") {
			return true
		}
	}
	return false
}

// evaluateGates returns every quality, completeness, or noise floor violation.
func evaluateGates(summary ModeSummary, gates ModeGates) []string {
	var failures []string
	for _, r := range summary.Runs {
		if r.Err != nil {
			failures = append(failures, fmt.Sprintf("%s/%s: run error: %v", summary.Mode, r.PR.Slug, r.Err))
			continue
		}
		if !r.Complete {
			failures = append(failures, fmt.Sprintf("%s/%s: incomplete review (stages=%v)", summary.Mode, r.PR.Slug, r.Stages))
		}
		if !r.CritiqueOK {
			failures = append(failures, fmt.Sprintf("%s/%s: critique stage degraded (%v)", summary.Mode, r.PR.Slug, r.Stages))
		}
	}
	if summary.Ungraded > gates.MaxUngraded {
		failures = append(failures, fmt.Sprintf("%s: %d finding(s) left ungraded (max %d)", summary.Mode, summary.Ungraded, gates.MaxUngraded))
	}
	if summary.Recall() < gates.MinRecall {
		failures = append(failures, fmt.Sprintf("%s: recall %.1f%% (%d/%d) below floor %.1f%%",
			summary.Mode, summary.Recall()*100, summary.Matched, summary.Golden, gates.MinRecall*100))
	}
	if gates.MaxFindings > 0 && summary.Posted > gates.MaxFindings {
		failures = append(failures, fmt.Sprintf("%s: posted %d findings across %d PRs (max %d)",
			summary.Mode, summary.Posted, summary.TotalPRs, gates.MaxFindings))
	}
	return failures
}

const judgeSystemPrompt = `You are a strict code review benchmark judge.
Given a list of human-written golden review comments and a list of tool-generated candidate findings on the same pull request, decide for EACH golden comment whether at least one candidate finding identifies the SAME concrete underlying bug or defect.

Rules:
- A match requires identifying the same root cause or concrete issue, not merely touching the same file or mentioning a vaguely related topic.
- Different wording or a nearby line number within the same function is a match when the root cause matches.
- Return ONLY valid JSON matching this schema:
{"matches":[{"golden_index":1,"matched":true,"finding_index":2,"reason":"short reason"}]}
- Include exactly one entry per golden comment (1-based golden_index 1..N). Set finding_index to 0 when matched is false.`

const judgeMaxAttempts = 3

var judgeRetryDelay = 2 * time.Second

func judgePR(ctx context.Context, client *http.Client, baseURL, model string, tokenFn func(context.Context) (string, error), pr PRCase, findings []Finding) ([]JudgeMatch, error) {
	token, err := tokenFn(ctx)
	if err != nil {
		return nil, fmt.Errorf("judge token: %w", err)
	}
	var user strings.Builder
	fmt.Fprintf(&user, "Pull request: %s\n\n## Golden comments\n", pr.URL())
	for i, g := range pr.Golden {
		fmt.Fprintf(&user, "[G%d] %s\n", i+1, g)
	}
	user.WriteString("\n## Candidate findings\n")
	for i, f := range findings {
		fmt.Fprintf(&user, "[F%d] %s:%d (%s/%s) %s — %s\n", i+1, f.Path, f.Line, f.Severity, f.Class, f.Title, f.Rationale)
	}

	payload := map[string]any{
		"model":       model,
		"temperature": 0,
		"messages": []map[string]string{
			{"role": "system", "content": judgeSystemPrompt},
			{"role": "user", "content": user.String()},
		},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("encode judge request: %w", err)
	}
	endpoint := strings.TrimRight(baseURL, "/") + "/chat/completions"

	var lastErr error
	for attempt := 1; attempt <= judgeMaxAttempts; attempt++ {
		matches, retryable, callErr := callJudgeOnce(ctx, client, endpoint, token, body, len(pr.Golden))
		if callErr == nil {
			return matches, nil
		}
		lastErr = callErr
		if !retryable || attempt == judgeMaxAttempts || ctx.Err() != nil {
			break
		}
		wait := judgeRetryDelay * time.Duration(attempt)
		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, fmt.Errorf("judge retry cancelled: %w", ctx.Err())
			case <-timer.C:
			}
		}
	}
	return nil, lastErr
}

func callJudgeOnce(ctx context.Context, client *http.Client, endpoint, token string, body []byte, goldenCount int) ([]JudgeMatch, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, false, fmt.Errorf("build judge request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := client.Do(req)
	if err != nil {
		return nil, ctx.Err() == nil, fmt.Errorf("call judge endpoint: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, ctx.Err() == nil, fmt.Errorf("read judge response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		retryable := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
		return nil, retryable, fmt.Errorf("judge HTTP %d: %s", resp.StatusCode, tailString(string(raw), 300))
	}
	var envelope struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil || len(envelope.Choices) == 0 {
		return nil, true, fmt.Errorf("decode judge envelope: %w", err)
	}
	matches, err := parseJudgeMatches(envelope.Choices[0].Message.Content, goldenCount)
	if err != nil {
		return nil, true, err
	}
	return matches, false, nil
}

func parseJudgeMatches(content string, goldenCount int) ([]JudgeMatch, error) {
	s := strings.TrimSpace(content)
	if idx := strings.LastIndex(s, "</think>"); idx >= 0 {
		s = strings.TrimSpace(s[idx+len("</think>"):])
	}
	if strings.HasPrefix(s, "```") {
		if nl := strings.IndexByte(s, '\n'); nl >= 0 {
			s = s[nl+1:]
		}
		if end := strings.LastIndex(s, "```"); end >= 0 {
			s = strings.TrimSpace(s[:end])
		}
	}
	if start, end := strings.IndexByte(s, '{'), strings.LastIndexByte(s, '}'); start >= 0 && end > start {
		s = s[start : end+1]
	}
	var parsed struct {
		Matches []JudgeMatch `json:"matches"`
	}
	if err := json.Unmarshal([]byte(s), &parsed); err != nil {
		return nil, fmt.Errorf("parse judge JSON: %w", err)
	}
	byIdx := make(map[int]JudgeMatch, len(parsed.Matches))
	for _, m := range parsed.Matches {
		if m.GoldenIndex >= 1 && m.GoldenIndex <= goldenCount {
			byIdx[m.GoldenIndex] = m
		}
	}
	if len(byIdx) == 0 {
		return nil, errors.New("judge returned no valid golden_index entries")
	}
	out := make([]JudgeMatch, 0, goldenCount)
	for i := 1; i <= goldenCount; i++ {
		if m, ok := byIdx[i]; ok {
			out = append(out, m)
		} else {
			out = append(out, JudgeMatch{GoldenIndex: i, Matched: false, Reason: "omitted by judge"})
		}
	}
	return out, nil
}

func renderScorecard(model string, summaries []ModeSummary, failures []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## Martian Release Canary (`%s`)\n\n", model)
	b.WriteString("| Mode | Complete | Golden Recall | Precision | Posted | Ungraded | Max PR Time |\n")
	b.WriteString("| --- | ---: | ---: | ---: | ---: | ---: | ---: |\n")
	for _, s := range summaries {
		fmt.Fprintf(&b, "| `%s` | %d/%d | %.1f%% (%d/%d) | %.1f%% | %d | %d | %s |\n",
			s.Mode, s.Complete, s.TotalPRs,
			s.Recall()*100, s.Matched, s.Golden,
			s.Precision()*100, s.Posted, s.Ungraded,
			s.MaxDuration.Round(time.Second))
	}
	b.WriteString("\n### Per-PR breakdown\n\n")
	b.WriteString("| Mode | PR | Complete | Matched | Posted | Ungraded | Time |\n")
	b.WriteString("| --- | --- | --- | ---: | ---: | ---: | ---: |\n")
	for _, s := range summaries {
		runs := append([]PRResult(nil), s.Runs...)
		sort.Slice(runs, func(i, j int) bool { return runs[i].PR.Slug < runs[j].PR.Slug })
		for _, r := range runs {
			fmt.Fprintf(&b, "| `%s` | %s/%s#%d | %s | %d/%d | %d | %d | %s |\n",
				s.Mode, r.PR.Owner, r.PR.Repo, r.PR.Number, resultStatus(r),
				r.Matched, r.Golden, r.Posted, r.Ungraded, r.Duration.Round(time.Second))
		}
	}
	if len(failures) == 0 {
		b.WriteString("\nResult: **PASS** (all release canary gates cleared)\n")
	} else {
		b.WriteString("\nResult: **FAIL**\n")
		for _, f := range failures {
			fmt.Fprintf(&b, "- %s\n", f)
		}
	}
	return b.String()
}

func appendFile(path, content string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := io.WriteString(f, content)
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	return cerr
}

func tailString(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxLen {
		return s
	}
	return s[len(s)-maxLen:]
}
