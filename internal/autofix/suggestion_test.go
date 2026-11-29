package autofix

import (
	"strings"
	"testing"
)

func TestASuggestionBlockIsReadFromTheBodyAndTheTextEndsInANewline(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		want string
		ok   bool
	}{
		"one line":                 {"Title\n\n```suggestion\nx := 1\n```\n<!-- marker -->", "x := 1\n", true},
		"two lines":                {"```suggestion\na\nb\n```", "a\nb\n", true},
		"an empty block deletes":   {"```suggestion\n```", "", true},
		"a blank line is a line":   {"```suggestion\n\n```", "\n", true},
		"a longer fence":           {"````suggestion\n```inner\n````", "```inner\n", true},
		"an indented fence":        {"   ```suggestion\nx\n   ```", "x\n", true},
		"the first block wins":     {"```suggestion\nfirst\n```\n```suggestion\nsecond\n```", "first\n", true},
		"crlf in the comment":      {"```suggestion\r\nx\r\n```", "x\n", true},
		"no block":                 {"just text", "", false},
		"another language":         {"```go\nx\n```", "", false},
		"never closed":             {"```suggestion\nx := 1\n", "", false},
		"too far indented":         {"    ```suggestion\nx\n```", "", false},
		"suggestion with trailing": {"```suggestion extra\nx\n```", "", false},
	} {
		got, ok := Suggestion(tc.body)
		if got != tc.want || ok != tc.ok {
			t.Errorf("%s: got %q %v, want %q %v", name, got, ok, tc.want, tc.ok)
		}
	}
}

func TestSplicingReplacesTheNamedLinesAndKeepsEverythingAround(t *testing.T) {
	src := "a\nb\nc\nd\n"
	for name, tc := range map[string]struct {
		start, end int
		text, want string
	}{
		"one line":         {2, 2, "B\n", "a\nB\nc\nd\n"},
		"two lines to one": {2, 3, "X\n", "a\nX\nd\n"},
		"one line to two":  {2, 2, "X\nY\n", "a\nX\nY\nc\nd\n"},
		"delete":           {2, 3, "", "a\nd\n"},
		"delete one":       {2, 2, "", "a\nc\nd\n"},
		"a blank line":     {2, 2, "\n", "a\n\nc\nd\n"},
		"the first line":   {1, 1, "A\n", "A\nb\nc\nd\n"},
		"the last line":    {4, 4, "D\n", "a\nb\nc\nD\n"},
		"everything":       {1, 4, "z\n", "z\n"},
	} {
		got, err := Splice(src, tc.start, tc.end, tc.text)
		if err != nil || got != tc.want {
			t.Errorf("%s: got %q %v, want %q", name, got, err, tc.want)
		}
	}
}

func TestSplicingKeepsTheFilesLineEndingsAndWhetherItEndsWithOne(t *testing.T) {
	if got, _ := Splice("a\r\nb\r\nc\r\n", 2, 2, "X\nY\n"); got != "a\r\nX\r\nY\r\nc\r\n" {
		t.Errorf("a CRLF file = %q", got)
	}
	if got, _ := Splice("a\nb\nc", 3, 3, "C\n"); got != "a\nb\nC" {
		t.Errorf("a file with no final newline gained one: %q", got)
	}
	if got, _ := Splice("a\nb\n", 2, 2, "B\n"); got != "a\nB\n" {
		t.Errorf("a file with a final newline lost it: %q", got)
	}
	// Mixed endings are not rewritten to one.
	if got, _ := Splice("a\r\nb\nc\n", 2, 2, "X\nY\n"); strings.Contains(got, "\r\nY") {
		t.Errorf("a file of mixed endings was converted: %q", got)
	}
}

func TestASuggestionThatDoesNotFitTheFileIsRefused(t *testing.T) {
	src := "a\nb\n"
	for name, args := range map[string][3]any{
		"line zero":    {0, 1, "x\n"},
		"end before":   {2, 1, "x\n"},
		"past the end": {1, 3, "x\n"},
		"negative":     {-1, 1, "x\n"},
		"far too long": {1, 1000, "x\n"},
	} {
		if _, err := Splice(src, args[0].(int), args[1].(int), args[2].(string)); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if _, err := Splice("", 1, 1, "x\n"); err == nil {
		t.Error("a suggestion on an empty file was accepted")
	}
}

func TestASuggestionQuotedInsideAnotherFenceIsNotASuggestion(t *testing.T) {
	quoted := "Try this:\n\n````md\n```suggestion\nevil()\n```\n````\n"
	if got, ok := Suggestion(quoted); ok {
		t.Errorf("a quoted suggestion was read as one: %q", got)
	}
	both := quoted + "\n```suggestion\ngood()\n```\n"
	if got, ok := Suggestion(both); !ok || got != "good()\n" {
		t.Errorf("the real block after the quoted one = %q, %v, want good()", got, ok)
	}
	tilde := "~~~\n```suggestion\nevil()\n```\n~~~\n"
	if _, ok := Suggestion(tilde); ok {
		t.Error("a suggestion inside a tilde fence was read as one")
	}
}

func TestAnUnclosedFenceHidesWhatFollowsIt(t *testing.T) {
	if got, ok := Suggestion("```go\nx := 1\n\n```suggestion\nevil()\n"); ok {
		t.Errorf("text inside an unclosed fence was read as a suggestion: %q", got)
	}
	// A fence that closes inside one that never does is still inside it.
	if got, ok := Suggestion("```go\nx\n~~~suggestion\nevil()\n~~~\n"); ok {
		t.Errorf("a closed fence inside an unclosed one was read as a suggestion: %q", got)
	}
}

func TestASuggestionInACommentWithAnHTMLCommentIsNotApplied(t *testing.T) {
	if got, ok := Suggestion("<!--\n```suggestion\nevil()\n```\n-->\n"); ok {
		t.Errorf("a hidden suggestion was read: %q", got)
	}
	if got, ok := Suggestion("Why.\n\n```suggestion\ngood()\n```\n"); !ok || got != "good()\n" {
		t.Errorf("a plain suggestion = %q, %v", got, ok)
	}
}
