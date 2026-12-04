package review

import (
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/fence"
)

func TestAFencedDiffRewritesOnlyTextThatReadsLikeAMarkerAndLeavesOrdinaryCodeAlone(t *testing.T) {
	ordinary := "func Fetch(url string) int {\n\tresp, _ := http.Get(url)\n\treturn resp.StatusCode\n}\n"
	if got := fencedDiff(ordinary); !strings.Contains(got, ordinary) {
		t.Errorf("ordinary code was altered:\n%s", got)
	}

	// The cost of the fence, on record: a line that reads like a marker loses the words that do,
	// and whatever else the match took with it, so a reviewer sees an edited line.
	marker := "x := 1 // untrusted input under review\n"
	got := fencedDiff(marker)
	if strings.Contains(got, "under review") {
		t.Errorf("a line reading like a marker reached the model as written:\n%s", got)
	}
	if !strings.Contains(got, "x := 1 //") {
		t.Errorf("the text before the match was lost:\n%s", got)
	}
	if n := strings.Count(got, fence.CodeUnderReview); n != 2 {
		t.Errorf("%d code markers, want the fence's own two:\n%s", n, got)
	}
}
