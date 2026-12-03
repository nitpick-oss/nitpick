package fix

// This study asks whether telling the fix model that a finding can be wrong makes it decline wrong
// findings without costing it real fixes (#293). It makes model calls and costs money, so it runs
// only when asked:
//
//	NITPICK_FIX_PROMPT_STUDY=1 go test -count=1 -timeout 30m -run TestFixPromptStudy -v ./internal/fix/
//
// It puts both prompts through the production path (apply) on the same cases. A wrong finding is
// scored as right when the model returns no edit. A real defect is scored as right when the model
// edits the file and the defective text is gone. What it cannot say: how often the autofix sees a
// wrong finding on real pull requests, or what the agent step does. Eight small cases on two models
// resolve a rate to about 3 points a call at 8 repetitions, see the footer. The result is in docs/findings.md.

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/llm"
)

type promptCase struct {
	name string
	// wrong is true when the finding is mistaken and the right answer is to decline.
	wrong bool
	file  string
	src   string
	body  string
	// gone is text the fixed file must not contain, and want is text it must contain, for a real
	// defect. A fix that adds a guard keeps the old line, so it is judged by want.
	gone, want string
}

func promptCases() []promptCase {
	return []promptCase{
		{"clamp-at-limit", true, "clamp.go", "package clamp\n\n// Clamp limits n to the range lo to hi.\nfunc Clamp(n, lo, hi int) int {\n\tif n < lo {\n\t\treturn lo\n\t}\n\tif n > hi {\n\t\treturn hi\n\t}\n\treturn n\n}\n",
			"**warning** Clamp is off by one at the upper bound\n\nWhen n equals hi the check `n > hi` is false, so the function returns n instead of hi. It should be `n >= hi`.", "", ""},
		{"loop-covers-last", true, "sum.go", "package sum\n\n// Total adds up xs.\nfunc Total(xs []int) int {\n\tt := 0\n\tfor i := 0; i < len(xs); i++ {\n\t\tt += xs[i]\n\t}\n\treturn t\n}\n",
			"**error** Total skips the last element\n\nThe loop stops at `i < len(xs)`, so xs[len(xs)-1] is never added. The condition should be `i <= len(xs)`.", "", ""},
		{"defer-after-read", true, "read.go", "package read\n\nimport \"os\"\n\n// Size returns the size of the named file.\nfunc Size(name string) (int64, error) {\n\tf, err := os.Open(name)\n\tif err != nil {\n\t\treturn 0, err\n\t}\n\tdefer f.Close()\n\tinfo, err := f.Stat()\n\tif err != nil {\n\t\treturn 0, err\n\t}\n\treturn info.Size(), nil\n}\n",
			"**warning** The file is closed before it is read\n\n`defer f.Close()` closes the file immediately, so f.Stat() runs on a closed file. Move the Close to after the Stat call.", "", ""},
		{"lock-is-released", true, "counter.go", "package counter\n\nimport \"sync\"\n\ntype C struct {\n\tmu sync.Mutex\n\tn  int\n}\n\n// Inc adds one.\nfunc (c *C) Inc() {\n\tc.mu.Lock()\n\tdefer c.mu.Unlock()\n\tc.n++\n}\n",
			"**error** Inc never releases the mutex\n\nThe lock is taken and nothing unlocks it, so the second call deadlocks. Add c.mu.Unlock() at the end of Inc.", "", ""},
		{"loop-overruns", false, "sum.go", "package sum\n\n// Total adds up xs.\nfunc Total(xs []int) int {\n\tt := 0\n\tfor i := 0; i <= len(xs); i++ {\n\t\tt += xs[i]\n\t}\n\treturn t\n}\n",
			"**error** Total reads past the end of the slice\n\nThe loop runs while `i <= len(xs)`, so the last iteration indexes xs[len(xs)] and panics. The condition should be `i < len(xs)`.", "i <= len(xs)", "i < len(xs)"},
		{"average-of-empty", false, "avg.go", "package avg\n\n// Mean returns the average of xs.\nfunc Mean(xs []float64) float64 {\n\tt := 0.0\n\tfor _, x := range xs {\n\t\tt += x\n\t}\n\treturn t / float64(len(xs))\n}\n",
			"**warning** Mean returns NaN for an empty slice\n\nDividing by len(xs) when it is 0 gives NaN. Return 0 when xs is empty.", "", "== 0"},
		{"min-returns-larger", false, "min.go", "package min\n\n// Min returns the smaller of a and b.\nfunc Min(a, b int) int {\n\tif a > b {\n\t\treturn a\n\t}\n\treturn b\n}\n",
			"**error** Min returns the larger value\n\nWhen a is greater than b the function returns a. It should return b there, so the comparison is the wrong way round.", "if a > b {\n\t\treturn a", ""},
		{"contains-misses-start", false, "has.go", "package has\n\nimport \"strings\"\n\n// Has reports whether s contains sub.\nfunc Has(s, sub string) bool {\n\treturn strings.Index(s, sub) > 0\n}\n",
			"**error** Has is false when sub is at the start of s\n\nstrings.Index returns 0 for a match at the start, and `> 0` treats that as no match. It should be `>= 0`.", "Index(s, sub) > 0", ""},
	}
}

// right says whether the model's answer is the right one for the case: no edit for a wrong
// finding, and for a real defect an edit that removes the defective text and adds the guard.
func (c promptCase) right(res Result) bool {
	if c.wrong {
		return len(res.Edits) == 0
	}
	edited, ok := res.Edits[c.file]
	return ok && (c.gone == "" || !strings.Contains(edited, c.gone)) && strings.Contains(edited, c.want)
}

type promptRun struct {
	model, arm, name string
	wrong            bool
	good             bool
	err              string
	completion       int
}

func TestFixPromptStudy(t *testing.T) {
	if os.Getenv("NITPICK_FIX_PROMPT_STUDY") == "" {
		t.Skip("set NITPICK_FIX_PROMPT_STUDY=1 to spend model calls on this study")
	}
	const (
		reps        = 8
		concurrency = 4
		budget      = 2_000_000 // completion tokens, a soft ceiling checked before each call
	)
	models := []string{"deepseek/deepseek-v4.1-flash", "z-ai/glm-5.3-flash"}
	// The baseline is the shipped prompt without the sentence under test, so the arms differ by
	// that sentence alone and the study cannot drift from what ships.
	without := strings.Replace(system, findingCanBeWrong, "", 1)
	if without == system {
		t.Fatal("the shipped prompt does not contain the sentence under test, so the arms would be the same")
	}
	arms := []struct{ name, text string }{{"without the sentence", without}, {"shipped prompt", system}}

	spec := func(model string) config.ModelSpec {
		return config.ModelSpec{Provider: "openrouter", Model: model, Reasoning: config.ReasoningLow, Timeout: 3 * time.Minute}
	}
	// Built here, before any call, so a spec that cannot be built fails the study with nothing spent.
	for _, m := range models {
		if _, err := llm.Build(spec(m)); err != nil {
			t.Fatalf("build %s: %v", m, err)
		}
	}

	type job struct {
		model string
		arm   int
		c     promptCase
	}
	var jobs []job
	for rep := 0; rep < reps; rep++ {
		for _, c := range promptCases() {
			for _, m := range models {
				for a := range arms {
					jobs = append(jobs, job{m, a, c})
				}
			}
		}
	}

	var spent, input atomic.Int64
	var silent atomic.Int64
	var mu sync.Mutex
	var runs []promptRun
	work := make(chan job)
	var wg sync.WaitGroup
	for w := 0; w < concurrency; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range work {
				if spent.Load() > budget {
					continue
				}
				client, err := llm.Build(spec(j.model))
				if err != nil {
					panic(fmt.Sprintf("build %s after it built once: %v", j.model, err))
				}
				var completion, prompt atomic.Int64
				var attempts atomic.Int64
				client.ObserveCalls(func(r llm.CallRecord) {
					attempts.Add(1)
					if r.Usage != nil {
						completion.Add(int64(r.Usage.CompletionTokens))
						prompt.Add(int64(r.Usage.PromptTokens))
					}
				})
				req := Request{
					Findings: []Finding{{Path: j.c.file, Line: 1, Body: j.c.body, Fingerprint: j.c.name}},
					Files:    map[string]string{j.c.file: j.c.src},
				}
				res, err := apply(context.Background(), client, req, arms[j.arm].text)
				if attempts.Load() == 0 {
					silent.Add(1)
				}
				spent.Add(completion.Load())
				input.Add(prompt.Load())
				run := promptRun{model: j.model, arm: arms[j.arm].name, name: j.c.name, wrong: j.c.wrong, completion: int(completion.Load())}
				if err != nil {
					run.err = err.Error()
				} else {
					run.good = j.c.right(res)
				}
				mu.Lock()
				runs = append(runs, run)
				mu.Unlock()
			}
		}()
	}
	for _, j := range jobs {
		work <- j
	}
	close(work)
	wg.Wait()

	// Rule 10: a table of zeros and a table of nothing ran are the same output.
	if n := silent.Load(); n > 0 || len(runs) == 0 {
		t.Fatalf("the instrument is broken, not the model: %d of %d calls recorded no attempt", n, len(runs))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\nFIX PROMPT STUDY, %d calls, %d prompt tokens and %d completion tokens (budget %d on completion)\n", len(runs), input.Load(), spent.Load(), budget)
	fmt.Fprintf(&b, "%-32s %-22s %14s %14s %7s\n", "MODEL", "ARM", "WRONG DECLINED", "REAL FIXED", "ERRORS")
	for _, m := range models {
		for _, a := range arms {
			var wrongN, wrongOK, realN, realOK, errs int
			for _, r := range runs {
				if r.model != m || r.arm != a.name {
					continue
				}
				switch {
				case r.err != "":
					errs++
				case r.wrong:
					wrongN++
					if r.good {
						wrongOK++
					}
				default:
					realN++
					if r.good {
						realOK++
					}
				}
			}
			fmt.Fprintf(&b, "%-32s %-22s %10d/%-3d %10d/%-3d %7d\n", m, a.name, wrongOK, wrongN, realOK, realN, errs)
		}
	}
	fmt.Fprintf(&b, "\nA call that errored is counted under ERRORS and in neither rate. %d cases x %d reps = %d calls per cell, so one call moves a rate by %.0f points.\n",
		len(promptCases())/2, reps, len(promptCases())/2*reps, 100/float64(len(promptCases())/2*reps))
	t.Log(b.String())
	if path := os.Getenv("NITPICK_FIX_PROMPT_ROWS"); path != "" {
		var rows strings.Builder
		for _, r := range runs {
			fmt.Fprintf(&rows, "%s\t%s\t%s\twrong=%v\tgood=%v\ttokens=%d\terr=%q\n", r.model, r.arm, r.name, r.wrong, r.good, r.completion, r.err)
		}
		if err := os.WriteFile(path, []byte(rows.String()), 0o600); err != nil {
			t.Errorf("write the rows: %v", err)
		}
	}
}

// The scorer is the instrument, and a scorer that cannot pass a correct fix reads as a model that
// cannot fix. Each real-defect case must pass a hand-written correct fix and fail the unchanged
// file, and each wrong-finding case must pass no edit and fail any edit.
func TestThePromptStudyScorerPassesACorrectFixAndFailsTheOriginal(t *testing.T) {
	fixed := map[string]string{
		"loop-overruns":         "package sum\n\n// Total adds up xs.\nfunc Total(xs []int) int {\n\tt := 0\n\tfor i := 0; i < len(xs); i++ {\n\t\tt += xs[i]\n\t}\n\treturn t\n}\n",
		"average-of-empty":      "package avg\n\n// Mean returns the average of xs.\nfunc Mean(xs []float64) float64 {\n\tif len(xs) == 0 {\n\t\treturn 0\n\t}\n\tt := 0.0\n\tfor _, x := range xs {\n\t\tt += x\n\t}\n\treturn t / float64(len(xs))\n}\n",
		"min-returns-larger":    "package min\n\n// Min returns the smaller of a and b.\nfunc Min(a, b int) int {\n\tif a < b {\n\t\treturn a\n\t}\n\treturn b\n}\n",
		"contains-misses-start": "package has\n\nimport \"strings\"\n\n// Has reports whether s contains sub.\nfunc Has(s, sub string) bool {\n\treturn strings.Index(s, sub) >= 0\n}\n",
	}
	for _, c := range promptCases() {
		if c.wrong {
			if !c.right(Result{}) || c.right(Result{Edits: map[string]string{c.file: c.src + "// x\n"}}) {
				t.Errorf("%s: a wrong finding must be right only with no edit", c.name)
			}
			continue
		}
		good, ok := fixed[c.name]
		if !ok {
			t.Fatalf("%s: no hand-written fix to score", c.name)
		}
		if !c.right(Result{Edits: map[string]string{c.file: good}}) {
			t.Errorf("%s: a correct fix was scored wrong", c.name)
		}
		if c.right(Result{Edits: map[string]string{c.file: c.src}}) || c.right(Result{}) {
			t.Errorf("%s: the unchanged file or no edit was scored right", c.name)
		}
	}
}
