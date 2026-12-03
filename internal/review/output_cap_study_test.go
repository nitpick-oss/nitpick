package review

// This study asks whether an expert-validation answer from z-ai/glm-5.3-flash fits the output
// cap a review gives it, and whether a larger cap or a lower reasoning effort changes that. It
// makes real model calls and costs money, so it runs only when asked:
//
//	NITPICK_OUTPUT_CAP_STUDY=1 go test -count=1 -timeout 90m -run TestOutputCapStudy -v ./internal/review/
//
// NITPICK_OUTPUT_CAP_ROWS names a file that receives every attempt as JSON lines.
//
// It reads the production check path, so a prompt is the one a review sends, and counts each
// attempt the client made, not only the answer. What it cannot say: how often a real review
// reaches this path (it is one model on one provider's routing, on eight findings), or what
// another model does. See docs/findings.md for the result and the resolution it supports.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nitpick-oss/nitpick/internal/bundle"
	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/diff"
	"github.com/nitpick-oss/nitpick/internal/llm"
)

// capArm is one way of calling the model. Everything but the arm is held the same.
type capArm struct {
	name      string
	reasoning config.ReasoningLevel
	maxTokens int
}

// capAttempt is one request the client made while answering one check.
type capAttempt struct {
	Arm        string `json:"arm"`
	Prompt     string `json:"prompt"`
	Rep        int    `json:"rep"`
	Attempt    int    `json:"attempt"`
	Completion int    `json:"completion_tokens"`
	Reasoning  int    `json:"reasoning_tokens"`
	Millis     int64  `json:"millis"`
	Failed     bool   `json:"failed"`
}

// capCheck is how one check ended, across its attempts.
type capCheck struct {
	arm, prompt string
	rep         int
	answered    bool
	failure     string
	attempts    []capAttempt
}

// capStimulus is a finding put to the expert with the file it is about. The claims are the ones
// reviewers made on this repository's own pull requests, so they are the kind a review sees.
type capStimulus struct {
	name    string
	file    string
	finding Finding
}

func capStimuli() []capStimulus {
	return []capStimulus{
		{"nil-guard", "deploy/helm/nitpick-server/templates/database-secret.yaml", Finding{Path: "deploy/helm/nitpick-server/templates/database-secret.yaml", Line: 9, Severity: "warning", Class: "correctness", Title: "Unnilguarded field access on lookup result aborts fresh install", Rationale: "The rewrite evaluates $old.data without an `and $old` guard. On a fresh install lookup returns nil, and a field access on a nil interface aborts rendering with a nil pointer error, so helm install and helm template fail before anything is deployed."}},
		{"helper-invariant", "deploy/helm/nitpick-server/templates/database-secret.yaml", Finding{Path: "deploy/helm/nitpick-server/templates/database-secret.yaml", Line: 7, Severity: "info", Class: "design", Title: "Password-stability invariant depends on unshown helper behavior", Rationale: "The read-back that enforced the generated-once invariant lives in a helper not shown in this diff. If the helper does not read the cluster Secret back, every upgrade rotates the password while the kept data directory still holds the old one."}},
		{"checksum-scope", "deploy/helm/nitpick-server/templates/deployment.yaml", Finding{Path: "deploy/helm/nitpick-server/templates/deployment.yaml", Line: 42, Severity: "warning", Class: "design", Title: "Checksum annotation covers the whole Secret, not the password", Rationale: "The annotation hashes the rendered Secret, so a change to the root password restarts the server pods even though they never read it."}},
		{"claim-origin", "internal/review/render.go", Finding{Path: "internal/review/render.go", Line: 560, Severity: "warning", Class: "correctness", Title: "Reused flag misses notary-served answers, labeling them made in this run", Rationale: "With a usable notary the engine nils the progress cache and serves every model request from the notary ledger, a layer below analyzeBatch. A claim replayed from an earlier notary record carries Reused false and is reported as made in this run."}},
		{"discarded-snapshot", "internal/review/design_evidence_test.go", Finding{Path: "internal/review/design_evidence_test.go", Line: 143, Severity: "info", Class: "slop", Title: "Snapshot error discarded in reused-claim test", Rationale: "The snapshot result is discarded and the test continues with whatever prior state startProgress builds, so a failed snapshot sends the author to debug the Reused wiring instead of the snapshot."}},
		{"replay-label", "internal/review/design_evidence_test.go", Finding{Path: "internal/review/design_evidence_test.go", Line: 118, Severity: "info", Class: "design", Title: "Replayed-notary test omits negative label assertion", Rationale: "The replayed case asserts the summary contains the notary label but never asserts the plain made-in-this-run label is absent, unlike the fresh and stored cases, so a mutant that emits both passes."}},
		{"awk-anchors", ".github/workflows/ci.yml", Finding{Path: ".github/workflows/ci.yml", Line: 176, Severity: "warning", Class: "correctness", Title: "Checksum awk anchors match Helm-rendered Deployment indentation", Rationale: "In a standard Helm-rendered Deployment template sits at four spaces and the pod spec at six, so the two-space and four-space anchors never match, the variable stays zero, and the step fails on every run."}},
		{"incomplete-log", "cmd/nitpick/review.go", Finding{Path: "cmd/nitpick/review.go", Line: 690, Severity: "info", Class: "correctness", Title: "printIncomplete prints nothing for a review that failed only on practices evidence of the wrong kind", Rationale: "PipelineComplete is false when Practices.ExitCode is 2, and Problems may be empty for an evidence gap that is not a schema problem, so the log would stay silent."}},
	}
}

func TestOutputCapStudy(t *testing.T) {
	if os.Getenv("NITPICK_OUTPUT_CAP_STUDY") == "" {
		t.Skip("set NITPICK_OUTPUT_CAP_STUDY=1 to spend model calls on this study")
	}
	const (
		model       = "z-ai/glm-5.3-flash"
		reps        = 2
		concurrency = 4
		budget      = 3_000_000 // completion tokens (which include reasoning), checked before each check, so a soft ceiling
	)
	arms := []capArm{
		{"shipped (low, 16384)", config.ReasoningLow, 0},
		{"unset effort, 16384", "", 0},
		{"low, 32768", config.ReasoningLow, 32768},
		{"low, 65536", config.ReasoningLow, 65536},
	}
	stimuli := capStimuli()

	type job struct {
		arm  capArm
		stim capStimulus
		code string
		rep  int
	}
	var jobs []job
	// Interleaved: every arm sees each prompt before any arm sees the next, so a slow stretch of
	// upstream load lands on all four arms, not on one.
	for _, stim := range stimuli {
		raw, err := os.ReadFile("../../" + stim.file)
		if err != nil {
			t.Fatalf("read %s: %v", stim.file, err)
		}
		// The engine's own rendering of a file for a prompt. A real review also carries the diff
		// hunks, which this study has no diff to supply, so the file text is the whole of it.
		rendered := bundle.Render(bundle.Entry{File: &diff.File{Path: stim.file, Kind: diff.ChangeModified}, Content: string(raw)})
		for rep := 0; rep < reps; rep++ {
			for _, arm := range arms {
				jobs = append(jobs, job{arm: arm, stim: stim, code: rendered, rep: rep})
			}
		}
	}

	if n, err := strconv.Atoi(os.Getenv("NITPICK_OUTPUT_CAP_LIMIT")); err == nil && n > 0 && n < len(jobs) {
		jobs = jobs[:n] // a smoke run: the first n jobs, which cover every arm for the first prompt
	}
	spec := func(arm capArm) config.ModelSpec {
		return config.ModelSpec{Provider: "openrouter", Model: model, Reasoning: arm.reasoning, MaxTokens: arm.maxTokens, Timeout: 4 * time.Minute}
	}
	// Every arm is built here, on the test goroutine and before any call, so a spec that cannot
	// be built fails the study with nothing spent. The workers build again and cannot fail.
	for _, arm := range arms {
		if _, err := llm.Build(spec(arm)); err != nil {
			t.Fatalf("build %s: %v", arm.name, err)
		}
	}
	build := func(arm capArm) *llm.Client {
		client, err := llm.Build(spec(arm))
		if err != nil {
			panic(fmt.Sprintf("build %s after it built once: %v", arm.name, err))
		}
		return client
	}

	var spent atomic.Int64
	var broken atomic.Bool // set by the first check that recorded nothing, so the rest are skipped
	var mu sync.Mutex
	var checks []capCheck
	var rows *os.File
	var rowErr error // the first failure to write the record, reported once the run ends
	if path := os.Getenv("NITPICK_OUTPUT_CAP_ROWS"); path != "" {
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := f.Close(); err != nil {
				t.Errorf("close the attempt record: %v", err)
			}
		}()
		rows = f
	}

	work := make(chan job)
	var wg sync.WaitGroup
	for w := 0; w < concurrency; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range work {
				if spent.Load() > budget || broken.Load() {
					continue
				}
				// A client per check: check sets its own call role, so a role cannot say which check
				// an attempt belongs to, and a client's observers cannot be removed. WithCallObserver
				// is read only by the embedding path, so it records nothing for a chat request.
				client := build(j.arm)
				v := &Validator{Client: client, Policy: config.Validation{Enabled: true}, Concurrency: 1}
				var attempts []capAttempt
				var amu sync.Mutex
				client.ObserveCalls(func(r llm.CallRecord) {
					a := capAttempt{Arm: j.arm.name, Prompt: j.stim.name, Rep: j.rep, Millis: r.DurationMS, Failed: r.Failed}
					if r.Usage != nil {
						a.Completion, a.Reasoning = r.Usage.CompletionTokens, r.Usage.ReasoningTokens
					}
					spent.Add(int64(a.Completion))
					amu.Lock()
					a.Attempt = len(attempts) + 1
					attempts = append(attempts, a)
					amu.Unlock()
				})
				out := v.check(context.Background(), j.stim.finding, j.code)
				for _, a := range attempts {
					if !a.Failed && a.Completion == 0 {
						broken.Store(true)
					}
				}
				if len(attempts) == 0 {
					broken.Store(true)
				}
				c := capCheck{arm: j.arm.name, prompt: j.stim.name, rep: j.rep, answered: out.failure == "" && out.abstained == "", failure: out.failure, attempts: attempts}
				mu.Lock()
				checks = append(checks, c)
				if rows != nil {
					for _, a := range attempts {
						line, err := json.Marshal(a)
						if err == nil {
							_, err = fmt.Fprintf(rows, "%s\n", line)
						}
						if err != nil && rowErr == nil {
							rowErr = err
						}
					}
				}
				mu.Unlock()
			}
		}()
	}
	for _, j := range jobs {
		work <- j
	}
	close(work)
	wg.Wait()
	if rowErr != nil {
		t.Errorf("the attempt record is incomplete, so the table and the file disagree: %v", rowErr)
	}

	report(t, arms, checks, spent.Load(), budget)
}

func median(xs []int) int {
	if len(xs) == 0 {
		return 0
	}
	s := slices.Clone(xs)
	slices.Sort(s)
	if len(s)%2 == 0 {
		return (s[len(s)/2-1] + s[len(s)/2]) / 2
	}
	return s[len(s)/2]
}

func report(t *testing.T, arms []capArm, checks []capCheck, spent, budget int64) {
	t.Helper()
	// Rule 10: a table of zeros and a table of nothing ran are the same output. A check that made
	// no recorded attempt, or recorded none with tokens, means the instrument saw nothing.
	var silent, noTokens int
	for _, c := range checks {
		if len(c.attempts) == 0 {
			silent++
		}
		for _, a := range c.attempts {
			// A call that returned has tokens. A failed one may have none, and is the model's result.
			if !a.Failed && a.Completion == 0 {
				noTokens++
			}
		}
	}
	if silent > 0 || noTokens > 0 {
		t.Fatalf("the instrument is broken, not the model: %d of %d checks recorded no attempt and %d returned attempts recorded no tokens", silent, len(checks), noTokens)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\nOUTPUT CAP STUDY, %d checks, %d completion tokens spent (budget %d)\n", len(checks), spent, budget)
	fmt.Fprintf(&b, "%-24s %8s %9s %9s %7s %12s %12s %9s\n", "ARM", "ANSWERED", "FIRST-TRY", "RETRIED", "FAILED", "FIRST REASON", "FIRST MAXRSN", "MED SEC")
	for _, arm := range arms {
		var answered, first, retried, failed int
		var reasons []int
		var secs []int
		maxReason := 0
		ran := 0
		for _, c := range checks {
			if c.arm != arm.name {
				continue
			}
			ran++
			if len(c.attempts) > 0 {
				r := c.attempts[0].Reasoning
				reasons = append(reasons, r)
				maxReason = max(maxReason, r)
				secs = append(secs, int(c.attempts[0].Millis/1000))
			}
			switch {
			case c.answered && len(c.attempts) == 1:
				answered++
				first++
			case c.answered:
				answered++
				retried++
			default:
				failed++
			}
		}
		fmt.Fprintf(&b, "%-24s %5d/%-2d %6d/%-2d %6d/%-2d %4d/%-2d %12d %12d %9d\n", arm.name, answered, ran, first, ran, retried, ran, failed, ran, median(reasons), maxReason, median(secs))
	}
	fmt.Fprintf(&b, "\nFIRST REASON is the reasoning tokens of the first attempt, which counts against the cap. A first attempt\n")
	fmt.Fprintf(&b, "that ends at its cap with the answer unwritten shows as RETRIED or FAILED. What each arm can resolve:\n")
	for _, arm := range arms {
		ran := 0
		for _, c := range checks {
			if c.arm == arm.name {
				ran++
			}
		}
		if ran == 0 {
			fmt.Fprintf(&b, "%-24s ran no checks\n", arm.name)
			continue
		}
		fmt.Fprintf(&b, "%-24s %2d checks, so one moves a rate by %.0f points\n", arm.name, ran, 100/float64(ran))
	}
	t.Log(b.String())
}
