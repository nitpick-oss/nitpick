package slop

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSourceScannerHandlesBackticksBlockCommentsDocstringsAndInlineCode(t *testing.T) {
	// Odd backtick in a block comment or trailing comment must not silence the rest of the file.
	goSrc := "package a\n/* see `foo */\n// Sure! Here's a tell.\nx := 1 // note `bar\n// Another \u2014 em dash.\n"
	got := Scan("a.go", goSrc)
	if !strings.Contains(rules(got), "chat-prose") || !strings.Contains(rules(got), "em-dash") {
		t.Errorf("backtick in block/trailing comment silenced tells: %+v", got)
	}

	// Standard /* ... */ continuation lines without leading * and Python multi-line docstrings are scanned.
	cBlock := "package a\n/*\nSure! Here's a comment without a star.\n*/\n"
	if got := Scan("b.go", cBlock); !strings.Contains(rules(got), "chat-prose") {
		t.Errorf("block comment continuation without * missed: %+v", got)
	}
	pyDoc := "def f():\n    \"\"\"\n    Intro.\n    Sure! Here's a docstring tell.\n    \"\"\"\n    return 1\n"
	if got := Scan("c.py", pyDoc); !strings.Contains(rules(got), "chat-prose") {
		t.Errorf("Python multi-line docstring tell missed: %+v", got)
	}

	// String literal or // comment containing "/*" must not turn subsequent *T pointer fields into comments.
	ptrSrc := "package a\nconst glob = \"a/*\"\ntype S struct {\n\t*T // fine\n}\n"
	if got := Scan("d.go", ptrSrc); len(got) != 0 {
		t.Errorf("string containing /* corrupted block comment state: %+v", got)
	}

	// Inline backticked code inside source comments must not trigger prose tells.
	inlineSrc := "package a\n// Set `seamless` and `fn() -> T` with SQL `AND NOT` and `—`.\nvar x = 1\n"
	if got := Scan("e.go", inlineSrc); len(got) != 0 {
		t.Errorf("inline code inside source comment triggered tells: %+v", got)
	}
}

func TestCommentPrefixesUnlistedTypesDeclLengthRestatesAndUTF8Excerpt(t *testing.T) {
	// Rust doc comments (/// and //!) strip all leading slashes so start-anchored summary-opener fires.
	rs := "/// Overall, this works.\nfn f() {}\n"
	if got := Scan("lib.rs", rs); !strings.Contains(rules(got), "summary-opener") {
		t.Errorf("Rust /// doc comment missed summary-opener: %+v", got)
	}
	// Unlisted file types like .json must not be scanned as C-style comments.
	if got := Scan("data.json", `{"url": "// Sure! Here's not a comment"}`); len(got) != 0 {
		t.Errorf("JSON file scanned as comments: %+v", got)
	}
	// Single-line braced declaration has length 1, so an 8-line doc comment is oversized.
	doc := strings.Repeat("// line explaining things.\n", 8) + "func Add(a, b int) int { return a + b }\nfunc Other() {\n\ta := 1\n\t_ = a\n}\n"
	if got := Scan("f.go", doc); !strings.Contains(rules(got), "oversized-doc-comment") {
		t.Errorf("single-line braced decl missed oversized-doc-comment: %+v", got)
	}
	// restates must match whole identifier words, not substrings like "not" in "notary" or "all" in "call".
	if restates("not all routes use this", "callRouter(notary, fallback)") {
		t.Error("restates false-matched short words as substrings inside unrelated identifiers")
	}
	// Excerpt around multi-byte UTF-8 punctuation must always remain valid UTF-8.
	line := strings.Repeat("é", 40) + " — " + strings.Repeat("é", 40)
	e := excerpt(line, strings.Index(line, "—"))
	if !utf8.ValidString(e) {
		t.Errorf("excerpt produced invalid UTF-8: %q", e)
	}
	// Second en-dash separator and second triplet on the same line must still fire.
	md := "Range 0.21 – 0.38 – which is high.\nRuns golangci-lint, ruff, and semgrep; fast, reliable, and secure.\n"
	got := Scan("notes.md", md)
	if !strings.Contains(rules(got), "en-dash-separator") || !strings.Contains(rules(got), "triplet-rhythm") {
		t.Errorf("second match on line missed: %+v", got)
	}
	// Sentence-ending period before en-dash must not be treated as a numeric range.
	if got := Scan("notes.md", "The limit applies. – $5 is the cap.\n"); !strings.Contains(rules(got), "en-dash-separator") {
		t.Errorf("period before en-dash misclassified as numeric range: %+v", got)
	}
}
