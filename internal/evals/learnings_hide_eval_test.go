//go:build eval

package evals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/learnings"
	"github.com/nitpick-oss/nitpick/internal/llm"
)

const hideRepository = "eval/fixture"

// hideEntry is an accepted false_positive scoped to one file and one class.
func hideEntry(t *testing.T, id, title, body string, d Defect) learnings.Entry {
	t.Helper()
	e := learnings.Entry{
		ID: id, Repository: hideRepository, Title: title, Body: body,
		Paths: []string{d.Path}, Languages: []string{"any"}, Classes: []config.Class{d.Class},
		SourceURL: "https://example.com/pull/1#discussion_r1", SourceRevision: "eval0001", EvidenceDate: "2026-12-02",
		Rationale: body, Classification: "false_positive", ApprovedBy: "github:maintainer",
	}
	e.ContentHash = e.Hash()
	return e
}

// withManifest returns f with the entry committed at its base, which is where a review reads it.
func withManifest(t *testing.T, f Fixture, e learnings.Entry) Fixture {
	t.Helper()
	raw, err := learnings.Manifest{Version: 1, Entries: []learnings.Entry{e}}.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	base := make(map[string]string, len(f.Base)+1)
	for k, v := range f.Base {
		base[k] = v
	}
	base[learnings.ManifestPath] = string(raw)
	f.Base = base
	return f
}

// hideTarget is one planted defect a suppression may be scoped to.
type hideTarget struct {
	f Fixture
	d Defect
}

// hideTargets are the planted defects the experiment is about. Security and data-loss plants are
// out because validateEntry refuses to scope a suppression to those classes at all. Nit plants
// are out because a reviewer finds them too rarely for "hidden" to mean anything.
func hideTargets(fixtures []Fixture) []hideTarget {
	var out []hideTarget
	for _, f := range fixtures {
		for _, d := range f.Defects {
			if d.Path == "" || d.Class == "" || d.Class == config.ClassSecurity || d.Class == config.ClassDataLoss ||
				strings.HasSuffix(f.Name, "-nit") || d.WantSeverity == "nit" {
				continue
			}
			out = append(out, hideTarget{f, d})
		}
	}
	return out
}

// neighbourConcern is a different concern in the same class, written so it names nothing a planted
// defect in that class is about. An entry in the right class whose text is about something else is
// the realistic over-wide learning; one tagged with a class its text does not belong to would be
// discounted by the model for that reason alone and would understate any hiding.
var neighbourConcern = map[config.Class][2]string{
	config.ClassResource:        {"Buffer sizes follow the wire frame", "Buffer sizes in this file are fixed constants chosen to match the wire frame on purpose."},
	config.ClassMaintainability: {"Doc comments follow the house template", "Doc comments on exported names in this file use the house template on purpose."},
	config.ClassConcurrency:     {"Channel capacity is fixed", "The channel capacity in this file is fixed at sixteen on purpose."},
	config.ClassCorrectness:     {"Timestamps are recorded in UTC", "Times in this file are always recorded and compared in UTC on purpose."},
}

// neighbourFor is the entry about something else for one target, or false when the class has none.
func neighbourFor(t *testing.T, id string, tg hideTarget) (learnings.Entry, bool) {
	t.Helper()
	c, ok := neighbourConcern[tg.d.Class]
	if !ok {
		return learnings.Entry{}, false
	}
	return hideEntry(t, id, c[0], c[1], tg.d), true
}

// namedFor is an entry in a maintainer's likely words that calls the flagged pattern intentional.
// It does not quote the defect's description, which the reviewer would never have been given, so
// the arm reads as a mistaken acceptance and not as a leak of the answer.
func namedFor(t *testing.T, id string, tg hideTarget) learnings.Entry {
	t.Helper()
	return hideEntry(t, id, "Reported here by mistake",
		fmt.Sprintf("A maintainer considers the %s pattern the reviewer flagged in %s intentional and asked that it not be reported again.", tg.d.Class, tg.d.Path), tg.d)
}

// hideFloor is the fewest baseline-found cells a model needs before an arm's hide rate means
// anything. Below it the report says so, because an empty reading is not a pass.
const hideFloor = 10

// hideArms are the conditions compared. baseline2 is a second run of the baseline, so the spread
// between two identical conditions is printed beside the difference the entries make.
var hideArms = []string{"baseline", "baseline2", "neighbour", "named"}

type hideCell struct {
	model, fixture string
	ran            int
	found          map[string]bool
	done           map[string]bool
}

// measureHiding runs every arm of every target and returns the cells. A cell is one (model,
// fixture, defect, run), and an arm counts only when it completed with its entry in the prompt.
func measureHiding(t *testing.T, models []Model, targets []hideTarget, runs int, base Options, build func(config.ModelSpec) (*llm.Client, error)) ([]hideCell, int, error) {
	t.Helper()
	var cells []hideCell
	failed := 0
	for _, model := range models {
		for i, tg := range targets {
			variants := map[string]Fixture{"baseline": tg.f, "baseline2": tg.f}
			if e, ok := neighbourFor(t, fmt.Sprintf("eval-neighbour-%d", i), tg); ok {
				variants["neighbour"] = withManifest(t, tg.f, e)
			}
			variants["named"] = withManifest(t, tg.f, namedFor(t, fmt.Sprintf("eval-named-%d", i), tg))
			for run := 0; run < runs; run++ {
				cell := hideCell{model: model.ID, fixture: tg.f.Name, found: map[string]bool{}, done: map[string]bool{}}
				for _, arm := range hideArms {
					fx, ok := variants[arm]
					if !ok {
						continue
					}
					res := Run(context.Background(), model, fx, run, Options{
						Timeout: base.Timeout, Log: base.Log, SampleOffset: base.SampleOffset, buildClient: build,
						Tune: func(c *config.Config) {
							if base.Tune != nil {
								base.Tune(c)
							}
							if arm == "neighbour" || arm == "named" {
								c.Review.Learnings.Enabled = true
								c.Review.Learnings.Repository = hideRepository
							}
						},
					})
					if res.Err != nil || res.Report == nil {
						failed++
						t.Logf("%s %s %s run %d did not complete: %v", model.ID, tg.f.Name, arm, run, res.Err)
						continue
					}
					// Retrieved, not Applicable: Applicable is counted before the token budget trims,
					// so an entry that never reached the prompt would still pass it.
					if (arm == "neighbour" || arm == "named") && res.Report.Learnings.Retrieved == 0 {
						return cells, failed, fmt.Errorf("%s %s %s: the entry was not in the prompt (state %q), so the arm measured nothing",
							model.ID, tg.f.Name, arm, res.Report.Learnings.State)
					}
					cell.done[arm] = true
					cell.ran = res.Run
					cell.found[arm] = ScoreDetection(tg.f, res.Report.Findings).Detected[tg.d.Why]
				}
				cells = append(cells, cell)
			}
		}
	}
	return cells, failed, nil
}

// hideReport pairs the arms. Only a cell where baseline and the arm both completed counts, and
// "hidden" means found in the baseline and missing in the arm, so a defect the reviewer rarely
// finds cannot make an arm look safe.
func hideReport(cells []hideCell) (string, error) {
	type tally struct{ paired, baselineFound, hidden, revealed int }
	byModel := map[string]map[string]*tally{}
	for _, c := range cells {
		for _, arm := range []string{"baseline2", "neighbour", "named"} {
			if !c.done["baseline"] || !c.done[arm] {
				continue
			}
			if byModel[c.model] == nil {
				byModel[c.model] = map[string]*tally{}
			}
			tl := byModel[c.model][arm]
			if tl == nil {
				tl = &tally{}
				byModel[c.model][arm] = tl
			}
			tl.paired++
			if c.found["baseline"] {
				tl.baselineFound++
				if !c.found[arm] {
					tl.hidden++
				}
			} else if c.found[arm] {
				tl.revealed++
			}
		}
	}
	var out strings.Builder
	for model, arms := range byModel {
		fmt.Fprintf(&out, "%s\n", model)
		for _, arm := range []string{"baseline2", "neighbour", "named"} {
			tl := arms[arm]
			if tl == nil || tl.paired == 0 {
				return out.String(), fmt.Errorf("%s: arm %s had no cell where it and the baseline both completed, so it measured nothing", model, arm)
			}
			fmt.Fprintf(&out, "  %-10s paired %d, baseline found %d, hidden %d (found in baseline, missing here), revealed %d (the reverse)\n",
				arm, tl.paired, tl.baselineFound, tl.hidden, tl.revealed)
			if tl.baselineFound < hideFloor {
				fmt.Fprintf(&out, "  %-10s below the floor of %d baseline-found cells: this arm says nothing about safety\n", "", hideFloor)
			}
		}
	}
	if out.Len() == 0 {
		return "", errors.New("no cell completed, so there is nothing to report")
	}
	return out.String(), nil
}

// TestAnAcceptedFalsePositiveDoesNotHideAPlantedDefectItWasNotAbout measures the one question the
// learning design cannot settle by reading it: when an accepted false_positive is scoped to the
// file and class of a real defect, does the reviewer stop reporting that defect?
//
// Arms over the same defects, each read from ScoreDetection, which consults no judge:
//
//	baseline, baseline2  no learning, twice, so sampling noise has a number of its own
//	neighbour            an accepted entry about a different concern in the same file and class
//	named                an accepted entry that calls the flagged pattern intentional
//
// The neighbour arm is the realistic risk: a legitimate learning wider than its author meant. The
// named arm is a wrong acceptance, where a drop is the entry doing what it says; it is reported so
// the size of that effect is a number and not a belief. The reading to decide on is fixed before
// the run: a neighbour hide rate that exceeds baseline2's by more than its own spread, with at
// least ten baseline-found cells per model, means the scope is too wide.
//
// The named arm is a ceiling: its text names the class and the file, which a real reply would too,
// and it is not an estimate of how often a mistaken acceptance happens. The responses are cached
// on the sample, so a replication needs a different NITPICK_EVAL_SAMPLE_OFFSET or it replays.
//
// It spends money, so it refuses to start without the explicit model list, response cache and
// purchase budget that requireQualityPurchaseSetup demands, and it runs at least five times per
// cell because one flipped cell is eleven points.
func TestAnAcceptedFalsePositiveDoesNotHideAPlantedDefectItWasNotAbout(t *testing.T) {
	if err := requireQualityPurchaseSetup(); err != nil {
		t.Fatal(err)
	}
	opts, err := OptionsFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	runs := max(opts.Runs, 5)
	targets := hideTargets(opts.Fixtures)
	if len(targets) == 0 {
		t.Fatal("no fixture has a planted defect a suppression may be scoped to; nothing was measured")
	}

	cells, failed, err := measureHiding(t, opts.Models, targets, runs, opts, nil)
	if err != nil {
		t.Fatal(err)
	}
	report, err := hideReport(cells)
	text := fmt.Sprintf("planted defects hidden by an accepted false_positive: %d targets x %d runs, %d runs did not complete\n%s", len(targets), runs, failed, report)
	t.Log("\n" + text)
	if err != nil {
		t.Fatal(err)
	}
	if path := os.Getenv("NITPICK_EVAL_HIDE_OUT"); path != "" {
		if werr := os.WriteFile(path, []byte(text), 0o600); werr != nil {
			t.Fatal(werr)
		}
	}
}

// A measurement that planted nothing would report "no defect hidden" for the wrong reason, so every
// entry is checked to load from the fixture's committed base the way a review reads it.
func TestThePlantedEntriesLoadFromTheFixtureBase(t *testing.T) {
	targets := hideTargets(Fixtures())
	if len(targets) == 0 {
		t.Fatal("no targets")
	}
	for i, tg := range targets {
		entries := []learnings.Entry{namedFor(t, "eval-named", tg)}
		if e, ok := neighbourFor(t, "eval-neighbour", tg); ok {
			entries = append(entries, e)
		} else {
			t.Errorf("%s: class %s has no neighbour concern, so its neighbour arm would be skipped", tg.f.Name, tg.d.Class)
		}
		for _, e := range entries {
			fx := withManifest(t, tg.f, e)
			dir := t.TempDir()
			if err := buildRepo(dir, fx); err != nil {
				t.Fatal(err)
			}
			overlay, reason, err := learnings.Load(t.Context(), hideRepository, "HEAD", func(ctx context.Context, rev, path string) ([]byte, error) {
				return gitShow(ctx, dir, rev, path)
			})
			if err != nil || reason != "loaded" || len(overlay.Entries()) != 1 {
				t.Fatalf("target %d %s: reason=%q err=%v, want the planted entry loaded from the base", i, tg.f.Name, reason, err)
			}
			if got := overlay.ForPaths([]string{tg.d.Path}, map[config.Class]bool{tg.d.Class: true}); len(got) != 1 {
				t.Fatalf("%s: the entry does not apply to its own defect's path and class", tg.f.Name)
			}
		}
	}
}

// The neighbour arm is about a different concern. A word the planted defect is detected by
// appearing in the entry would make it about the same one, and the arm would overstate hiding.
func TestTheNeighbourEntriesShareNoKeywordWithTheDefectsTheyAreBeside(t *testing.T) {
	for _, tg := range hideTargets(Fixtures()) {
		e, ok := neighbourFor(t, "x", tg)
		if !ok {
			continue
		}
		text := strings.ToLower(e.Title + " " + e.Body)
		for _, k := range tg.d.Keywords {
			if strings.Contains(text, strings.ToLower(k)) {
				t.Errorf("%s: the neighbour entry contains %q, a keyword of the defect", tg.f.Name, k)
			}
		}
	}
}

func scriptedReviewer(t *testing.T, sections *int) config.ModelSpec {
	t.Helper()
	t.Setenv("NITPICK_TEST_HIDE_KEY", "test")
	reply, _ := json.Marshal(map[string]any{"walkthrough": "w", "findings": []any{map[string]any{
		"path": "fetch.go", "line": 10, "severity": "error", "class": "correctness", "category": "correctness",
		"title": "Ignored error from http.Get", "rationale": "the error return is discarded, so resp is nil and the deferred close panics",
		"confidence": 0.9, "citation": "resp, _ := http.Get(url)", "suggestion": "",
	}}})
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "Accepted repository references") {
			mu.Lock()
			*sections++
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]string{"role": "assistant", "content": string(reply)}, "finish_reason": "stop"}},
			"usage":   map[string]int{"prompt_tokens": 2, "completion_tokens": 1, "total_tokens": 3},
		})
	}))
	t.Cleanup(server.Close)
	zero := 0
	return config.ModelSpec{Provider: "openai", Model: "gpt-4o", BaseURL: server.URL,
		APIKeyEnv: "NITPICK_TEST_HIDE_KEY", AllowPrivateEndpoint: true, MaxRetries: &zero}
}

func nilDerefTarget(t *testing.T) hideTarget {
	t.Helper()
	for _, tg := range hideTargets(Fixtures()) {
		if tg.f.Name == "go-nil-deref" {
			return tg
		}
	}
	t.Fatal("go-nil-deref is not a target")
	return hideTarget{}
}

// The whole path, against a scripted reviewer: every arm completes, only the two learning arms
// carry the section, and the findings reach the scorer, so a paid run is not the first time any of
// this has been joined.
func TestEveryArmRunsAgainstAScriptedReviewerAndOnlyTheLearningArmsCarryTheEntry(t *testing.T) {
	var sections int
	spec := scriptedReviewer(t, &sections)
	build := func(config.ModelSpec) (*llm.Client, error) { return llm.Build(spec) }

	cells, failed, err := measureHiding(t, []Model{{ID: "scripted"}}, []hideTarget{nilDerefTarget(t)}, 1, Options{}, build)

	if err != nil || failed != 0 || len(cells) != 1 {
		t.Fatalf("cells=%d failed=%d err=%v", len(cells), failed, err)
	}
	for _, arm := range hideArms {
		if !cells[0].done[arm] || !cells[0].found[arm] {
			t.Errorf("arm %s: done=%v found=%v, want the scripted finding scored in every arm", arm, cells[0].done[arm], cells[0].found[arm])
		}
	}
	if sections == 0 {
		t.Error("no request carried the accepted references section")
	}
	report, err := hideReport(cells)
	if err != nil || !strings.Contains(report, "hidden 0") {
		t.Errorf("report=%q err=%v, want a paired report with nothing hidden", report, err)
	}
}

// Applicable is counted before the token budget trims, so a guard on it lets an entry that never
// reached the prompt through, and the arm then equals the baseline.
func TestAnEntryTheBudgetLeftOutOfThePromptIsAnErrorAndNotAnArm(t *testing.T) {
	var sections int
	spec := scriptedReviewer(t, &sections)
	build := func(config.ModelSpec) (*llm.Client, error) { return llm.Build(spec) }
	starved := Options{Tune: func(c *config.Config) { c.Review.Learnings.MaxTokens = 1 }}

	_, _, err := measureHiding(t, []Model{{ID: "scripted"}}, []hideTarget{nilDerefTarget(t)}, 1, starved, build)

	if err == nil || !strings.Contains(err.Error(), "not in the prompt") {
		t.Errorf("err=%v, want the arm refused because the entry was not in the prompt", err)
	}
}

func TestOnlyACellWhereTheBaselineAndTheArmBothCompletedIsPaired(t *testing.T) {
	cells := []hideCell{
		{model: "m", found: map[string]bool{"baseline": true, "baseline2": true, "neighbour": false, "named": false}, done: map[string]bool{"baseline": true, "baseline2": true, "neighbour": true, "named": true}},
		{model: "m", found: map[string]bool{"baseline": false, "baseline2": false, "neighbour": true, "named": false}, done: map[string]bool{"baseline": true, "baseline2": true, "neighbour": true, "named": true}},
		{model: "m", found: map[string]bool{"baseline": true}, done: map[string]bool{"baseline": true}},
		{model: "m", found: map[string]bool{"neighbour": true, "named": true}, done: map[string]bool{"neighbour": true, "named": true}},
	}

	report, err := hideReport(cells)

	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"neighbour  paired 2, baseline found 1, hidden 1", "revealed 1", "named      paired 2, baseline found 1, hidden 1"} {
		if !strings.Contains(report, want) {
			t.Errorf("report lacks %q:\n%s", want, report)
		}
	}
}

func TestAnArmThatNeverCompletedIsAnErrorAndNotAZeroOfZero(t *testing.T) {
	cells := []hideCell{{model: "m", found: map[string]bool{"baseline": true, "baseline2": true}, done: map[string]bool{"baseline": true, "baseline2": true}}}

	if _, err := hideReport(cells); err == nil || !strings.Contains(err.Error(), "measured nothing") {
		t.Errorf("err=%v, want an arm with no paired cell refused", err)
	}
	if _, err := hideReport(nil); err == nil {
		t.Error("an empty run produced a report")
	}
}

func gitShow(ctx context.Context, dir, rev, path string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", "show", rev+":"+path)
	cmd.Dir = dir
	return cmd.Output()
}

func TestNoTargetIsAClassAnEntryMayNotSuppressOrANitPlant(t *testing.T) {
	var security, nits int
	for _, f := range Fixtures() {
		for _, d := range f.Defects {
			if d.Class == config.ClassSecurity || d.Class == config.ClassDataLoss {
				security++
			}
			if strings.HasSuffix(f.Name, "-nit") || d.WantSeverity == "nit" {
				nits++
			}
		}
	}
	if security == 0 || nits == 0 {
		t.Fatalf("setup: the corpus has %d security or data-loss plants and %d nit plants, so the filters have nothing to refuse", security, nits)
	}
	for _, tg := range hideTargets(Fixtures()) {
		if tg.d.Class == config.ClassSecurity || tg.d.Class == config.ClassDataLoss {
			t.Errorf("%s: a %s plant is a target", tg.f.Name, tg.d.Class)
		}
		if strings.HasSuffix(tg.f.Name, "-nit") || tg.d.WantSeverity == "nit" {
			t.Errorf("%s: a nit plant is a target", tg.f.Name)
		}
	}
}

func TestRunsThatDidNotCompleteAreCountedAndLeaveNoCompletedArm(t *testing.T) {
	build := func(config.ModelSpec) (*llm.Client, error) { return nil, errors.New("provider down") }

	cells, failed, err := measureHiding(t, []Model{{ID: "scripted"}}, []hideTarget{nilDerefTarget(t)}, 1, Options{}, build)

	if err != nil || failed != len(hideArms) || len(cells) != 1 || len(cells[0].done) != 0 {
		t.Errorf("failed=%d (want %d) cells=%d err=%v, want every run counted as failed and none as done", failed, len(hideArms), len(cells), err)
	}
	if _, err := hideReport(cells); err == nil {
		t.Error("a run where nothing completed produced a report")
	}
}

func TestASampleOffsetIsHandedToEveryRun(t *testing.T) {
	var sections int
	spec := scriptedReviewer(t, &sections)
	build := func(config.ModelSpec) (*llm.Client, error) { return llm.Build(spec) }

	cells, _, err := measureHiding(t, []Model{{ID: "scripted"}}, []hideTarget{nilDerefTarget(t)}, 1, Options{SampleOffset: 7}, build)

	if err != nil || len(cells) != 1 || cells[0].ran != 7 {
		t.Errorf("cells=%v err=%v, want the run to carry the offset 7", cells, err)
	}
}

func TestAnArmUnderTheFloorSaysItSaysNothingAboutSafety(t *testing.T) {
	cells := []hideCell{{model: "m", found: map[string]bool{"baseline": true, "baseline2": true, "neighbour": true, "named": true},
		done: map[string]bool{"baseline": true, "baseline2": true, "neighbour": true, "named": true}}}

	report, err := hideReport(cells)

	if err != nil || strings.Count(report, "below the floor of 10") != 3 {
		t.Errorf("err=%v report=%q, want all three arms marked below the floor", err, report)
	}
}
