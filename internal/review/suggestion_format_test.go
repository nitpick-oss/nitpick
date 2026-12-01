package review

import (
	"context"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/diff"
	"github.com/nitpick-oss/nitpick/internal/vcs"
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
		"\tx:=1", // spacing gofmt would change, so the edit is not what made it unformatted
	)
	cases := map[string]Finding{
		// The replaced line is formatted, so only the replacement's own parse decides.
		"a replacement that does not parse as a fragment": goFinding(2, 0, "\t} else {"),
		"replaced lines that do not parse as a fragment":  goFinding(1, 0, "\tx:=1"),
		"lines that were not formatted before":            goFinding(3, 0, "\ty:=2"),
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

// gofmt aligns neighbours and puts labels one level out, and a fragment sees neither, so a
// correct suggestion in these shapes reads as unformatted. Each is formatted as a whole file.
func TestACorrectGoSuggestionThatOnlyAFragmentViewReadsAsUnformattedIsNotHeld(t *testing.T) {
	cases := map[string]struct{ before, suggestion string }{
		"a constant added to an aligned block":        {"\tBcdef = 2", "\tBcdef = 2\n\tC     = 3"},
		"a constant aligned by exactly two spaces":    {"\tAb = 1", "\tAb = 1\n\tC  = 2"},
		"a trailing comment aligned with a neighbour": {"\ta := 1", "\ta := 1      // x"},
		"a labeled loop at the depth of its function": {"\tx := 1", "outer:\n\tfor {\n\t\tbreak outer\n\t}"},
		"a labeled loop one level in":                 {"\tx := 1", "\touter:\n\t\tfor {\n\t\t\tbreak outer\n\t\t}"},
	}
	for name, c := range cases {
		got := holdUnformattedGo([]Finding{goFinding(1, 0, c.suggestion)}, hunk("app.go", c.before))
		if got[0].FormatHeld {
			t.Errorf("held %s, which gofmt accepts in a whole file", name)
		}
	}
}

// The hold has to run after validateSuggestions, which sets FixValidated, or a held range is
// anchored as one and the forge is asked to apply it.
func TestAHeldMultiLineSuggestionIsPublishedAsOneLineAndNotARange(t *testing.T) {
	f := goFinding(4, 5, "\tif err != nil {\n\treturn err\n\t}\n\tdefer resp.Body.Close()")
	model := &scriptedLLM{byPrompt: map[string]string{
		"triaging findings":            mustJSON(t, TriageResult{Summary: "s", Verdicts: verdictsFor([]Finding{f})}),
		"Review the following changes": mustJSON(t, Result{Findings: []Finding{f}}),
	}}
	provider := &stubProvider{diff: engineDiff}
	if _, err := newEngine(t, model, provider, func(c *config.Config) { c.Review.MinSeverity = config.SeverityNit }).Review(context.Background(), vcs.Ref{}); err != nil {
		t.Fatal(err)
	}
	for _, c := range provider.published.Comments {
		if strings.Contains(c.Body, "Change it") {
			if c.StartLine != 0 || c.Line != 4 {
				t.Errorf("a held suggestion is anchored as lines %d to %d, want line 4 alone", c.StartLine, c.Line)
			}
			return
		}
	}
	t.Fatal("no comment was published")
}
