package md

import (
	"strings"
	"testing"
)

func TestTextEscapesHTMLOnceAndKeepsTheAuthorsMarkdown(t *testing.T) {
	for in, want := range map[string]string{
		"plain":                 "plain",
		"x < y && z > w":        "x &lt; y &amp;&amp; z &gt; w",
		"use `foo()` here":      "use `foo()` here", // a code span in a title stays one
		"  a \n\t b  ":          "a b",
		`it's "quoted"`:         "it&#39;s &#34;quoted&#34;",
		"<img src=x onerror=y>": "&lt;img src=x onerror=y&gt;",
		"&amp;":                 "&amp;amp;", // an entity the author typed is text, and is shown as typed
		"":                      "",
	} {
		if got := Text(in); got != want {
			t.Errorf("Text(%q) = %q, want %q", in, got, want)
		}
	}
	// The mistake this package exists to stop: text escaped by one caller and again by the next.
	once := Text("x < y")
	if twice := Text(once); twice == once {
		t.Errorf("escaping a second time changed nothing, so a double escape cannot be told from one: %q", once)
	}
}

func TestLiteralShowsTextAsTypedAndCannotStartMarkup(t *testing.T) {
	for in, want := range map[string]string{
		"plain":                       "plain",
		"x < y && z > w":              "x &lt; y &amp;&amp; z &gt; w",
		`a\](https://evil.example/x)`: `a\\\](https://evil.example/x)`, // a bracket cannot close the text
		"a|b":                         `a\|b`,
		`a\|b`:                        `a\\\|b`,
		"`x`":                         "\\`x\\`",
		"*bold* _it_ ~~s~~":           `\*bold\* \_it\_ \~\~s\~\~`,
		"[x](y)":                      `\[x\](y)`,
		"<b>x</b>":                    "&lt;b&gt;x&lt;/b&gt;",
		"  two\nlines ":               "two lines",
		"&amp;":                       "&amp;amp;",
		"":                            "",
	} {
		if got := Literal(in); got != want {
			t.Errorf("Literal(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCodeShowsTextAsWrittenAndKeepsABacktickByOpeningWithMore(t *testing.T) {
	for in, want := range map[string]string{
		"internal/a.go:7": "`internal/a.go:7`",
		"dir/a&b|c.go:7":  "`dir/a&b|c.go:7`", // an entity would be shown as written, so there is none
		"a<b>c":           "`a<b>c`",
		`dir\sub\f.go`:    "`dir\\sub\\f.go`",
		"a`b":             "``a`b``",
		"a``b":            "```a``b```",
		"`x`":             "`` `x` ``", // begins and ends with one, so it is padded
		"`x":              "`` `x ``",
		"x`":              "`` x` ``",
		"my dir/a  b.go":  "`my dir/a  b.go`", // two spaces are two spaces: it is a different file
		"tab\there":       "`tab\there`",
		"two\nlines":      "`two lines`",
		"x\r\ny":          "`x y`", // one line break is one space
		" lead":           "` lead`",
		" both ":          "`  both  `",
		" x`":             "``  x` ``", // a leading space and a trailing backtick: one pad each end, one stripped each end, so both survive
		"` x":             "`` ` x ``",
		" `x` ":           "``  `x`  ``", // a span that begins and ends with a space would lose one of each

		"ünï/ö.go": "`ünï/ö.go`",
		"  ":       "", // nothing to show is not a span
		"":         "",
	} {
		if got := Code(in); got != want {
			t.Errorf("Code(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCodeCellEscapesAPipeAndOnlyAPipe(t *testing.T) {
	for in, want := range map[string]string{
		"a|b.go":        "`a\\|b.go`",
		`a\|b.go`:       "`a\\\\|b.go`", // the backslash is the path's own, and the pipe still needs its escape
		"a&b.go":        "`a&b.go`",
		"a`b|c":         "``a`b\\|c``",
		`a\b|c.go`:      "`a\\b\\|c.go`", // a backslash that is not next to the pipe is left alone
		`a\\|b`:         "`a\\\\\\|b`",   // two backslashes then a pipe: the pipe gets its own escape, the path keeps both
		"plain/path.go": "`plain/path.go`",
		"":              "",
	} {
		if got := CodeCell(in); got != want {
			t.Errorf("CodeCell(%q) = %q, want %q", in, got, want)
		}
	}
}

// A code span with a pipe must not end the table cell it is in. GitHub's table parser reads a
// pipe as text when a backslash comes right before it, whatever precedes that backslash, which
// is not the rule of an escape inside a paragraph, so it is the rule counted here.
func TestACodeCellAndALiteralNeverAddACellBoundary(t *testing.T) {
	boundaries := func(row string) int {
		n := 0
		for i := 0; i < len(row); i++ {
			if row[i] == '|' && (i == 0 || row[i-1] != '\\') {
				n++
			}
		}
		return n
	}
	for _, in := range []string{"a|b", `a\|b`, "a||b", "|", "a|`|`|b", `\\|`} {
		for name, cell := range map[string]string{"Literal": Literal(in), "CodeCell": CodeCell(in)} {
			if row := "| " + cell + " | y |"; boundaries(row) != 3 {
				t.Errorf("%s(%q) makes %d cell boundaries in %q, want 3", name, in, boundaries(row), row)
			}
		}
	}
	// Rule 9: the same counter must see a pipe that was not escaped, or it counts nothing.
	if boundaries("| a|b | y |") != 4 {
		t.Fatal("the counter does not notice an unescaped pipe")
	}
}

func TestNoHelperLetsMarkupThroughUnescaped(t *testing.T) {
	hostile := []string{"<script>alert(1)</script>", `"><img src=x onerror=y>`, "<a href=x>", "</details>", "<!-- c -->"}
	for _, in := range hostile {
		for name, out := range map[string]string{"Text": Text(in), "Literal": Literal(in)} {
			if strings.ContainsAny(out, "<>") {
				t.Errorf("%s(%q) = %q still holds a tag character", name, in, out)
			}
		}
	}
}

// A marker at the start of the text would turn the line it is put on into a heading, a bullet or
// a numbered item, and the marker would be eaten. Only the start matters: in the middle of a line
// the same characters are text, and escaping them there would clutter every value for nothing.
func TestLiteralEscapesABlockMarkerAtTheStartAndNowhereElse(t *testing.T) {
	for in, want := range map[string]string{
		"- old call":     `\- old call`,
		"# heading":      `\# heading`,
		"+ plus":         `\+ plus`,
		"=== rule":       `\=== rule`,
		"1. one":         `1\. one`,
		"12) twelve":     `12\) twelve`,
		"> quote":        "&gt; quote", // an entity is not a quote marker
		"-":              `\-`,
		"a - b # c 1. d": "a - b # c 1. d",
		"2024-01-01":     "2024-01-01",
		"5 apples":       "5 apples",
		"1.5 seconds":    `1\.5 seconds`, // begins like a numbered item, so it is escaped, and shown the same
		"  - indented":   `\- indented`,  // flattening takes the indent, so the dash begins the line
	} {
		if got := Literal(in); got != want {
			t.Errorf("Literal(%q) = %q, want %q", in, got, want)
		}
	}
}

// A summary line parses no Markdown, so HTML adds no backslash: a file named a_b.go or
// 0001.init.sql must read as it is on disk. A tag is escaped, and a mention is broken.
func TestHTMLEscapesMarkupAndAMentionAndAddsNoBackslash(t *testing.T) {
	for in, want := range map[string]string{
		"a_b.go":           "a_b.go",
		"0001.init.sql":    "0001.init.sql",
		"-x.go":            "-x.go",
		"<img src=x>":      "&lt;img src=x&gt;",
		"[x](http://e)":    "[x](http://e)",
		"a\nb  c":          "a b c",
		"hi @octocat":      "hi @\u200boctocat",
		`say "hi" & 'bye'`: "say &#34;hi&#34; &amp; &#39;bye&#39;",
		"":                 "",
	} {
		if got := HTML(in); got != want {
			t.Errorf("HTML(%q) = %q, want %q", in, got, want)
		}
	}
}
