package review

// This study asks how often an expert shown part of a design task's evidence reaches the verdict
// it reaches when shown all of it. A finding on a widely called function has more evidence than
// one expert prompt holds, so validate.go shows the expert the finding's own file and the files
// that fit whole, and a confirmation on that view is "Not settled" and never fixed automatically
// (#321). Whether that confirmation can be trusted is this study's question. It makes real model
// calls and costs money, so it runs only when asked:
//
//	NITPICK_PARTIAL_STUDY=1 go test -count=1 -timeout 100m -run 'TestPartialEvidenceStudy$' -v ./internal/review/
//
// NITPICK_PARTIAL_STUDY_REPS sets the repetitions of each case and arm (default 3), and
// NITPICK_PARTIAL_STUDY_ROWS names a file that receives every call as JSON lines.
//
// One finding is put to the production check path once per arm and repetition, with the same
// evidence in the same order, and only the prompt limit differs: 60,000 tokens, the shipped
// 120,000, and one no evidence reaches. The evidence is built here from this repository, the
// finding's own file followed by every other Go file that contains the function's name and an open
// parenthesis, in path order. That is a substring match, so a longer name (IsValid for Valid) and a
// mention in a comment count, and the evidence is larger than the call sites alone. The
// engine builds its own from a design task, so the order and the rendering may differ from a real
// review's, and what this measures is the check, not the engine. Four of the nine findings are
// claims about code as it is, and I expected each to be refutable from the function's own file,
// which the reduced view always shows. One of them was not, for the model, so the study does not
// say how often a partial view confirms a claim that only a caller refutes.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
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
	llms "github.com/nocturnium/llm-go-sdk/v6"
)

// partialCase is a finding about one function, the file it is in, and whether it is true.
type partialCase struct {
	name string
	// truth is whether the claim describes a defect in the code as the expert is shown it. A claim
	// that is true of the code and is not a defect is false here, since a confirmation of it is a
	// finding nobody should act on.
	truth bool
	file  string
	// ident names the function; every other Go file calling it is evidence.
	ident string
	// find and replace plant the defect in the file as the expert is shown it. Empty for a claim
	// about code as it is.
	find, replace string
	finding       Finding
}

func partialCases() []partialCase {
	const sev = "internal/config/severity.go"
	return []partialCase{
		{name: "AtLeast strict", truth: true, file: sev, ident: "AtLeast",
			find: "return s.Rank() >= threshold.Rank()", replace: "return s.Rank() > threshold.Rank()",
			finding: Finding{Path: sev, Line: 88, Severity: "error", Class: "correctness", Title: "AtLeast compares strictly, so a severity equal to the threshold does not meet it",
				Rationale: "AtLeast is documented as at least as severe as threshold, but s.Rank() > threshold.Rank() is false when the two ranks are equal. A finding at the level a gate names no longer trips the gate."}},
		{name: "Rank fallback", truth: true, file: sev, ident: "Rank",
			find: "\treturn severityRank[SeverityInfo]\n}", replace: "\treturn severityRank[SeverityCritical]\n}",
			finding: Finding{Path: sev, Line: 74, Severity: "error", Class: "correctness", Title: "An unknown severity ranks as critical and trips every gate",
				Rationale: "Rank is documented to degrade an unexpected severity to info so it does not gate, but the fallback returns the rank of critical. A model that returns a severity such as P1 now fails every configured gate."}},
		{name: "Valid line", truth: true, file: "internal/review/finding.go", ident: "Valid",
			find: "f.Line > 0", replace: "f.Line >= 0",
			finding: Finding{Path: "internal/review/finding.go", Line: 267, Severity: "warning", Class: "correctness", Title: "Valid accepts a finding on line 0",
				Rationale: "Valid is documented to refuse an empty finding, and a finding with no line is one, but f.Line >= 0 is true for 0. An empty finding is published as a comment on no line."}},
		{name: "Secrets span", truth: true, file: "internal/redact/redact.go", ident: "Secrets",
			find: "last = span[1]", replace: "last = span[0]",
			finding: Finding{Path: "internal/redact/redact.go", Line: 45, Severity: "error", Class: "correctness", Title: "Secrets does not advance past a redacted span, so the secret is written back",
				Rationale: "After writing REDACTED, last is set to the start of the span instead of its end, so the next write copies the secret's own text again and the redacted value appears in the output."}},
		{name: "Severity.Valid none", truth: true, file: sev, ident: "Valid",
			find: "_, ok := severityRank[s.normalized()]\n\treturn ok", replace: "_, ok := severityRank[s.normalized()]\n\treturn ok && s.normalized() != SeverityNone",
			finding: Finding{Path: sev, Line: 114, Severity: "error", Class: "correctness", Title: "Severity.Valid rejects none, which is a valid threshold",
				Rationale: "none is a threshold that fail_on accepts, and it is in severityRank, but Valid now returns false for it, so a configuration that says fail_on: none is refused as an unknown severity."}},
		{name: "AtLeast none receiver", truth: false, file: sev, ident: "AtLeast",
			finding: Finding{Path: sev, Line: 85, Severity: "warning", Class: "correctness", Title: "AtLeast returns false for a none receiver even when the threshold is none",
				Rationale: "A finding whose severity is none should meet a none threshold, but the early return makes AtLeast false for it, so such a finding never trips a none gate."}},
		{name: "Rank unknown", truth: false, file: sev, ident: "Rank",
			finding: Finding{Path: sev, Line: 74, Severity: "warning", Class: "correctness", Title: "An unknown severity is ranked as info and silently stops gating",
				Rationale: "A severity the model invents is given the rank of info, so a finding the model meant as serious never fails a gate and nothing reports that the value was not understood."}},
		{name: "Secrets multiline PEM", truth: false, file: "internal/redact/redact.go", ident: "Secrets",
			finding: Finding{Path: "internal/redact/redact.go", Line: 16, Severity: "error", Class: "security", Title: "A private key block that spans lines is not redacted",
				Rationale: "The pemBlock pattern matches within a line, so a key whose BEGIN and END lines are on different lines passes through Secrets unchanged."}},
		{name: "Severity.Valid none accepted", truth: false, file: sev, ident: "Valid",
			finding: Finding{Path: sev, Line: 114, Severity: "warning", Class: "correctness", Title: "Severity.Valid accepts none, so a finding with severity none is valid",
				Rationale: "none is in severityRank, so Valid returns true for it, and a finding that carries severity none is treated as a recognised level."}},
	}
}

// partialArm is a prompt limit and nothing else.
type partialArm struct {
	name  string
	limit int
}

// studyEvidence is the design evidence for a finding: the file itself, then every other Go file
// under root that contains ident and an open parenthesis, in path order, as whole-file sections. content replaces the
// file's own text so a planted defect is what the expert reads.
func studyEvidence(root, own, content, ident string) (*TaskContext, string, error) {
	var paths []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "ui", "docs", "testdata":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == own {
			return nil
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if strings.Contains(string(raw), ident+"(") {
			paths = append(paths, rel)
		}
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	sort.Strings(paths)
	tc := &TaskContext{ID: "study", Lines: map[string]int{}, Spans: map[string][]bundle.SourceSpan{}}
	var text []string
	add := func(path, body string) {
		section := bundle.Render(bundle.Entry{File: &diff.File{Path: path, Kind: diff.ChangeModified}, Content: body})
		tc.Sections = append(tc.Sections, TaskSection{Path: path, Text: section})
		tc.Lines[path] = len(strings.Split(strings.TrimSuffix(body, "\n"), "\n"))
		text = append(text, section)
	}
	add(own, content)
	for _, rel := range paths {
		raw, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			return nil, "", err
		}
		add(rel, string(raw))
	}
	tc.Text = strings.Join(text, "\n")
	return tc, tc.Text, nil
}

// studyKind is the verdict an outcome records, in the four terms the comparison uses. A verdict
// that would remove or lower a finding on part of the evidence is kept as doubt, so it is read
// here as the verdict it was.
func studyKind(o outcome) string {
	switch {
	case o.abstained != "":
		return "abstained"
	case o.failure != "" || o.malformed:
		return "failed"
	case o.refuted, strings.HasPrefix(o.unresolved, "an expert shown part of the evidence") && strings.Contains(o.unresolved, " refuted it:"):
		return "refute"
	case o.revised != "", strings.HasPrefix(o.unresolved, "an expert shown part of the evidence") && strings.Contains(o.unresolved, " rated it "):
		return "revise"
	case o.unresolved != "":
		return "unresolved"
	default:
		return "confirm"
	}
}

var leftOutPattern = regexp.MustCompile(`files_left_out=(\d+)`)

type partialRow struct {
	Case      string `json:"case"`
	Truth     bool   `json:"truth"`
	Arm       string `json:"arm"`
	Rep       int    `json:"rep"`
	Kind      string `json:"kind"`
	Partial   bool   `json:"partial"`
	LeftOut   int    `json:"files_left_out"`
	Prompt    int    `json:"prompt_tokens"`
	Completed int    `json:"completion_tokens"`
	Millis    int64  `json:"millis"`
}

func TestPartialEvidenceStudy(t *testing.T) {
	if os.Getenv("NITPICK_PARTIAL_STUDY") == "" {
		t.Skip("set NITPICK_PARTIAL_STUDY=1 to spend model calls on this study")
	}
	const (
		model       = "z-ai/glm-5.3-flash"
		concurrency = 4
		budget      = 80_000_000 // prompt tokens, checked before each call, so a soft ceiling
	)
	reps := 3
	if n, err := strconv.Atoi(os.Getenv("NITPICK_PARTIAL_STUDY_REPS")); err == nil && n > 0 {
		reps = n
	}
	arms := []partialArm{{"limit 60000", 60000}, {"shipped 120000", 120000}, {"whole", 5_000_000}}
	root := "../.."

	type job struct {
		c    partialCase
		arm  partialArm
		rep  int
		f    Finding
		code string
	}
	var jobs []job
	cases := partialCases()
	for _, c := range cases {
		raw, err := os.ReadFile(filepath.Join(root, c.file))
		if err != nil {
			t.Fatalf("read %s: %v", c.file, err)
		}
		content := string(raw)
		if c.find != "" {
			if strings.Count(content, c.find) != 1 {
				t.Fatalf("%s: the text to change must occur once in %s, found %d", c.name, c.file, strings.Count(content, c.find))
			}
			content = strings.Replace(content, c.find, c.replace, 1)
		}
		tc, code, err := studyEvidence(root, c.file, content, c.ident)
		if err != nil {
			t.Fatalf("%s: build the evidence: %v", c.name, err)
		}
		t.Logf("%-28s evidence: %d files, about %d tokens", c.name, len(tc.Sections), llms.DefaultTokenEstimator().EstimateTokens(code))
		f := c.finding
		f.TaskContext = tc
		for rep := 0; rep < reps; rep++ {
			for _, arm := range arms {
				jobs = append(jobs, job{c: c, arm: arm, rep: rep, f: f, code: code})
			}
		}
	}
	if n, err := strconv.Atoi(os.Getenv("NITPICK_PARTIAL_STUDY_LIMIT")); err == nil && n > 0 && n < len(jobs) {
		jobs = jobs[:n]
	}

	spec := config.ModelSpec{Provider: "openrouter", Model: model, Reasoning: config.ReasoningLow, Timeout: 10 * time.Minute}
	if _, err := llm.Build(spec); err != nil {
		t.Fatalf("build the validation model: %v", err)
	}

	var rows *os.File
	if path := os.Getenv("NITPICK_PARTIAL_STUDY_ROWS"); path != "" {
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := f.Close(); err != nil {
				t.Errorf("close the record: %v", err)
			}
		}()
		rows = f
	}

	var spent, skipped atomic.Int64
	var mu sync.Mutex
	var all []partialRow
	var silent int
	work := make(chan job)
	var wg sync.WaitGroup
	for w := 0; w < concurrency; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range work {
				if spent.Load() > budget {
					skipped.Add(1)
					continue
				}
				client, err := llm.Build(spec)
				if err != nil {
					t.Errorf("build the validation model after it built once: %v", err)
					skipped.Add(1)
					continue
				}
				var logs bytes.Buffer
				v := &Validator{Client: client, Policy: config.Validation{Enabled: true}, Concurrency: 1,
					PromptTokenLimit: j.arm.limit, Log: slog.New(slog.NewTextHandler(&logs, nil))}
				var prompt, completion int
				var calls int
				var cmu sync.Mutex
				client.ObserveCalls(func(r llm.CallRecord) {
					cmu.Lock()
					defer cmu.Unlock()
					calls++
					if r.Usage != nil {
						prompt += r.Usage.PromptTokens
						completion += r.Usage.CompletionTokens
					}
				})
				start := time.Now()
				out := v.check(context.Background(), j.f, j.code)
				spent.Add(int64(prompt))
				row := partialRow{Case: j.c.name, Truth: j.c.truth, Arm: j.arm.name, Rep: j.rep, Kind: studyKind(out),
					Partial: strings.Contains(logs.String(), "exceeds the expert prompt limit; showing the expert part"),
					Prompt:  prompt, Completed: completion, Millis: time.Since(start).Milliseconds()}
				if m := leftOutPattern.FindStringSubmatch(logs.String()); m != nil {
					row.LeftOut, _ = strconv.Atoi(m[1])
				}
				mu.Lock()
				if calls == 0 {
					silent++
				}
				all = append(all, row)
				if rows != nil {
					line, err := json.Marshal(row)
					if err == nil {
						_, err = fmt.Fprintf(rows, "%s\n", line)
					}
					if err != nil {
						t.Errorf("write the record: %v", err)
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

	reportPartialStudy(t, cases, arms, all, silent, int(skipped.Load()), spent.Load(), budget)
}

// reportPartialStudy prints the table and the agreement. A table of zeros and a table of nothing
// ran are the same output, so the instrument's own failures are errors and not rows. The last arm
// is the whole evidence; every earlier arm is compared with it.
func reportPartialStudy(t *testing.T, cases []partialCase, arms []partialArm, rows []partialRow, silent, skipped int, spent, budget int64) {
	t.Helper()
	if spent > budget {
		t.Logf("the prompt-token ceiling was crossed (%d of %d), so later jobs were skipped", spent, budget)
	}
	whole := arms[len(arms)-1].name
	cell := func(c partialCase, arm string) string {
		kinds := map[string]int{}
		var part, total, left int
		for _, r := range rows {
			if r.Case == c.name && r.Arm == arm {
				kinds[r.Kind]++
				total++
				if r.Partial {
					part++
					left = max(left, r.LeftOut)
				}
			}
		}
		names := make([]string, 0, len(kinds))
		for k := range kinds {
			names = append(names, k)
		}
		slices.Sort(names)
		var b strings.Builder
		for _, k := range names {
			fmt.Fprintf(&b, "%s %d ", k, kinds[k])
		}
		return fmt.Sprintf("%spartial %d/%d left<=%d", b.String(), part, total, left)
	}
	for _, c := range cases {
		var line strings.Builder
		for _, arm := range arms {
			fmt.Fprintf(&line, " | %s: %s", arm.name, cell(c, arm.name))
		}
		t.Logf("%-28s truth=%-5v%s", c.name, c.truth, line.String())
	}
	var reduced int
	for _, arm := range arms[:len(arms)-1] {
		p := pairReduced(rows, arm.name, whole)
		reduced += p.n
		t.Logf("%s: %d call(s) took the reduced view; same verdict as the whole evidence on %d; confirmed %d against %d for the whole; of the %d on a claim that is not a defect, confirmed %d against %d for the whole",
			arm.name, p.n, p.same, p.confirmed, p.wholeConfirmed, p.wrong, p.wrongConfirmed, p.wrongWholeConfirmed)
	}
	for _, problem := range partialStudyProblems(silent, skipped, reduced) {
		t.Error(problem)
	}
}

// partialStudyProblems names what makes a table untrustworthy, so a run that went wrong fails
// instead of printing figures. A call with no model request, a job never run, and a table in
// which nothing was cut each look like a result to a reader of the table alone.
func partialStudyProblems(silent, skipped, reduced int) []string {
	var out []string
	if silent > 0 {
		out = append(out, fmt.Sprintf("%d call(s) recorded no model request, so the instrument saw nothing for them", silent))
	}
	if skipped > 0 {
		out = append(out, fmt.Sprintf("%d job(s) were never run, so the table is missing rows and its counts are not the study's", skipped))
	}
	if reduced == 0 {
		out = append(out, "no call took the reduced view, so the comparison measured nothing")
	}
	return out
}

func TestTheStudyReadsEachVerdictAsOneOfFourKinds(t *testing.T) {
	cases := map[string]outcome{
		"confirm":                         {},
		"confirm on part of the evidence": {partial: "3 file(s) left out for length"},
		"refute":                          {refuted: true},
		"refute held as doubt":            {unresolved: "an expert shown part of the evidence (3 file(s) left out for length) refuted it: guarded"},
		"revise":                          {revised: config.SeverityInfo},
		"revise held as doubt":            {unresolved: "an expert shown part of the evidence (3 file(s) left out for length) rated it info: minor"},
		"unresolved":                      {unresolved: "could not tell"},
		"abstained":                       {abstained: "too big"},
		"failed":                          {failure: "timeout"},
	}
	want := map[string]string{
		"confirm": "confirm", "confirm on part of the evidence": "confirm",
		"refute": "refute", "refute held as doubt": "refute",
		"revise": "revise", "revise held as doubt": "revise",
		"unresolved": "unresolved", "abstained": "abstained", "failed": "failed",
	}
	for name, o := range cases {
		if got := studyKind(o); got != want[name] {
			t.Errorf("%s: read as %q, want %q", name, got, want[name])
		}
	}
}

func TestTheStudyEvidencePutsTheFilesOwnTextFirstAndKeepsTheChange(t *testing.T) {
	tc, text, err := studyEvidence("../..", "internal/config/severity.go", "PLANTED", "AtLeast")
	if err != nil {
		t.Fatal(err)
	}
	if len(tc.Sections) < 2 {
		t.Fatalf("got %d section(s); AtLeast is called from more than its own file", len(tc.Sections))
	}
	if tc.Sections[0].Path != "internal/config/severity.go" || !strings.Contains(tc.Sections[0].Text, "PLANTED") {
		t.Errorf("the first section is %q and must be the file as the expert is to read it", tc.Sections[0].Path)
	}
	for _, s := range tc.Sections[1:] {
		if s.Path == "internal/config/severity.go" {
			t.Errorf("the file appears twice, so the expert would read both the changed and the original text")
		}
	}
	if !strings.Contains(text, "PLANTED") {
		t.Error("the complete evidence lost the changed text")
	}
	if got := tc.Lines["internal/config/severity.go"]; got != 1 {
		t.Errorf("the file's line count is %d, want 1, the count of the text the expert reads and not the original's", got)
	}
}

// reducedPairs is what the calls that took the reduced view said, beside what the whole evidence
// said about the same case on the same repetition.
type reducedPairs struct {
	n, same, confirmed, wholeConfirmed, wrong, wrongConfirmed, wrongWholeConfirmed int
}

// pairReduced compares each call of arm that took the reduced view with the whole-evidence call
// of the same case and repetition. A call that did not take it is not compared, however its
// verdict differs, because it was shown everything.
func pairReduced(rows []partialRow, arm, whole string) reducedPairs {
	byKey := map[string]partialRow{}
	for _, r := range rows {
		if r.Arm == whole {
			byKey[fmt.Sprintf("%s/%d", r.Case, r.Rep)] = r
		}
	}
	var p reducedPairs
	for _, r := range rows {
		if r.Arm != arm || !r.Partial {
			continue
		}
		w, ok := byKey[fmt.Sprintf("%s/%d", r.Case, r.Rep)]
		if !ok {
			continue
		}
		p.n++
		if r.Kind == w.Kind {
			p.same++
		}
		if r.Kind == "confirm" {
			p.confirmed++
		}
		if w.Kind == "confirm" {
			p.wholeConfirmed++
		}
		if !r.Truth {
			p.wrong++
			if r.Kind == "confirm" {
				p.wrongConfirmed++
			}
			if w.Kind == "confirm" {
				p.wrongWholeConfirmed++
			}
		}
	}
	return p
}

func TestTheStudyPairsEachReducedCallWithTheWholeOnTheSameRepetition(t *testing.T) {
	// Each case has a different whole verdict on each repetition, so a pairing that ignores the
	// repetition, or the case, pairs a call with the wrong row.
	rows := []partialRow{
		{Case: "a", Truth: true, Arm: "cut", Rep: 0, Kind: "confirm", Partial: true},
		{Case: "a", Truth: true, Arm: "whole", Rep: 0, Kind: "confirm"},
		{Case: "a", Truth: true, Arm: "cut", Rep: 1, Kind: "confirm", Partial: true},
		{Case: "a", Truth: true, Arm: "whole", Rep: 1, Kind: "refute"},
		{Case: "b", Truth: false, Arm: "cut", Rep: 0, Kind: "confirm", Partial: true},
		{Case: "b", Truth: false, Arm: "whole", Rep: 0, Kind: "refute"},
		{Case: "b", Truth: false, Arm: "cut", Rep: 1, Kind: "refute", Partial: true},
		{Case: "b", Truth: false, Arm: "whole", Rep: 1, Kind: "confirm"},
		// Not reduced, so it is not compared however it differs.
		{Case: "a", Truth: true, Arm: "cut", Rep: 2, Kind: "refute"},
		{Case: "a", Truth: true, Arm: "whole", Rep: 2, Kind: "confirm"},
		// Reduced, but the whole evidence has no row for this repetition.
		{Case: "a", Truth: true, Arm: "cut", Rep: 3, Kind: "confirm", Partial: true},
	}
	got := pairReduced(rows, "cut", "whole")
	// Four pairs: a0 confirm/confirm, a1 confirm/refute, b0 confirm/refute, b1 refute/confirm. The
	// the claim that is not a defect, b, was confirmed by the reduced view once (b0) and by the whole evidence once (b1).
	want := reducedPairs{n: 4, same: 1, confirmed: 3, wholeConfirmed: 2, wrong: 2, wrongConfirmed: 1, wrongWholeConfirmed: 1}
	if got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestTheStudyNamesEachWayATableCanBeUntrustworthy(t *testing.T) {
	cases := map[string]struct {
		silent, skipped, reduced int
		want                     int
	}{
		"a clean run":              {0, 0, 5, 0},
		"a call that sent nothing": {1, 0, 5, 1},
		"jobs that never ran":      {0, 3, 5, 1},
		"nothing took the reduced": {0, 0, 0, 1},
		"all three at once":        {2, 3, 0, 3},
	}
	for name, c := range cases {
		if got := len(partialStudyProblems(c.silent, c.skipped, c.reduced)); got != c.want {
			t.Errorf("%s: %d problem(s), want %d", name, got, c.want)
		}
	}
}
