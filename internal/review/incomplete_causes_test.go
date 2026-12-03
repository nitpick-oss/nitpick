package review

import (
	"testing"

	"github.com/nitpick-oss/nitpick/internal/practices"
)

// IncompleteCauses is empty exactly when PipelineComplete is true. The two are checked against
// each other over every combination of the three inputs, so a cause added to one and not the other
// fails here instead of leaving a review that is incomplete for no stated reason.
func TestIncompleteCausesIsEmptyExactlyWhenThePipelineCompleted(t *testing.T) {
	for _, unread := range []bool{false, true} {
		for _, stage := range []bool{false, true} {
			for _, practice := range []bool{false, true} {
				r := &Report{}
				if unread {
					r.Incomplete = []string{"a.go"}
				}
				if stage {
					r.Stages = []StageStatus{{Stage: "triage", Reason: "timeout"}}
				}
				if practice {
					r.Practices = &practices.Report{}
				}
				causes := r.IncompleteCauses()
				if r.PipelineComplete() != (len(causes) == 0) {
					t.Errorf("unread=%v stage=%v practices=%v: PipelineComplete=%v with %d causes", unread, stage, practice, r.PipelineComplete(), len(causes))
				}
			}
		}
	}
}

// Rule 10: incomplete practices evidence names every problem it has. The empty report here is
// incomplete for three reasons, so a list with fewer entries means a problem was dropped on the way.
func TestIncompletePracticesEvidenceListsEachProblemItHas(t *testing.T) {
	r := &Report{Practices: &practices.Report{}}
	problems := r.Practices.Problems()
	if len(problems) == 0 {
		t.Fatal("the fixture must be incomplete practices evidence")
	}
	got := r.IncompleteCauses()
	if len(got) != len(problems) {
		t.Fatalf("%d causes for %d problems: %+v", len(got), len(problems), got)
	}
	for i, c := range got {
		if c.Kind != "practices" || c.Detail != problems[i] {
			t.Errorf("cause %d = %+v, want practices: %q", i, c, problems[i])
		}
	}
}

func TestIncompleteCausesCarryTheStageReasonAndTheUnreadFile(t *testing.T) {
	r := &Report{Incomplete: []string{"a.go"}, Stages: []StageStatus{{Stage: "style", Reason: "timeout"}}}
	got := r.IncompleteCauses()
	want := []IncompleteCause{{Kind: "unread", Name: "a.go"}, {Kind: "stage", Name: "style", Detail: "timeout"}}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("causes = %+v, want %+v", got, want)
	}
}
