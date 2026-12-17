package vcs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// publishCapturing publishes through a fake server and returns what it was sent
// and the web base the provider derived, which is the fake's own address.
func publishCapturing(t *testing.T, review Review) (capturedReview, string) {
	t.Helper()
	var captured capturedReview
	gh := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&captured)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 1})
	})
	if err := gh.PublishReview(context.Background(), testRef(), review); err != nil {
		t.Fatalf("PublishReview: %v", err)
	}
	return captured, gh.webBase()
}

// github.com serves its API from api.github.com and its pages from github.com.
// An Enterprise server serves both from one host, which the other tests cover
// through the fake.
func TestTheWebBaseOfGitHubDotComIsNotTheAPIHost(t *testing.T) {
	gh, err := NewGitHub(GitHubOptions{Token: "t"})
	if err != nil {
		t.Fatalf("NewGitHub: %v", err)
	}
	if got := gh.webBase(); got != "https://github.com" {
		t.Errorf("webBase() = %q, want https://github.com", got)
	}
}

// The link has to land on the line of the file the comment is on. Anything
// else sends a reader to the top of a different diff.
func TestTheSummaryLinksEachFindingToItsLineInTheDiff(t *testing.T) {
	got, base := publishCapturing(t, Review{
		Summary: "Walkthrough.",
		Comments: []Comment{
			{Path: "pkg/a.go", Line: 12, Side: SideRight, Severity: "error", Title: "Nil map write", Body: "x"},
			{Path: "pkg/b.go", Line: 3, Side: SideLeft, Severity: "nit", Title: "Old name", Body: "y"},
		},
	})

	sum := func(p string) string { h := sha256.Sum256([]byte(p)); return hex.EncodeToString(h[:]) }
	for _, want := range []string{
		"[Nil map write](" + base + "/o/r/pull/7/files#diff-" + sum("pkg/a.go") + "R12)",
		"[Old name](" + base + "/o/r/pull/7/files#diff-" + sum("pkg/b.go") + "L3)",
		"| Error |", "| Nit |", "Findings (2)",
	} {
		if !strings.Contains(got.Body, want) {
			t.Errorf("summary lacks %q:\n%s", want, got.Body)
		}
	}
}

// Only what was posted is listed. An index entry for a comment cut by the cap
// points at a thread that does not exist.
func TestTheIndexListsOnlyTheCommentsThatWerePosted(t *testing.T) {
	var comments []Comment
	for i := range maxCommentsPerReview + 5 {
		comments = append(comments, Comment{Path: "a.go", Line: i + 1, Title: fmt.Sprintf("T%d", i+1), Body: "b"})
	}
	got, base := publishCapturing(t, Review{Summary: "s", Comments: comments})

	if n := strings.Count(got.Body, "]("+base+"/o/r/pull/7/files#diff-"); n != maxCommentsPerReview {
		t.Fatalf("index has %d links, want %d", n, maxCommentsPerReview)
	}
	if strings.Contains(got.Body, fmt.Sprintf("[T%d]", maxCommentsPerReview+1)) {
		t.Error("the index lists a comment the cap dropped")
	}
}

// A model-written title is link text. A bracket, a newline or markup in it must
// not close the link, start a new line of the list, or render as live HTML.
func TestAFindingTitleCannotBreakOutOfItsIndexLine(t *testing.T) {
	got, _ := publishCapturing(t, Review{
		Summary: "s",
		Comments: []Comment{{
			Path: "a.go", Line: 1, Body: "b",
			Title: "x](https://evil.example) <img src=y onerror=z>\n- [injected](https://evil.example)",
		}},
	})

	if strings.Contains(got.Body, "<img") {
		t.Errorf("markup in a title rendered live:\n%s", got.Body)
	}
	if n := strings.Count(got.Body, "\n| "); n != 2 {
		t.Errorf("a title made %d table rows with its header, want 2:\n%s", n, got.Body)
	}
	if strings.Contains(got.Body, "x](https://evil") {
		t.Errorf("a title closed its own link:\n%s", got.Body)
	}
}

// The empty path, for the right reason: with nothing posted there is nothing
// to index, and a summary that grew an empty block would say otherwise.
func TestAReviewWithNoCommentsHasNoIndex(t *testing.T) {
	got, _ := publishCapturing(t, Review{Summary: "Nothing found."})
	if strings.Contains(got.Body, "Findings (") {
		t.Errorf("an empty review has an index:\n%s", got.Body)
	}
}

// A summary already at its limit goes without the index rather than with a cut
// one. A cut block would end inside <details> and swallow the markers after it.
func TestASummaryAtItsLimitGoesWithoutTheIndexNotWithACutOne(t *testing.T) {
	got, _ := publishCapturing(t, Review{
		Summary:  strings.Repeat("x", maxSummaryBytes*2),
		Comments: []Comment{{Path: "a.go", Line: 1, Title: "T", Body: "b"}},
	})

	if strings.Contains(got.Body, "<details>") {
		t.Errorf("an index was added to a summary with no room:\n%.300s", got.Body)
	}
	if !strings.Contains(got.Body, DefaultBotMarker) {
		t.Error("the bot marker was lost")
	}
	if len(got.Body) > maxSummaryBytes {
		t.Errorf("body is %d bytes, over the limit %d", len(got.Body), maxSummaryBytes)
	}
}

// The index has an off switch, and the zero value keeps it on: a Review built
// without the field must behave as it did before the field existed.
func TestOmitIndexRemovesTheIndexAndTheZeroValueKeepsIt(t *testing.T) {
	r := Review{Summary: "s", Comments: []Comment{{Path: "a.go", Line: 1, Title: "T", Body: "b"}}}

	if got, _ := publishCapturing(t, r); !strings.Contains(got.Body, "Findings (") {
		t.Fatalf("the zero value dropped the index:\n%s", got.Body)
	}
	r.OmitIndex = true
	if got, _ := publishCapturing(t, r); strings.Contains(got.Body, "Findings (") {
		t.Errorf("OmitIndex left the index in:\n%s", got.Body)
	}
}

// The list is part of the review and the footer is its signature, so the list
// goes above it. Appended after, the signature ended up in the middle.
func TestTheIndexSitsAboveTheSummaryFooter(t *testing.T) {
	got, _ := publishCapturing(t, Review{
		Summary:  "Read 1 changed file.\n\n" + SummaryFooter,
		Comments: []Comment{{Path: "a.go", Line: 1, Title: "T", Body: "b"}},
	})
	list, foot := strings.Index(got.Body, "Findings (1)"), strings.Index(got.Body, SummaryFooter)
	if list < 0 || foot < 0 || list > foot {
		t.Errorf("the list is not above the footer (list %d, footer %d):\n%s", list, foot, got.Body)
	}
	if strings.Count(got.Body, SummaryFooter) != 1 {
		t.Errorf("the footer was duplicated or lost:\n%s", got.Body)
	}
}

// A pipe in a title or a path would end its cell and shift every cell after it.
func TestAPipeInATitleOrPathCannotSplitATableRow(t *testing.T) {
	got, _ := publishCapturing(t, Review{
		Summary:  "s",
		Comments: []Comment{{Path: "a|b.go", Line: 1, Title: "x | y", Mark: "Er|ror", Body: "b"}},
	})
	for _, line := range strings.Split(got.Body, "\n") {
		if strings.Contains(line, "x \\| y") {
			if n := strings.Count(strings.ReplaceAll(line, `\|`, ""), "|"); n != 4 {
				t.Errorf("the row has %d unescaped pipes, want 4: %s", n, line)
			}
			return
		}
	}
	t.Errorf("no row for the finding:\n%s", got.Body)
}

// Up to the limit the table is open, because it is the part a reader came for.
// Past it the table collapses so the rest of the summary stays on screen.
func TestALongListCollapsesAndAShortOneDoesNot(t *testing.T) {
	make := func(n int) Review {
		var c []Comment
		for i := range n {
			c = append(c, Comment{Path: "a.go", Line: i + 1, Title: fmt.Sprintf("T%d", i), Body: "b"})
		}
		return Review{Summary: "s", Comments: c}
	}
	short, _ := publishCapturing(t, make(maxTableRows))
	long, _ := publishCapturing(t, make(maxTableRows+1))

	if strings.Contains(short.Body, "<summary><b>Findings") {
		t.Errorf("%d findings were collapsed:\n%s", maxTableRows, short.Body)
	}
	if !strings.Contains(long.Body, "<summary><b>Findings ("+fmt.Sprint(maxTableRows+1)+")</b></summary>") ||
		!strings.Contains(long.Body, "</details>") {
		t.Errorf("%d findings were not collapsed:\n%s", maxTableRows+1, long.Body)
	}
}

// The mark the renderer chose is what the table shows, so a badge image or an
// emoji chip appears in the Severity column, and the name is the fallback.
func TestTheTableShowsTheMarkTheRendererChose(t *testing.T) {
	got, _ := publishCapturing(t, Review{
		Summary:  "s",
		Comments: []Comment{{Path: "a.go", Line: 1, Title: "T", Severity: "error", Mark: "🟠 Error", Body: "b"}},
	})
	if !strings.Contains(got.Body, "| 🟠 Error | [T](") {
		t.Errorf("the mark is not in the Severity column:\n%s", got.Body)
	}
}

// The Severity and Where columns are centered and the finding is left-aligned,
// which is what makes a badge image and a short location read as a column. The
// footer is centered with the header above it.
func TestTheTableCentersItsSeverityAndWhereColumns(t *testing.T) {
	got, _ := publishCapturing(t, Review{
		Summary:  "s\n\n" + SummaryFooter,
		Comments: []Comment{{Path: "a.go", Line: 1, Title: "T", Body: "b"}},
	})
	if !strings.Contains(got.Body, "\n|:-:|:--|:-:|\n") {
		t.Errorf("the table is not centered on Severity and Where:\n%s", got.Body)
	}
	if !strings.Contains(SummaryFooter, `align="center"`) {
		t.Errorf("the footer is not centered: %s", SummaryFooter)
	}
}

// A bare Markdown table is shrink-wrapped and left-aligned. Inside a centered
// div it is centered, but only if blank lines separate the tags from the table,
// or GitHub stops reading the table as Markdown and prints its pipes.
func TestTheFindingsTableIsInsideACenteredDivWithBlankLines(t *testing.T) {
	for name, n := range map[string]int{"open": 2, "collapsed": maxTableRows + 1} {
		var c []Comment
		for i := range n {
			c = append(c, Comment{Path: "a.go", Line: i + 1, Title: "T", Body: "b"})
		}
		got, _ := publishCapturing(t, Review{Summary: "s", Comments: c})

		open, table, end := strings.Index(got.Body, "<div align=\"center\">\n\n"), strings.Index(got.Body, "| Severity |"), strings.Index(got.Body, "\n\n</div>")
		if open < 0 || table < open || end < table {
			t.Errorf("%s: the table is not inside a centered div with blank lines (open %d, table %d, end %d):\n%s", name, open, table, end, got.Body)
		}
	}
}

// unescaped counts the occurrences of c in s that no backslash escapes. A
// backslash escapes the next character only when an odd number of them run
// together, which is the rule a Markdown renderer applies.
func unescaped(s string, c byte) int {
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] != c {
			continue
		}
		slashes := 0
		for j := i - 1; j >= 0 && s[j] == '\\'; j-- {
			slashes++
		}
		if slashes%2 == 0 {
			n++
		}
	}
	return n
}

// A backslash in a title cancels the escape on the bracket after it, which
// closes the link text early and lets the rest of the title choose its own link
// target. The title is text from a diff the pull request's author controls.
func TestABackslashInATitleCannotCloseTheLinkTextEarly(t *testing.T) {
	for _, title := range []string{
		`a\](https://evil.example/x) click`,
		`ends with a slash\`,
		`two\\](https://evil.example/y)`,
		`pipe then slash\|](https://evil.example/z)`,
	} {
		got, _ := publishCapturing(t, Review{Summary: "s", Comments: []Comment{{Path: "a.go", Line: 1, Title: title, Body: "b"}}})

		var row string
		for _, line := range strings.Split(got.Body, "\n") {
			if strings.HasPrefix(line, "| ") && strings.Contains(line, "](") && !strings.Contains(line, "Severity") {
				row = line
			}
		}
		if row == "" {
			t.Fatalf("%q: no table row in\n%s", title, got.Body)
		}
		// One link: its text closes once, and the row has its four cell pipes.
		if n := unescaped(row, ']'); n != 1 {
			t.Errorf("%q: the link text closes %d times, want 1:\n%s", title, n, row)
		}
		if n := unescaped(row, '|'); n != 4 {
			t.Errorf("%q: the row has %d cell pipes, want 4:\n%s", title, n, row)
		}
	}
}

// A path is shown in a code span inside a table cell. The span does not process
// escapes, so cell must not double a backslash the way indexTitle does: the
// reader would see a path that is not the file's. A pipe is still escaped, and
// GitHub's table parser keeps that escape whatever precedes it.
func TestACellEscapesPipesButNeverDoublesBackslashes(t *testing.T) {
	for in, want := range map[string]string{
		`a\|b.go`:      `a\\|b.go`,
		`a|b.go`:       `a\|b.go`,
		`dir\sub\f.go`: `dir\sub\f.go`,
		"a\n b.go":     `a b.go`,
	} {
		if got := cell(in); got != want {
			t.Errorf("cell(%q) = %q, want %q", in, got, want)
		}
	}
}

// A title shows as the author typed it.
//
// The index put titles through an escaper that wrote &lt; and &amp;, and the review comment
// above it had escaped them already, so a reader saw "x &lt; y" or worse, "&amp;lt;". GitHub
// shows an entity as the character in link text, so what the reader must see in the source is the
// entity exactly once, never twice.
func TestAFindingTitleIsEscapedOnceInTheIndex(t *testing.T) {
	got, _ := publishCapturing(t, Review{
		Summary:  "s",
		Comments: []Comment{{Path: "a.go", Line: 1, Body: "b", Title: "x < y && z > w"}},
	})

	if !strings.Contains(got.Body, "x &lt; y &amp;&amp; z &gt; w") {
		t.Errorf("the title is not escaped exactly once:\n%s", got.Body)
	}
	if strings.Contains(got.Body, "&amp;lt;") || strings.Contains(got.Body, "&amp;amp;") {
		t.Errorf("the title was escaped twice:\n%s", got.Body)
	}
}

func TestTheIndexReplacesSummaryIndexAnchorAboveCollapsedDetailsAndStripsWhenEmpty(t *testing.T) {
	summary := "**Found 1 issue.**\n\n" + SummaryIndexAnchor + "\n\n---\n\n<details><summary>Static analyzers: 1 ran</summary></details>\n\n" + SummaryFooter
	got, _ := publishCapturing(t, Review{
		Summary:  summary,
		Comments: []Comment{{Path: "a.go", Line: 1, Body: "b", Title: "Nil write", Severity: "error"}},
	})
	findingsIdx := strings.Index(got.Body, "**Findings (1)**")
	detailsIdx := strings.Index(got.Body, "Static analyzers: 1 ran")
	if findingsIdx < 0 || detailsIdx < 0 || findingsIdx > detailsIdx {
		t.Fatalf("want Findings table (%d) before Static analyzers (%d):\n%s", findingsIdx, detailsIdx, got.Body)
	}
	if strings.Contains(got.Body, SummaryIndexAnchor) {
		t.Errorf("SummaryIndexAnchor was left behind:\n%s", got.Body)
	}

	empty, _ := publishCapturing(t, Review{Summary: summary})
	if strings.Contains(empty.Body, SummaryIndexAnchor) {
		t.Errorf("empty review left SummaryIndexAnchor behind:\n%s", empty.Body)
	}
}
