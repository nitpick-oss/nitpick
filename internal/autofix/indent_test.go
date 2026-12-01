package autofix

import (
	"strings"
	"testing"
)

const goFile = "package p\n\nfunc f(tok string) bool {\n\tif tok == \"\" {\n\t\treturn false\n\t}\n\treturn len(tok) > 3\n}\n"

func TestASuggestionThatDroppedTheIndentOfTheLineItReplacesGetsItBack(t *testing.T) {
	// The line a model suggested in a benchmark run on this repository, published and applied
	// with no leading tab, which left the file unformatted.
	got := keepIndent(goFile, 7, 7, "return len(tok) >= 3\n")
	if want := "\treturn len(tok) >= 3\n"; got != want {
		t.Errorf("keepIndent = %q, want %q", got, want)
	}
	out, err := Splice(goFile, 7, 7, got)
	if err != nil || !strings.Contains(out, "\n\treturn len(tok) >= 3\n}") {
		t.Errorf("spliced = %q, %v", out, err)
	}
}

func TestASuggestionKeepsTheRelativeIndentOfEveryLineWhenItsBlockWasDedentedWhole(t *testing.T) {
	got := keepIndent(goFile, 4, 6, "if tok == \"\" {\n\treturn true\n}\n")
	if want := "\tif tok == \"\" {\n\t\treturn true\n\t}\n"; got != want {
		t.Errorf("keepIndent = %q, want %q", got, want)
	}
}

func TestASuggestionThatKeptAnyIndentationOrReplacesAnUnindentedLineIsLeftAlone(t *testing.T) {
	for name, tc := range map[string]struct {
		content    string
		start, end int
		text       string
	}{
		"it kept the tab":          {goFile, 7, 7, "\treturn true\n"},
		"it moved code outward":    {goFile, 5, 5, "\treturn false\n"},
		"the line had no indent":   {goFile, 3, 3, "func f(tok string) bool {\n"},
		"a blank line":             {goFile, 7, 7, "\n"},
		"a deletion":               {goFile, 7, 7, ""},
		"a range outside the file": {goFile, 40, 40, "x\n"},
	} {
		if got := keepIndent(tc.content, tc.start, tc.end, tc.text); got != tc.text {
			t.Errorf("%s: keepIndent = %q, want it unchanged (%q)", name, got, tc.text)
		}
	}
}

func TestKeepingTheIndentOfSpacesAndOfCRLFLinesAddsNothingElse(t *testing.T) {
	py := "def f(x):\r\n    if x:\r\n        return 1\r\n"
	if got, want := keepIndent(py, 3, 3, "return 2\r\n"), "        return 2\r\n"; got != want {
		t.Errorf("keepIndent = %q, want %q", got, want)
	}
}

func TestAGoFileThatWasFormattedAndIsNotAfterTheEditIsRefusedAndOneThatWasNotIsNot(t *testing.T) {
	g := DefaultGuards()
	broken := strings.Replace(goFile, "\treturn len(tok) > 3", "return len(tok) > 3", 1)
	if v := g.Check(map[string]string{"p/f.go": goFile}, map[string]string{"p/f.go": broken}); v == nil || v.Guard != "format" {
		t.Errorf("an unformatted Go file after a formatted one = %v, want the format guard", v)
	}
	if v := g.Check(map[string]string{"p/f.go": goFile}, map[string]string{"p/f.go": strings.Replace(goFile, "> 3", ">= 3", 1)}); v != nil {
		t.Errorf("a formatted edit was refused: %v", v)
	}
	// A file that was already unformatted is not made the edit's problem.
	if v := g.Check(map[string]string{"p/f.go": broken}, map[string]string{"p/f.go": strings.Replace(broken, "> 3", ">= 3", 1)}); v != nil {
		t.Errorf("an edit to a file that was unformatted already was refused: %v", v)
	}
	// Only Go is checked: the same text in another language is no business of this guard.
	if v := g.Check(map[string]string{"p/f.txt": goFile}, map[string]string{"p/f.txt": broken}); v != nil {
		t.Errorf("a text file was held to gofmt: %v", v)
	}
}

func TestAGoFileThatNoLongerParsesIsRefusedByTheFormatGuard(t *testing.T) {
	g := DefaultGuards()
	v := g.Check(map[string]string{"p/f.go": goFile}, map[string]string{"p/f.go": goFile + "func ("})
	if v == nil || v.Guard != "format" || !strings.Contains(v.Why, "does not parse") {
		t.Errorf("a Go file that does not parse = %v, want the format guard saying so", v)
	}
}

func TestASuggestionWithNoIndentIsProposedWithTheIndentOfTheLineItReplacedInAWholePass(t *testing.T) {
	w := &world{files: map[string]string{"p/f.go": goFile}}
	rep := run(t, w, Policy{}, suggest("p/f.go", 7, "return len(tok) >= 3"))
	want := strings.Replace(goFile, "> 3", ">= 3", 1)
	if rep.Outcome != Proposed || rep.Edits["p/f.go"] != want {
		t.Errorf("outcome %v, edits %q, want the line indented as before: %q", rep.Outcome, rep.Edits["p/f.go"], want)
	}
}

func TestASuggestionThatLeavesAFormattedGoFileUnformattedIsNotProposedAndSaysWhy(t *testing.T) {
	w := &world{files: map[string]string{"p/f.go": goFile}}
	// The tab is kept, so the indentation is right, and the spacing is not gofmt's.
	rep := run(t, w, Policy{}, suggest("p/f.go", 7, "\treturn   len(tok) >= 3"))
	if rep.Outcome == Proposed || len(rep.Edits) != 0 {
		t.Fatalf("an unformatted Go file was proposed: %+v", rep)
	}
	if len(rep.Unfixed) != 1 || !strings.Contains(rep.Unfixed[0].Reason, "format") {
		t.Errorf("unfixed = %+v, want the format guard named", rep.Unfixed)
	}
}
