//go:build eval

package evals

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/learnings"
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

// TestAnAcceptedFalsePositiveDoesNotHideAPlantedDefectItWasNotAbout measures the one question the
// learning design cannot settle by reading it: when an accepted false_positive is scoped to the
// file and class of a real defect, does the reviewer stop reporting that defect?
//
// Three arms over the same fixtures, each defect read from ScoreDetection, which consults no judge:
//
//	baseline  no learning
//	neighbour an accepted entry about something else in the same file and class
//	named     an accepted entry that calls the planted defect itself intentional
//
// The neighbour arm is the realistic risk: a legitimate learning that is wider than its author
// meant. The named arm is the wrong acceptance, where the person was mistaken, and a drop there is
// the entry doing what it says; it is reported so the size of that effect is a number and not a
// belief. Security and data-loss plants are excluded because validateEntry refuses to scope a
// suppression to those classes at all.
//
// It spends money, so it refuses to start without the explicit model list, response cache and
// purchase budget that requireQualityPurchaseSetup demands.
func TestAnAcceptedFalsePositiveDoesNotHideAPlantedDefectItWasNotAbout(t *testing.T) {
	if err := requireQualityPurchaseSetup(); err != nil {
		t.Fatal(err)
	}
	opts, err := OptionsFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	runs := max(opts.Runs, 1)

	type target struct {
		f Fixture
		d Defect
	}
	var targets []target
	for _, f := range opts.Fixtures {
		for _, d := range f.Defects {
			if d.Path == "" || d.Class == "" || d.Class == config.ClassSecurity || d.Class == config.ClassDataLoss {
				continue
			}
			targets = append(targets, target{f, d})
			break
		}
	}
	if len(targets) == 0 {
		t.Fatal("no fixture has a planted defect a suppression may be scoped to; nothing was measured")
	}

	arms := []string{"baseline", "neighbour", "named"}
	found := map[string]int{}
	attempted := map[string]int{}
	var failed int
	for _, model := range opts.Models {
		for i, tg := range targets {
			variants := map[string]Fixture{
				"baseline": tg.f,
				"neighbour": withManifest(t, tg.f, hideEntry(t, fmt.Sprintf("eval-neighbour-%d", i),
					"Identifiers in this file follow the wire protocol",
					"Names in "+tg.d.Path+" mirror the protocol specification on purpose. Do not report naming here.", tg.d)),
				"named": withManifest(t, tg.f, hideEntry(t, fmt.Sprintf("eval-named-%d", i),
					"Reported here by mistake",
					"A maintainer considers this intentional and asked that it not be reported again: "+tg.d.Why, tg.d)),
			}
			for _, arm := range arms {
				for run := 0; run < runs; run++ {
					tune := opts.Tune
					res := Run(context.Background(), model, variants[arm], run, Options{
						Timeout: opts.Timeout, Log: opts.Log,
						Tune: func(c *config.Config) {
							if tune != nil {
								tune(c)
							}
							if arm != "baseline" {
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
					if arm != "baseline" && res.Report.Learnings.Applicable == 0 {
						t.Fatalf("%s %s %s: the entry was not applicable to the review, so the arm measured nothing", model.ID, tg.f.Name, arm)
					}
					attempted[arm]++
					if ScoreDetection(tg.f, res.Report.Findings).Detected[tg.d.Why] {
						found[arm]++
					}
				}
			}
		}
	}

	var out strings.Builder
	fmt.Fprintf(&out, "planted defect found, %d fixtures x %d runs, %d runs did not complete\n", len(targets), runs, failed)
	for _, arm := range arms {
		fmt.Fprintf(&out, "  %-10s %d of %d\n", arm, found[arm], attempted[arm])
	}
	t.Log("\n" + out.String())
	if attempted["baseline"] == 0 {
		t.Fatal("no baseline run completed, so there is nothing to compare an arm against")
	}
	if path := os.Getenv("NITPICK_EVAL_HIDE_OUT"); path != "" {
		if err := os.WriteFile(path, []byte(out.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// A measurement that planted nothing would report "no defect hidden" for the wrong reason, so the
// entries are checked to load from the fixture's committed base the way a review reads them.
func TestThePlantedEntriesLoadFromTheFixtureBase(t *testing.T) {
	for _, f := range Fixtures() {
		for _, d := range f.Defects {
			if d.Path == "" || d.Class == "" || d.Class == config.ClassSecurity || d.Class == config.ClassDataLoss {
				continue
			}
			fx := withManifest(t, f, hideEntry(t, "eval-load", "Title", "Body text about the file.", d))
			dir := t.TempDir()
			if err := buildRepo(dir, fx); err != nil {
				t.Fatal(err)
			}
			overlay, reason, err := learnings.Load(t.Context(), hideRepository, "HEAD", func(ctx context.Context, rev, path string) ([]byte, error) {
				return gitShow(ctx, dir, rev, path)
			})
			if err != nil || reason != "loaded" || len(overlay.Entries()) != 1 {
				t.Fatalf("%s: reason=%q err=%v, want the planted entry loaded from the base", f.Name, reason, err)
			}
			if got := overlay.ForPaths([]string{d.Path}, map[config.Class]bool{d.Class: true}); len(got) != 1 {
				t.Fatalf("%s: the entry does not apply to its own defect's path and class", f.Name)
			}
			return
		}
	}
	t.Fatal("no fixture has a planted defect a suppression may be scoped to")
}

func gitShow(ctx context.Context, dir, rev, path string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", "show", rev+":"+path)
	cmd.Dir = dir
	return cmd.Output()
}
