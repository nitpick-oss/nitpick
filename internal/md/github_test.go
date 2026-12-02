package md

import (
	"encoding/json"
	"html"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// renderGap spaces the requests of the whole package. GitHub caps what one token may create per
// minute and answers a secondary rate limit with a 403 that says to wait minutes, and the live
// suite asks for a render per awkward value, a few hundred in all. At this gap the rate stays well
// under the cap, and the cost is about a minute and a half of a leg that already runs minutes.
const renderGap = 600 * time.Millisecond

var pace struct {
	sync.Mutex
	last time.Time
}

func waitForTurn() {
	pace.Lock()
	defer pace.Unlock()
	if d := renderGap - time.Since(pace.last); d > 0 {
		time.Sleep(d)
	}
	pace.last = time.Now()
}

// secondaryLimit is how long to wait when GitHub answers that a secondary limit was exceeded.
// It names no time, so the header is taken when there is one and a minute and a bit otherwise.
func secondaryLimit(resp *http.Response, raw []byte) (time.Duration, bool) {
	if !strings.Contains(strings.ToLower(string(raw)), "secondary rate limit") {
		return 0, false
	}
	if n, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && n > 0 {
		return time.Duration(n) * time.Second, true
	}
	return 65 * time.Second, true
}

// What a reader sees is whatever GitHub's renderer makes of the text, so these tests ask it. They
// run when MD_GITHUB_RENDER holds a token, because they need the network. Without one they skip
// and say so, unless MD_GITHUB_RENDER_REQUIRED=1, which CI sets in one job and which turns a
// missing token into a failure.
func renderOnGitHub(t *testing.T, markdown string) string {
	t.Helper()
	token := os.Getenv("MD_GITHUB_RENDER")
	if token == "" && os.Getenv("MD_GITHUB_RENDER_REQUIRED") == "1" {
		// Silence has to be proved. A skipped run where the workflow means to ask the renderer is
		// the same green as a passing one, and these are the only tests that check the rules
		// against what GitHub does.
		t.Fatal("MD_GITHUB_RENDER_REQUIRED is set and MD_GITHUB_RENDER is not, so nothing here checked GitHub's renderer")
	}
	if token == "" {
		t.Skip("MD_GITHUB_RENDER is not set; these check the helpers against GitHub's own renderer")
	}
	body, _ := json.Marshal(map[string]string{"text": markdown, "mode": "gfm"})
	// A rate limit or a server error says nothing about the text, so it is retried. Any other
	// answer is the answer, and a test that fails on one reports what GitHub said.
	var lastStatus int
	var last string
	wait := time.Duration(0)
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			time.Sleep(wait)
		}
		wait = time.Duration((attempt+1)*(attempt+1)) * 2 * time.Second
		waitForTurn()
		req, err := http.NewRequest(http.MethodPost, "https://api.github.com/markdown", strings.NewReader(string(body)))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/vnd.github+json")
		resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
		if err != nil {
			last, lastStatus = err.Error(), 0
			continue
		}
		raw, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			last, lastStatus = err.Error(), resp.StatusCode
			continue
		}
		if retryable(resp, raw) {
			last, lastStatus = string(raw), resp.StatusCode
			if d, ok := secondaryLimit(resp, raw); ok {
				wait = d
			}
			continue
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GitHub answered %d: %s", resp.StatusCode, raw)
		}
		return string(raw)
	}
	t.Fatalf("GitHub could not render after 4 attempts; last status %d: %s", lastStatus, last)
	return ""
}

// retryable says whether an answer is a rate limit or a server fault and not a verdict on the text.
func retryable(resp *http.Response, raw []byte) bool {
	switch {
	case resp.StatusCode == http.StatusTooManyRequests, resp.StatusCode >= 500:
		return true
	case resp.StatusCode == http.StatusForbidden:
		_, secondary := secondaryLimit(resp, raw)
		return secondary || resp.Header.Get("X-RateLimit-Remaining") == "0" || resp.Header.Get("Retry-After") != ""
	}
	return false
}

var (
	tagPattern  = regexp.MustCompile(`<[^>]+>`)
	liveTags    = regexp.MustCompile(`(?i)<(script|img|iframe|svg|b|i|u|style|details|summary|a)[ >/]`)
	cellPattern = regexp.MustCompile(`(?s)<td[^>]*>(.*?)</td>`)
	codePattern = regexp.MustCompile(`(?s)<code[^>]*>(.*?)</code>`)
	linkPattern = regexp.MustCompile(`(?s)<a [^>]*>(.*?)</a>`)
)

func shown(fragment string) string {
	return strings.ReplaceAll(html.UnescapeString(tagPattern.ReplaceAllString(fragment, "")), "\u200b", "")
}

// Every value is a hostile or awkward one a diff can contain.
var awkward = []string{
	"plain words",
	"x < y && z > w",
	"a&b.go",
	`dir\sub\f.go`,
	"a|b",
	`a\|b`,
	"`tick`",
	"*star* _under_ ~~strike~~",
	"[text](https://evil.example/x)",
	`x](https://evil.example/x) click`,
	`ends with a slash\`,
	"<b>bold</b> <script>alert(1)</script>",
	`"><img src=x onerror=y>`,
	"&amp; &lt; &#35; &copy;",
	"100% of a_b_c",
	"ünï/ö.go",
	"a  b\tc",
	" leading and trailing ",
	" lead`",
	"`trail ",
	" both` ",
	"` ",
	`a\b|c.go`,
	`a\\|b`,
	" `x` ",
	"two  spaces.go",
	"@octocat and @org/team",
	"see https://evil.example/path now",
	"#123 and GH-4",
	"- old call",
	"# heading",
	"+ plus",
	"=== rule",
	"1. one",
	"12) twelve",
	"> quote",
	"---",
}

func TestOnGitHubLiteralInLinkTextShowsAsTypedWithNoLinkOfItsOwn(t *testing.T) {
	for _, in := range awkward {
		out := renderOnGitHub(t, "["+Literal(in)+"](https://example.com/files)")
		links := linkPattern.FindAllStringSubmatch(out, -1)
		if len(links) != 1 {
			t.Errorf("%q made %d links, want 1:\n%s", in, len(links), out)
			continue
		}
		if got, want := shown(links[0][1]), Flat(in); got != want {
			t.Errorf("%q is shown as %q", in, got)
		}
		if strings.Contains(out, "evil.example") && !strings.Contains(shown(links[0][1]), "evil.example") {
			t.Errorf("%q put a link to another host on the page:\n%s", in, out)
		}
	}
}

func TestOnGitHubLiteralInATableCellShowsAsTypedAndKeepsTheRowWhole(t *testing.T) {
	for _, in := range awkward {
		out := renderOnGitHub(t, "| a | b |\n|---|---|\n| "+Literal(in)+" | after |\n")
		cells := cellPattern.FindAllStringSubmatch(out, -1)
		if len(cells) != 2 {
			t.Errorf("%q made %d cells, want 2:\n%s", in, len(cells), out)
			continue
		}
		if got, want := shown(cells[0][1]), Flat(in); got != want {
			t.Errorf("%q is shown as %q", in, got)
		}
		if liveTags.MatchString(strings.ReplaceAll(out, "<td", "")) && strings.Contains(in, "<") {
			t.Errorf("%q let markup through:\n%s", in, out)
		}
	}
}

// inCode is what a code span shows for a value: line breaks are spaces and nothing else changes.
func inCode(in string) string { return lineBreaks.Replace(in) }

func TestOnGitHubCodeShowsAPathAsWrittenNotAsAnEntity(t *testing.T) {
	for _, in := range awkward {
		if strings.TrimSpace(in) == "" {
			continue
		}
		out := renderOnGitHub(t, "see "+Code(in)+" now")
		spans := codePattern.FindAllStringSubmatch(out, -1)
		if len(spans) != 1 {
			t.Errorf("%q made %d code spans, want 1:\n%s", in, len(spans), out)
			continue
		}
		if got, want := shown(spans[0][1]), inCode(in); got != want {
			t.Errorf("%q is shown as %q", in, got)
		}
	}
}

func TestOnGitHubCodeInATableCellShowsTheTextAndKeepsTheRowWhole(t *testing.T) {
	for _, in := range awkward {
		out := renderOnGitHub(t, "| a | b |\n|---|---|\n| "+CodeCell(in)+" | after |\n")
		cells := cellPattern.FindAllStringSubmatch(out, -1)
		if len(cells) != 2 {
			t.Errorf("%q made %d cells, want 2:\n%s", in, len(cells), out)
			continue
		}
		spans := codePattern.FindAllStringSubmatch(cells[0][1], -1)
		if len(spans) != 1 {
			t.Errorf("%q made %d code spans in its cell:\n%s", in, len(spans), out)
			continue
		}
		if got, want := shown(spans[0][1]), inCode(in); got != want {
			t.Errorf("%q is shown as %q", in, got)
		}
	}
}

func TestOnGitHubTextShowsAsTypedAndKeepsInlineCode(t *testing.T) {
	out := renderOnGitHub(t, "**"+Text("x < y && z > w")+"**")
	if got := shown(out); strings.TrimSpace(got) != "x < y && z > w" {
		t.Errorf("shown as %q", got)
	}
	if !strings.Contains(renderOnGitHub(t, Text("call `f()` now")), "<code") {
		t.Error("a code span the author wrote was escaped away")
	}
	for _, in := range []string{"<script>alert(1)</script>", `"><img src=x onerror=y>`, "<b>x</b>"} {
		if out := renderOnGitHub(t, Text(in)); liveTags.MatchString(out) {
			t.Errorf("%q let markup through:\n%s", in, out)
		}
	}
}

// Inside an inline <code> element GitHub parses no Markdown and decodes entities, which is why
// Text is the right escape there and Literal would show its own backslashes.
func TestOnGitHubTextInsideInlineCodeHtmlShowsAsTypedWithNoMarkdown(t *testing.T) {
	for _, in := range awkward {
		out := renderOnGitHub(t, "<p><code>"+Text(in)+"</code>: after</p>")
		spans := codePattern.FindAllStringSubmatch(out, -1)
		if len(spans) != 1 {
			t.Errorf("%q made %d code elements, want 1:\n%s", in, len(spans), out)
			continue
		}
		if got, want := shown(spans[0][1]), Flat(in); got != want {
			t.Errorf("%q is shown as %q", in, got)
		}
	}
}

// A mention in a table cell notifies, so Literal breaks it, and a code span does not need to.
// GitHub marks a notifying mention as a link with the user-mention class.
func TestOnGitHubAMentionDoesNotNotifyFromLiteralOrCode(t *testing.T) {
	for name, src := range map[string]string{
		"bare text":         "@octocat",
		"literal":           Literal("@octocat"),
		"literal in a cell": "| a |\n|---|\n| " + Literal("@octocat") + " |",
		"code":              Code("@octocat"),
	} {
		out := renderOnGitHub(t, src)
		notifies := strings.Contains(out, "user-mention") || strings.Contains(out, `href="https://github.com/octocat"`)
		if name == "bare text" {
			if !notifies {
				t.Errorf("the positive control did not notify, so this test cannot tell:\n%s", out)
			}
			continue
		}
		if notifies {
			t.Errorf("%s notified:\n%s", name, out)
		}
	}
}

// Text that begins a line must not turn the line into a block. A heading, a bullet or a numbered
// item would eat its marker and change what the reader sees, and this checks the page rather than
// the source: a block element holding the text, or text that does not match, fails.
func TestOnGitHubLiteralAtTheStartOfALineStaysAParagraphShownAsTyped(t *testing.T) {
	blocks := regexp.MustCompile(`(?i)<(ul|ol|li|h[1-6]|blockquote|hr|pre|table)[ >/]`)
	for _, in := range awkward {
		if strings.TrimSpace(in) == "" {
			continue
		}
		out := renderOnGitHub(t, "before\n\n"+Literal(in)+"\n\nafter")
		if blocks.MatchString(out) {
			t.Errorf("%q made a block of its own:\n%s", in, out)
			continue
		}
		paras := regexp.MustCompile(`(?s)<p[^>]*>(.*?)</p>`).FindAllStringSubmatch(out, -1)
		if len(paras) != 3 {
			t.Errorf("%q made %d paragraphs, want 3:\n%s", in, len(paras), out)
			continue
		}
		if got, want := shown(paras[1][1]), Flat(in); got != want {
			t.Errorf("%q is shown as %q", in, got)
		}
	}
	// The control: the same values unescaped do make blocks, so the check above can tell.
	made := 0
	for _, in := range []string{"- old call", "# heading", "1. one"} {
		if blocks.MatchString(renderOnGitHub(t, "before\n\n"+in+"\n\nafter")) {
			made++
		}
	}
	if made != 3 {
		t.Errorf("only %d of 3 unescaped block markers made a block, so this test cannot tell", made)
	}
}

// Markdown is not parsed in a summary line, so Literal's backslashes would print there, and HTML's
// plain text shows as typed. The control proves the page prints them, so the check can tell.
func TestOnGitHubHTMLInASummaryShowsAsTypedWhereLiteralWouldPrintBackslashes(t *testing.T) {
	summary := regexp.MustCompile(`(?s)<summary>(.*?)</summary>`)
	page := func(text string) string {
		out := renderOnGitHub(t, "<details><summary>Flow around "+text+"</summary>\n\nbody\n\n</details>")
		m := summary.FindStringSubmatch(out)
		if m == nil {
			t.Fatalf("no summary on the page:\n%s", out)
		}
		return m[1]
	}
	if got := shown(page(Literal("0001.init.sql and a_b.go"))); !strings.Contains(got, `a\_b.go`) || !strings.Contains(got, `0001\.init.sql`) {
		t.Fatalf("the control did not print Literal's backslashes, so this test cannot tell: %q", got)
	}
	for _, in := range awkward {
		if strings.TrimSpace(in) == "" {
			continue
		}
		out := page(HTML(in))
		if liveTags.MatchString(out) && strings.Contains(in, "<") {
			t.Errorf("%q put a live tag in the summary:\n%s", in, out)
		}
		if strings.Contains(out, "user-mention") || strings.Contains(out, `href="https://github.com/octocat"`) {
			t.Errorf("%q notified someone from a summary:\n%s", in, out)
		}
		if got, want := shown(out), "Flow around "+Flat(in); got != want {
			t.Errorf("%q is shown as %q", in, got)
		}
	}
}

// A rate limit is waited out and a verdict on the text is not. Retrying a real answer would hide a
// wrong escape behind four attempts, and failing on a limit would make CI depend on the hour.
func TestARateLimitIsRetriedAndARealAnswerIsNot(t *testing.T) {
	secondary := []byte(`{"message":"You have exceeded a secondary rate limit. Please wait a few minutes"}`)
	for name, tc := range map[string]struct {
		status int
		header http.Header
		body   []byte
		retry  bool
		wait   time.Duration
	}{
		"too many requests":           {http.StatusTooManyRequests, nil, nil, true, 0},
		"server error":                {http.StatusBadGateway, nil, nil, true, 0},
		"secondary limit, no header":  {http.StatusForbidden, nil, secondary, true, 65 * time.Second},
		"secondary limit with a wait": {http.StatusForbidden, http.Header{"Retry-After": {"90"}}, secondary, true, 90 * time.Second},
		"primary limit exhausted":     {http.StatusForbidden, http.Header{"X-Ratelimit-Remaining": {"0"}}, nil, true, 0},
		"bad credentials":             {http.StatusForbidden, nil, []byte(`{"message":"Bad credentials"}`), false, 0},
		"a render":                    {http.StatusOK, nil, []byte("<p>x</p>"), false, 0},
		"not found":                   {http.StatusNotFound, nil, nil, false, 0},
		"unprocessable text":          {http.StatusUnprocessableEntity, nil, []byte(`{"message":"bad"}`), false, 0},
	} {
		resp := &http.Response{StatusCode: tc.status, Header: tc.header}
		if resp.Header == nil {
			resp.Header = http.Header{}
		}
		if got := retryable(resp, tc.body); got != tc.retry {
			t.Errorf("%s: retryable = %v, want %v", name, got, tc.retry)
		}
		if d, ok := secondaryLimit(resp, tc.body); tc.wait > 0 && (!ok || d != tc.wait) {
			t.Errorf("%s: wait = %v, %v, want %v", name, d, ok, tc.wait)
		} else if tc.wait == 0 && ok {
			t.Errorf("%s: read as a secondary limit", name)
		}
	}
}
