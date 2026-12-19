package learnings

import (
	"testing"
	"time"

	"github.com/nitpick-oss/nitpick/internal/signals"
	"github.com/nitpick-oss/nitpick/internal/standards"
)

func TestEvaluateSignalsEnforcesFloorsProtectedClassesRetractionsAndCaps(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	cells := []signals.Cell{
		// Protected classes must never be suppressed regardless of counts.
		{Path: "auth.go", Class: "security", Signals: 10, People: 5, PullRequests: 5},
		{Path: "store.go", Class: "data-loss", Signals: 10, People: 5, PullRequests: 5},
		// Below floor (only 1 person).
		{Path: "util.go", Class: "style", Signals: 4, People: 1, PullRequests: 3},
		// Confirmed fix triggers retraction instead of exception.
		{Path: "api.go", Class: "correctness", Signals: 5, People: 3, PullRequests: 3, Fixed: 1},
		// Qualifying entries in same file to test per-file cap.
		{Path: "gen.go", Class: "style", Signals: 6, People: 3, PullRequests: 3},
		{Path: "gen.go", Class: "slop", Signals: 5, People: 2, PullRequests: 2},
		{Path: "gen.go", Class: "maintainability", Signals: 4, People: 2, PullRequests: 2},
	}

	entries, retractions := EvaluateSignals("o/r", cells, AutoPolicy{MaxPerFile: 2, MaxPerRepo: 5}, now)
	if len(retractions) != 1 || retractions[0].Path != "api.go" || retractions[0].Class != "correctness" {
		t.Fatalf("retractions = %+v, want [api.go/correctness]", retractions)
	}
	if len(entries) != 2 {
		t.Fatalf("entries = %+v, want 2 (per-file cap=2, protected & below-floor excluded)", entries)
	}
	for _, e := range entries {
		if IsProtectedClass(e.Class) {
			t.Errorf("protected class %q was suppressed", e.Class)
		}
		if e.Path != "gen.go" || e.Kind != AutoKindException {
			t.Errorf("unexpected entry: %+v", e)
		}
		if !e.ExpiresAt.Equal(now.Add(DefaultAutoTTLDays * 24 * time.Hour)) {
			t.Errorf("ExpiresAt = %v, want +90d", e.ExpiresAt)
		}
	}
	if entries[0].Class != "style" || entries[1].Class != "slop" {
		t.Errorf("entries order = [%s, %s], want [style, slop] by highest signal count", entries[0].Class, entries[1].Class)
	}
}

func TestPromoteStandardsCarriesMeasuredProvenanceCounts(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	rep := standards.Report{
		Results: []standards.Result{
			{ID: "go-error-wrap", Rule: "Wrap errors with %w.", Conforming: 100, Total: 100, Standing: standards.StandingStandard},
			{ID: "contested-probe", Rule: "Contested.", Conforming: 5, Total: 10, Standing: standards.StandingContested},
		},
	}
	entries := PromoteStandards("o/r", rep, AutoPolicy{}, now)
	if len(entries) != 1 {
		t.Fatalf("entries = %+v, want only the established standard", entries)
	}
	e := entries[0]
	if e.Kind != AutoKindConvention || e.Provenance.Conforming != 100 || e.Provenance.Total != 100 || e.Provenance.ProbeID != "go-error-wrap" {
		t.Errorf("unexpected convention entry: %+v", e)
	}
}
