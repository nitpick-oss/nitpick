package review

import (
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/diff"
)

func goFinding(line, end int, suggestion string) Finding {
	return Finding{Path: "app.go", Line: line, FixEndLine: end, Severity: "error", Class: "correctness", Title: "Change it", Suggestion: suggestion}
}

func TestAGoSuggestionThatGofmtWouldRewriteIsDescribedAndNotOfferedAsOneClick(t *testing.T) {
	// Line 4 of the stub diff is "\tresp, _ := http.Get(...)", which gofmt leaves alone.
	body := publishedBodyFor(t, "Change it", goFinding(4, 0, "\tresp,_ :=http.Get(\"http://x\")"))
	if strings.Contains(body, "```suggestion") {
		t.Errorf("a one-line suggestion gofmt would rewrite is offered as one click:\n%s", body)
	}
	for _, want := range []string{"**Suggested change**", "resp,_ :=http.Get", "gofmt would write it differently"} {
		if !strings.Contains(body, want) {
			t.Errorf("the described change does not contain %q:\n%s", want, body)
		}
	}
}

func TestAMultiLineGoSuggestionWithTheWrongInnerIndentationIsDescribedAndNotOfferedAsOneClick(t *testing.T) {
	// Lines 4 and 5 of the stub diff are formatted; the replacement puts the if body at its own depth.
	body := publishedBodyFor(t, "Change it", goFinding(4, 5, "\tif err != nil {\n\treturn err\n\t}\n\tdefer resp.Body.Close()"))
	if strings.Contains(body, "```suggestion") {
		t.Errorf("a multi-line suggestion with a body at the wrong depth is offered as one click:\n%s", body)
	}
	if !strings.Contains(body, "gofmt would write it differently") {
		t.Errorf("the described change does not say why it is not one click:\n%s", body)
	}
}

// A hold that fires on everything is as useless as none, and looks the same from the one
// case that trips it.
func TestAGoSuggestionThatGofmtLeavesAloneIsStillOfferedAsOneClick(t *testing.T) {
	body := publishedBodyFor(t, "Change it", goFinding(7, 0, "return err"))
	if !strings.Contains(body, "```suggestion\n\treturn err\n```") {
		t.Errorf("a formatted suggestion lost its one click:\n%s", body)
	}
	if strings.Contains(body, "gofmt would write it differently") {
		t.Errorf("a formatted suggestion is blamed:\n%s", body)
	}
}

func TestASuggestionOnAFileThatIsNotGoIsNeverHeldForFormatting(t *testing.T) {
	body := publishedBodyForDiff(t, "Change it", Finding{Path: "app.txt", Line: 4, Severity: "error", Class: "correctness", Title: "Change it",
		Suggestion: "\tresp,_ :=http.Get(\"http://x\")"}, strings.ReplaceAll(engineDiff, "app.go", "app.txt"))
	if strings.Contains(body, "gofmt") {
		t.Errorf("gofmt was applied to a file that is not Go:\n%s", body)
	}
}

func hunk(path string, lines ...string) diff.Files {
	h := diff.Hunk{NewStart: 1, NewLines: len(lines)}
	for i, l := range lines {
		h.Lines = append(h.Lines, diff.Line{Kind: diff.LineContext, NewLine: i + 1, Content: l})
	}
	return diff.Files{{Path: path, Hunks: []diff.Hunk{h}}}
}

func TestAGoSuggestionIsNotHeldWhenGofmtCannotDecideOrTheLinesWereNotFormattedBefore(t *testing.T) {
	files := hunk("app.go",
		"\tcase 1:", // a clause does not parse as a fragment
		"\treturn 1",
		"\ta := 1   // c", // aligned with the next line's comment, so it fails as a fragment already
		"\tbbbbb := 2 // d",
	)
	cases := map[string]Finding{
		// The replaced line is formatted, so only the replacement's own parse decides.
		"a replacement that does not parse as a fragment": goFinding(2, 0, "\t} else {"),
		"lines that were not formatted before":            goFinding(3, 0, "\ta := 10  // c"),
		"lines the diff does not show":                    goFinding(3, 9, "\tx:=1"),
	}
	for name, f := range cases {
		got := holdUnformattedGo([]Finding{f}, files)
		if got[0].FormatHeld {
			t.Errorf("held for %s, where nothing says the edit is what broke the formatting", name)
		}
	}
}

// The range of a held suggestion is not one the forge may apply, so it is not anchored as one.
func TestAHeldMultiLineSuggestionIsNoLongerAValidatedRange(t *testing.T) {
	files := hunk("app.go", "\ta := 1", "\tb := 2")
	f := goFinding(1, 2, "\ta:=1\n\tb := 2")
	f.FixValidated = true
	got := holdUnformattedGo([]Finding{f}, files)[0]
	if !got.FormatHeld || got.FixValidated {
		t.Errorf("held = %v, validated = %v, want a held suggestion that is not a validated range", got.FormatHeld, got.FixValidated)
	}
}
