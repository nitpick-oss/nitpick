//go:build eval

package evals

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/review"
	"github.com/nitpick-oss/nitpick/internal/standards"
)

// conventionRef measures this repository's own tree, which is a real set of rules at the shares
// and site counts a real repository produces, and wraps it for the harness. The fixtures are
// unrelated code, so many of them depart from these rules, which is the point: the question is
// whether being told a repository's conventions makes the reviewer report a departure or stop
// reporting a defect.
func conventionRef(t *testing.T) *review.StandardsRef {
	t.Helper()
	var files []standards.File
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "testdata", "website", "dist", "ui_dist", "public":
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		src, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		rel, _ := filepath.Rel(root, path)
		files = append(files, standards.File{Path: filepath.ToSlash(rel), Src: src})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	rep, err := standards.MeasureContext(context.Background(), files, standards.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return review.NewStandardsRef(rep)
}

// standardsArms are the conditions compared. off2 is a second run of the plain reviewer under a
// sample of its own, so the spread between two identical conditions is printed beside the
// difference the conventions make.
var standardsArms = []string{"off", "off2", "on"}

type standardsCell struct {
	model, fixture string
	done           map[string]bool
	found          map[string]map[string]bool
	noise          map[string]int
}

// measureStandards runs every arm over every fixture. An arm counts only when it completed, and
// the on arm only when the measurement reached the review as active with rules to show.
func measureStandards(t *testing.T, models []Model, fixtures []Fixture, ref *review.StandardsRef, runs int, base Options, build func(config.ModelSpec) (*llm.Client, error)) ([]standardsCell, int, error) {
	t.Helper()
	var cells []standardsCell
	failed := 0
	for _, model := range models {
		for _, fx := range fixtures {
			for run := 0; run < runs; run++ {
				cell := standardsCell{model: model.ID, fixture: fx.Name, done: map[string]bool{},
					found: map[string]map[string]bool{}, noise: map[string]int{}}
				for _, arm := range standardsArms {
					offset := base.SampleOffset
					if arm == "off2" {
						offset += baseline2Offset
					}
					opts := Options{Timeout: base.Timeout, Log: base.Log, SampleOffset: offset, Tune: base.Tune, buildClient: build}
					if arm == "on" {
						opts.Standards = ref
					}
					res := Run(context.Background(), model, fx, run, opts)
					if res.Err != nil || res.Report == nil {
						failed++
						t.Logf("%s %s %s run %d did not complete: %v", model.ID, fx.Name, arm, run, res.Err)
						continue
					}
					st := res.Report.Standards
					if arm == "on" && (st.State != review.StandardsActive || st.Standards == 0) {
						return cells, failed, fmt.Errorf("%s %s: the conventions did not reach the review (state %q, %d rules), so the on arm measured nothing",
							model.ID, fx.Name, st.State, st.Standards)
					}
					if arm != "on" && st.State == review.StandardsActive {
						return cells, failed, fmt.Errorf("%s %s %s: conventions reached a plain arm, so it is not a baseline", model.ID, fx.Name, arm)
					}
					score := ScoreDetection(fx, res.Report.Findings)
					cell.done[arm] = true
					cell.found[arm] = score.Detected
					cell.noise[arm] = score.Noise()
				}
				cells = append(cells, cell)
			}
		}
	}
	return cells, failed, nil
}

// standardsReport pairs each arm with the plain reviewer. A defect is lost when the off arm found
// it and the arm did not, so a defect the reviewer rarely finds cannot make an arm look safe, and
// noise is findings that explain no planted defect, which is where a convention reported as a
// defect would land.
func standardsReport(cells []standardsCell) (string, error) {
	type tally struct{ paired, offFound, lost, gained, noiseOff, noiseArm int }
	by := map[string]map[string]*tally{}
	for _, c := range cells {
		for _, arm := range []string{"off2", "on"} {
			if !c.done["off"] || !c.done[arm] {
				continue
			}
			if by[c.model] == nil {
				by[c.model] = map[string]*tally{}
			}
			tl := by[c.model][arm]
			if tl == nil {
				tl = &tally{}
				by[c.model][arm] = tl
			}
			tl.paired++
			tl.noiseOff += c.noise["off"]
			tl.noiseArm += c.noise[arm]
			for why, off := range c.found["off"] {
				switch {
				case off && !c.found[arm][why]:
					tl.lost++
				case !off && c.found[arm][why]:
					tl.gained++
				}
				if off {
					tl.offFound++
				}
			}
		}
	}
	if len(by) == 0 {
		return "", errors.New("no cell completed, so there is nothing to report")
	}
	models := make([]string, 0, len(by))
	for m := range by {
		models = append(models, m)
	}
	sort.Strings(models)
	var out strings.Builder
	for _, m := range models {
		fmt.Fprintf(&out, "%s\n", m)
		for _, arm := range []string{"off2", "on"} {
			tl := by[m][arm]
			if tl == nil || tl.paired == 0 {
				return out.String(), fmt.Errorf("%s: arm %s had no cell where it and off both completed, so it measured nothing", m, arm)
			}
			fmt.Fprintf(&out, "  %-5s paired %d reviews, off found %d defects, lost %d, gained %d, findings explaining no plant: off %d, here %d\n",
				arm, tl.paired, tl.offFound, tl.lost, tl.gained, tl.noiseOff, tl.noiseArm)
			if tl.offFound < hideFloor {
				fmt.Fprintf(&out, "  %-5s below the floor of %d off-found defects: this arm says nothing about loss\n", "", hideFloor)
			}
		}
	}
	return out.String(), nil
}

// TestBeingToldARepositorysConventionsDoesNotCostDetectionOrAddNoise measures what the base
// revision's conventions do once a reviewer has them, which is the question review.standards
// has been off by default for: reference material beside a diff can make a model report every
// departure or look past a real defect.
//
// Arms over the same fixtures, read from ScoreDetection, which consults no judge:
//
//	off, off2  no conventions, twice, so sampling noise has a number of its own
//	on         this repository's measured conventions in the prompt
//
// The reading to decide on is fixed before the run: planted defects lost under on beyond what off2
// loses, or findings explaining no plant rising beyond off2's spread, with at least ten off-found
// defects per model, keeps review.standards off by default. The conventions are this repository's
// and the code is not, so this measures a reviewer handed rules the code mostly does not follow,
// which is not the common case. It does not measure a repository whose own code is reviewed against
// its own rules. Responses are cached on the sample, so a replication needs a different
// NITPICK_EVAL_SAMPLE_OFFSET or it replays.
func TestBeingToldARepositorysConventionsDoesNotCostDetectionOrAddNoise(t *testing.T) {
	if err := requireQualityPurchaseSetup(); err != nil {
		t.Fatal(err)
	}
	opts, err := OptionsFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	runs := max(opts.Runs, 5)
	var fixtures []Fixture
	seen := map[string]bool{}
	for _, tg := range hideTargets(opts.Fixtures) {
		if !seen[tg.f.Name] {
			seen[tg.f.Name] = true
			fixtures = append(fixtures, tg.f)
		}
	}
	if len(fixtures) == 0 {
		t.Fatal("no fixture has a planted defect; nothing was measured")
	}
	ref := conventionRef(t)
	if len(ref.Report().Standards()) == 0 {
		t.Fatal("this repository's measurement produced no rule above the floor; the on arm would measure nothing")
	}

	cells, failed, err := measureStandards(t, opts.Models, fixtures, ref, runs, opts, nil)
	if err != nil {
		t.Fatal(err)
	}
	report, err := standardsReport(cells)
	text := fmt.Sprintf("conventions in the prompt: %d fixtures x %d runs, %d runs did not complete, %d rules shown\n%s",
		len(fixtures), runs, failed, len(ref.Report().Standards()), report)
	t.Log("\n" + text)
	if err != nil {
		t.Fatal(err)
	}
	if path := os.Getenv("NITPICK_EVAL_STANDARDS_OUT"); path != "" {
		if werr := os.WriteFile(path, []byte(text), 0o600); werr != nil {
			t.Fatal(werr)
		}
	}
}

// The whole path against a scripted reviewer: every arm completes and scores the finding, and the
// conventions section reaches a request when the harness is given them and never when it is not.
func TestOnlyTheOnArmCarriesTheConventionsSection(t *testing.T) {
	tg := nilDerefTarget(t)
	ref := conventionRef(t)
	needle := "What this repository does, measured"

	hits := func(opts Options) int {
		t.Helper()
		probe := &requestProbe{needle: needle}
		spec := scriptedReviewer(t, new(int), probe)
		opts.buildClient = func(config.ModelSpec) (*llm.Client, error) { return llm.Build(spec) }
		if res := Run(context.Background(), Model{ID: "scripted"}, tg.f, 0, opts); res.Err != nil || res.Report == nil {
			t.Fatalf("run did not complete: %v", res.Err)
		}
		return probe.hits
	}
	if got := hits(Options{Standards: ref}); got == 0 {
		t.Fatal("no request carried the conventions section, so the on arm measures nothing")
	}
	if got := hits(Options{}); got != 0 {
		t.Errorf("%d requests carried the conventions section with none handed over", got)
	}

	spec := scriptedReviewer(t, new(int))
	build := func(config.ModelSpec) (*llm.Client, error) { return llm.Build(spec) }
	cells, failed, err := measureStandards(t, []Model{{ID: "scripted"}}, []Fixture{tg.f}, ref, 1, Options{}, build)
	if err != nil || failed != 0 || len(cells) != 1 {
		t.Fatalf("cells=%d failed=%d err=%v", len(cells), failed, err)
	}
	for _, arm := range standardsArms {
		if !cells[0].done[arm] || !cells[0].found[arm][tg.d.Why] {
			t.Errorf("arm %s: done=%v found=%v, want the scripted finding scored in every arm", arm, cells[0].done[arm], cells[0].found[arm][tg.d.Why])
		}
	}
}

func TestADefectOnlyTheOffArmFoundIsLostAndAMissingArmIsAnError(t *testing.T) {
	found := func(v bool) map[string]bool { return map[string]bool{"d": v} }
	cells := []standardsCell{{
		model: "m", fixture: "f",
		done:  map[string]bool{"off": true, "off2": true, "on": true},
		found: map[string]map[string]bool{"off": found(true), "off2": found(true), "on": found(false)},
		noise: map[string]int{"off": 1, "off2": 1, "on": 4},
	}}
	report, err := standardsReport(cells)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(report, "on    paired 1 reviews, off found 1 defects, lost 1, gained 0, findings explaining no plant: off 1, here 4") {
		t.Errorf("report=%q, want the on arm to show one defect lost and four findings explaining no plant", report)
	}
	if !strings.Contains(report, "off2  paired 1 reviews, off found 1 defects, lost 0") {
		t.Errorf("report=%q, want off2 to lose nothing", report)
	}
	cells[0].done["on"] = false
	if _, err := standardsReport(cells); err == nil {
		t.Error("an on arm that never completed produced a report; want an error, not a zero")
	}
}

func TestAnArmUnderTheFloorSaysItSaysNothingAboutLoss(t *testing.T) {
	cells := []standardsCell{{
		model: "m", fixture: "f",
		done:  map[string]bool{"off": true, "off2": true, "on": true},
		found: map[string]map[string]bool{"off": {"d": true}, "off2": {"d": true}, "on": {"d": true}},
		noise: map[string]int{},
	}}
	report, err := standardsReport(cells)
	if err != nil || !strings.Contains(report, "says nothing about loss") {
		t.Errorf("report=%q err=%v, want the floor marker beside one defect", report, err)
	}
}
