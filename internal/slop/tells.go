// Package slop finds the tells of generated prose without a model: the
// habits a reader can check on the page, each with a fix. It is the
// deterministic half of `nitpick slop`; the model's twelve slop rules are the
// other half and run through the review engine.
package slop

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Tell is one occurrence of a rule at a line.
type Tell struct {
	Path    string `json:"path"`
	Line    int    `json:"line"`
	Rule    string `json:"rule"`
	Excerpt string `json:"excerpt"`
	Fix     string `json:"fix"`
}

// Rule names what a tell is and how to fix it, so the report can group by
// it and a reader can act on the group rather than the occurrence.
type Rule struct {
	Name string
	What string
	Fix  string
}

// Rules are the tells, in report order.
var Rules = []Rule{
	{"em-dash", "an em dash in prose", "rewrite the sentence with a comma, a colon, parentheses, or a full stop; never a bare hyphen"},
	{"en-dash-separator", "an en dash used as a clause separator", "a comma or a colon; keep en dashes only inside numeric ranges"},
	{"arrow-in-prose", "an arrow (→ or ->) standing in for a word", "write the word: then, becomes, to, gives"},
	{"filler-qualifier", "a qualifier that adds nothing (genuinely, honestly, actually, truly, simply, crucially, importantly)", "delete the word; if the sentence loses meaning, say the meaning"},
	{"chat-prose", "a comment written as a chat reply (Sure!, Here's, Note that, hope this helps)", "delete it, or state the fact the reply was wrapping"},
	{"restating-comment", "a comment that restates the line below it", "delete it, or say why the line is there rather than what it does"},
	{"oversized-doc-comment", "a doc comment longer than the declaration it documents", "keep the one sentence a caller needs; move the rest to a design note or delete it"},
	{"triplet-rhythm", "three parallel adjectives or nouns in a row (fast, reliable, and secure)", "keep the one that is true and specific; the other two are padding"},
	{"antithesis", "a sentence that sets up a contrast to sound decisive (not a nicety, it is a correctness matter)", "state the second half only; the negated half was never the claim"},
	{"essay-comment", "a comment that argues with a comparative justification or a defeat clause", "state the constraint in one clause; the comparison and the counterfactual belong in the commit"},
	{"shouting-emphasis", "capitals used for emphasis in a comment (NOT, WHOLE, MUST)", "the sentence should carry the emphasis; if it cannot, the sentence is the problem"},
	{"changelog-comment", "a comment narrating what the code used to do or which bug it fixed", "say what the code does now; the history belongs in the commit that changed it"},
	{"prose-cadence", "a whole file written in one rhythm: appositive tails, colon expansions and three-part lists, above 10 per 100 lines", "vary the sentences. Split the longest into two, and let some of them end where the fact ends"},
	{"contrast-heading", "a heading or card title that names what it is not (\"Linters as evidence, not noise\"); a candidate, since the pattern cannot tell a slogan from a stated limit", "title the thing by what it is. Keep the contrast when the negated half is a limit the reader would otherwise assume away (\"covers symlinks, not hard links\")"},
	{"slogan-heading", "a heading that sells instead of naming (written down, done right, made simple, mistakes included)", "name the feature in plain words and put the claim, with its number, in the sentence below"},
	{"stock-word", "a word generated text reaches for (seamless, robust, leverage, comprehensive, holistic, tapestry, streamline)", "say what the thing does: the specific verb or measurement"},
	{"summary-opener", "a sentence that announces a summary (In summary, Overall, Ultimately, Simply put)", "delete the opener; the sentence after it is the point"},
	{"not-just-but", "the shape \"not just X but Y\", or \"is not only about X\"", "state Y; X was set up to be knocked down"},
}

var (
	emDash  = regexp.MustCompile(`—`)
	enDash  = regexp.MustCompile(`\s–\s`)
	arrow   = regexp.MustCompile(`(\s|^)(→|->)(\s|$)`)
	filler  = regexp.MustCompile(`(?i)\b(genuinely|honestly|actually|truly|simply|crucially|importantly|it'?s worth noting( that)?)\b`)
	chat    = regexp.MustCompile(`(?i)\bsure!|\b(here'?s (the|a|an|your)|note that this|hope this helps|let me know if|as an ai|i hope this|great question)\b`)
	triplet = regexp.MustCompile(`(?i)\b(\w+), (\w+),? and (\w+)\b`)

	// A heading is a line a reader scans first, so the two heading shapes are
	// matched on the title only. The same words in a paragraph are ordinary.
	headingStart    = `^\s*(#{1,6}\s|<p class="np-card-title">)`
	contrastHeading = regexp.MustCompile(headingStart + `.*,\s+not\s+\w+`)
	sloganHeading   = regexp.MustCompile(`(?i)` + headingStart + `.*\b(written down|done right|made (simple|easy)|you can trust|mistakes included)\b`)

	// stockWord is a short list of words that read as generated when they
	// carry a claim, and this tree's own prose uses none of them. It stays
	// short: a long list turns a style tell into a dictionary.
	stockWord = regexp.MustCompile(`(?i)\b(delve[sd]?|tapestry|testament to|cutting-edge|state-of-the-art|game-chang\w+|seamless(ly)?|leverag(e|es|ed|ing)|holistic(ally)?|ever-evolving|best-in-class|battle-tested|blazing(ly)?|effortless(ly)?|robust|comprehensive|streamlin(e|es|ed|ing)|empower(s|ed|ing)?|elevat(e|es|ed|ing))\b`)

	summaryOpener = regexp.MustCompile(`(?i)^\s*([-*]\s+)?(in (summary|conclusion|short)|to summarize|overall|ultimately|bottom line|at the end of the day|put simply|simply put)\s*[,:]`)
	notJustBut    = regexp.MustCompile(`(?i)\bnot (just|only|merely)\b[^.;]{2,60}\bbut\b|\b(is|are|was|were)(n't| not) (just|only|merely) (a|an|about)\b`)

	// antithesis is the shape "it is not X, it is Y" and "not a X, but a Y".
	// It reads as decisive and carries only the second half, since the first
	// half is a claim nobody made.
	antithesis = regexp.MustCompile(`(?i)\b(is|was|are|were)\s+not\s+(a|an|the)?[^,.;:!?]{2,50},\s*(it|they|that)\s+(is|are|was|were)\b|\bnot\s+(a|an)\s[^,.;:!?]{2,40},\s*but\s+(a|an)\b`)

	// essay-comment catches a stacked justification: a because-clause that
	// ends in a worse/better-than comparison, or a would-defeat
	// counterfactual. A bare comparative stating a constraint is fine.
	essay = regexp.MustCompile(`(?i)\bbecause\b[^.;]{0,100}\b(worse|better) than\b|\bwould defeat\b`)

	// The three components of the cadence rule. None is a fault on its own,
	// which is why they are counted over a file rather than flagged on a line:
	// one appositive tail is a sentence, forty of them is a voice.
	cadenceTriplet = regexp.MustCompile(`[^.;:!?]{4,}?,[^.;:!?]{4,}?, and [^.;:!?]{3,}`)
	cadenceColon   = regexp.MustCompile(`\b(is|are|was|were|means|says)\b[^.;!?]{0,40}:\s+[a-z]`)
	cadenceTail    = regexp.MustCompile(`,\s+which is [^.;!?]{5,}`)

	// Emphasis in capitals, from a CLOSED LIST of ordinary words.
	//
	// The first version matched any capitalized run of three or more and
	// flagged README, TOML, PATH and every screaming-snake constant in the
	// tree: 2,074 hits, most of them names. A name in capitals is a name. What
	// this is for is the sentence that shouts one of its own words because the
	// sentence could not carry the weight, so the list is the words that get
	// shouted rather than a rule about shape.
	shouting = regexp.MustCompile(`\b(NOT|MUST|NEVER|ALWAYS|ONLY|EVERY|WHOLE|ALL|ANY|` +
		`BEFORE|AFTER|READ|SENT|UNDERSTOOD|HELD|THIS|THAT|WAS|WERE|ARE|DOES|DID|WILL|` +
		`AND|BUT|NOTHING|NOBODY|ANYTHING|EACH|BOTH|SAME|WRONG|RIGHT|REAL|ACTUALLY)\b`)

	// A comment telling the story of its own file: which bug a change fixed,
	// what an earlier version got wrong, what the code did in some other
	// version. It is a commit message living past the commit that carried it.
	changelog = regexp.MustCompile(`(?i)\b(used to (be|say|live|read|do|call|apply)|previously|the bug (this|that) (fixes|caused)|this used to|was once|had been|outlived|before this (change|fix)|the fix (above|below)|no longer (does|says|reads))\b`)
	identRe   = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)
	declRe    = regexp.MustCompile(`^\s*(func |def |class |type |export |function |const |let |var |public |private |protected |static |async |fn |pub |struct |enum |trait |impl )`)
	stopword  = map[string]bool{"the": true, "and": true, "for": true, "this": true, "that": true, "with": true, "from": true, "into": true, "then": true, "returns": true, "return": true, "a": true, "an": true, "of": true, "to": true, "is": true}
)

type sourceScanner struct {
	marker         string
	inRawString    bool
	inBlockComment bool
	docstringDelim string
}

func (s *sourceScanner) next(raw string) (commentText string, isComment bool, trailing string) {
	if s.marker == "" {
		return "", false, ""
	}
	if s.inRawString {
		if strings.Count(raw, "`")%2 == 1 {
			s.inRawString = false
		}
		return "", false, ""
	}
	if s.docstringDelim != "" {
		if idx := strings.Index(raw, s.docstringDelim); idx >= 0 {
			s.docstringDelim = ""
			return strings.TrimSpace(raw[:idx]), true, ""
		}
		return strings.TrimSpace(raw), true, ""
	}
	if s.inBlockComment {
		nextBlock := blockCommentAfter(raw, true)
		text := strings.TrimSpace(raw)
		if idx := strings.Index(text, "*/"); idx >= 0 {
			text = text[:idx]
		}
		text = strings.TrimSpace(strings.TrimPrefix(text, "*"))
		s.inBlockComment = nextBlock
		return text, true, ""
	}

	t := strings.TrimSpace(raw)
	switch s.marker {
	case "#":
		if rest, ok := strings.CutPrefix(t, "#"); ok {
			return strings.TrimSpace(rest), true, ""
		}
		for _, delim := range []string{`"""`, `'''`} {
			if rest, ok := strings.CutPrefix(t, delim); ok {
				if end := strings.Index(rest, delim); end >= 0 {
					return strings.TrimSpace(rest[:end]), true, ""
				}
				s.docstringDelim = delim
				return strings.TrimSpace(rest), true, ""
			}
		}
	case "--":
		if rest, ok := strings.CutPrefix(t, "--"); ok {
			return strings.TrimSpace(rest), true, ""
		}
	case "//":
		for _, prefix := range []string{"///", "//!", "//"} {
			if rest, ok := strings.CutPrefix(t, prefix); ok {
				return strings.TrimSpace(rest), true, ""
			}
		}
		if rest, ok := strings.CutPrefix(t, "/*"); ok {
			s.inBlockComment = blockCommentAfter(raw, false)
			if end := strings.Index(rest, "*/"); end >= 0 {
				rest = rest[:end]
			}
			return strings.TrimSpace(rest), true, ""
		}
	}

	codePart := raw
	if idx := trailingCommentIndex(raw, s.marker); idx >= 0 {
		codePart = raw[:idx]
		trailing = raw[idx+len(s.marker)+2:]
	}
	if s.marker == "//" && hasUnclosedBacktick(codePart) {
		s.inRawString = true
		return "", false, ""
	}
	if s.marker == "//" {
		s.inBlockComment = blockCommentAfter(codePart, false)
	}
	return "", false, trailing
}

func trailingCommentIndex(raw, marker string) int {
	needle := " " + marker + " "
	inSingle, inDouble, inBacktick := false, false, false
	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		if inBacktick {
			if ch == '`' {
				inBacktick = false
			}
			continue
		}
		if inDouble {
			if ch == '\\' && i+1 < len(raw) {
				i++
				continue
			}
			if ch == '"' {
				inDouble = false
			}
			continue
		}
		if inSingle {
			if ch == '\\' && i+1 < len(raw) {
				i++
				continue
			}
			if ch == '\'' {
				inSingle = false
			}
			continue
		}
		switch ch {
		case '`':
			inBacktick = true
		case '"':
			inDouble = true
		case '\'':
			inSingle = true
		default:
			if strings.HasPrefix(raw[i:], needle) {
				return i
			}
		}
	}
	return -1
}

func hasUnclosedBacktick(code string) bool {
	inSingle, inDouble, inBacktick := false, false, false
	for i := 0; i < len(code); i++ {
		ch := code[i]
		if inBacktick {
			if ch == '`' {
				inBacktick = false
			}
			continue
		}
		if inDouble {
			if ch == '\\' && i+1 < len(code) {
				i++
				continue
			}
			if ch == '"' {
				inDouble = false
			}
			continue
		}
		if inSingle {
			if ch == '\\' && i+1 < len(code) {
				i++
				continue
			}
			if ch == '\'' {
				inSingle = false
			}
			continue
		}
		switch ch {
		case '`':
			inBacktick = true
		case '"':
			inDouble = true
		case '\'':
			inSingle = true
		}
	}
	return inBacktick
}

// Scan finds the tells in one file. Prose files (Markdown, plain text) are
// scanned whole; source files are scanned in their comments only, so a
// string literal or a code line is never a tell.
func Scan(p, content string) []Tell {
	var out []Tell
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	prose, comment := kind(p)
	inFence := false
	var block []int // comment lines gathered for the two multi-line rules
	var blockText []string
	flush := func(next string) {
		if len(block) > 0 {
			out = append(out, commentRules(p, lines, block, blockText, next)...)
		}
		block = nil
		blockText = nil
	}
	sc := sourceScanner{marker: comment}
	for i, raw := range lines {
		n := i + 1
		var text string
		if prose {
			t := strings.TrimSpace(raw)
			if strings.HasPrefix(t, "```") {
				inFence = !inFence
				continue
			}
			if inFence || strings.HasPrefix(t, "|") || strings.HasPrefix(raw, "    ") || strings.HasPrefix(raw, "\t") {
				continue // fenced code, tables, indented code
			}
			text = stripInlineCode(raw)
		} else {
			c, ok, trail := sc.next(raw)
			if !ok {
				flush(raw)
				if trail != "" {
					out = append(out, lineRules(p, n, stripInlineCode(trail))...)
				}
				continue
			}
			block = append(block, i)
			blockText = append(blockText, c)
			text = stripInlineCode(c)
		}
		out = append(out, lineRules(p, n, text)...)
	}
	flush("")
	// Cadence over prose files whole, and over source files' COMMENTS, which
	// is where the same voice lands in Go. The rule was prose-only and so
	// could not see a five-line struct-field comment built out of parallel
	// clauses, which is the shape a reader picks out of a diff first.
	if prose {
		out = append(out, cadence(p, lines)...)
	} else if comment != "" {
		out = append(out, cadence(p, commentLines(lines, comment))...)
	}
	sort.SliceStable(out, func(a, b int) bool {
		if out[a].Line != out[b].Line {
			return out[a].Line < out[b].Line
		}
		return out[a].Rule < out[b].Rule
	})
	return out
}

// commentLines extracts the comment text from a source file, so the cadence
// rule measures what was written rather than what was coded.
//
// A line of code carries colons, commas and lists that are syntax, not voice,
// and counting them would score a file by how many struct fields it declares.
func commentLines(lines []string, marker string) []string {
	var out []string
	sc := sourceScanner{marker: marker}
	for _, l := range lines {
		c, ok, _ := sc.next(l)
		if ok {
			out = append(out, c)
		}
	}
	return out
}

// blockCommentAfter reports whether a `/* */` block is open once the line has
// been read, skipping string literals and `//` line comments.
func blockCommentAfter(raw string, inBlock bool) bool {
	inSingle, inDouble, inBacktick := false, false, false
	for i := 0; i < len(raw); i++ {
		if inBlock {
			if i+1 < len(raw) && raw[i] == '*' && raw[i+1] == '/' {
				inBlock = false
				i++
			}
			continue
		}
		ch := raw[i]
		if inBacktick {
			if ch == '`' {
				inBacktick = false
			}
			continue
		}
		if inDouble {
			if ch == '\\' && i+1 < len(raw) {
				i++
				continue
			}
			if ch == '"' {
				inDouble = false
			}
			continue
		}
		if inSingle {
			if ch == '\\' && i+1 < len(raw) {
				i++
				continue
			}
			if ch == '\'' {
				inSingle = false
			}
			continue
		}
		switch ch {
		case '`':
			inBacktick = true
		case '"':
			inDouble = true
		case '\'':
			inSingle = true
		case '/':
			if i+1 < len(raw) && raw[i+1] == '/' {
				return false
			}
			if i+1 < len(raw) && raw[i+1] == '*' {
				inBlock = true
				i++
			}
		}
	}
	return inBlock
}

// cadenceLimit is the cadence-marker ceiling per 100 prose lines. Set between
// this repo's human docs (6-9) and generated docs (15.9-16.4).
const cadenceLimit = 10.0

// cadence measures a prose file's sentence rhythm as a whole.
//
// The per-line rules above cannot see this. They found ONE tell in 5,080 lines
// of documentation that a reader identified as machine-written on sight, which
// is the instrument bug this rule exists to close: the tells are not words, they
// are the same sentence shape arriving over and over.
func cadence(p string, lines []string) []Tell {
	var prose, hits int
	inFence := false
	for _, raw := range lines {
		t := strings.TrimSpace(raw)
		if strings.HasPrefix(t, "```") {
			inFence = !inFence
			continue
		}
		if inFence || t == "" || strings.HasPrefix(t, "|") || strings.HasPrefix(t, "#") ||
			strings.HasPrefix(raw, "    ") || strings.HasPrefix(raw, "\t") {
			continue
		}
		prose++
		// Outside inline code, the same as every per-line rule. A config key
		// written `a, b, and c` is a value, not a cadence, and counting it
		// would score a reference page by how many options it documents.
		t = stripInlineCode(t)
		hits += len(cadenceTriplet.FindAllString(t, -1))
		hits += len(cadenceColon.FindAllString(t, -1))
		hits += len(cadenceTail.FindAllString(t, -1))
	}

	// Too short to have a rhythm. A three-line file with one colon is not a
	// voice, and scoring it as one would make the rule noise.
	if prose < 40 {
		return nil
	}

	per := float64(hits) / float64(prose) * 100
	if per <= cadenceLimit {
		return nil
	}

	return []Tell{{
		Path: p, Line: 1, Rule: "prose-cadence",
		Excerpt: fmt.Sprintf("%d cadence markers over %d prose lines, %.1f per 100 against a limit of %.0f",
			hits, prose, per, cadenceLimit),
		Fix: fixFor("prose-cadence"),
	}}
}

// lineRules are the tells one line shows on its own.
func lineRules(p string, n int, text string) []Tell {
	var out []Tell
	add := func(rule string, loc []int) {
		if loc == nil {
			return
		}
		out = append(out, Tell{Path: p, Line: n, Rule: rule, Excerpt: excerpt(text, loc[0]), Fix: fixFor(rule)})
	}
	add("em-dash", emDash.FindStringIndex(text))
	for _, loc := range enDash.FindAllStringIndex(text, -1) {
		if !numericRange(text, loc) {
			add("en-dash-separator", loc)
			break
		}
	}
	add("arrow-in-prose", arrow.FindStringIndex(text))
	add("filler-qualifier", filler.FindStringIndex(text))
	add("chat-prose", chat.FindStringIndex(text))
	add("antithesis", antithesis.FindStringIndex(text))
	add("essay-comment", essay.FindStringIndex(text))
	add("changelog-comment", changelog.FindStringIndex(text))
	add("shouting-emphasis", shouting.FindStringIndex(text))
	add("contrast-heading", contrastHeading.FindStringIndex(text))
	add("slogan-heading", sloganHeading.FindStringIndex(text))
	add("stock-word", stockWord.FindStringIndex(text))
	add("summary-opener", summaryOpener.FindStringIndex(text))
	add("not-just-but", notJustBut.FindStringIndex(text))
	for _, m := range triplet.FindAllStringSubmatchIndex(text, -1) {
		a, b, c := strings.ToLower(text[m[2]:m[3]]), strings.ToLower(text[m[4]:m[5]]), strings.ToLower(text[m[6]:m[7]])
		// A list of three nouns (tools, files, names) is a list; the tell
		// is three adjectives of praise, which the suffix and the short
		// list below catch and a list of tool names does not.
		if adjective(a) && adjective(b) && adjective(c) && a != b && b != c {
			add("triplet-rhythm", m[:2])
			break
		}
	}
	return out
}

var praise = map[string]bool{"fast": true, "safe": true, "clean": true, "simple": true, "robust": true, "secure": true, "modern": true, "easy": true, "quick": true, "smart": true, "rich": true, "lightweight": true, "seamless": true, "elegant": true, "intuitive": true, "transparent": true, "consistent": true, "efficient": true, "resilient": true}

func adjective(w string) bool {
	if praise[w] {
		return true
	}
	for _, suf := range []string{"able", "ible", "ive", "ous", "ful", "less", "ent", "ant", "ic"} {
		if strings.HasSuffix(w, suf) && len(w) > len(suf)+2 {
			return true
		}
	}
	return false
}

// commentRules are the tells a comment block shows against the code after
// it: a comment that restates its line, a doc comment longer than the
// declaration it documents, and an essay justification whose halves sit on
// consecutive lines of the same block.
func commentRules(p string, lines []string, block []int, parts []string, next string) []Tell {
	var out []Tell
	last := block[len(block)-1]
	if last+1 < len(lines) {
		code := lines[last+1]
		joined := strings.Join(parts, " ")
		if restates(joined, code) && !declRe.MatchString(code) {
			out = append(out, Tell{Path: p, Line: last + 1, Rule: "restating-comment", Excerpt: excerpt(strings.TrimSpace(lines[last]), 0), Fix: fixFor("restating-comment")})
		}
	}
	if declRe.MatchString(next) && len(block) >= 8 {
		// The declaration's own length: lines to the closing brace at the
		// same indent, or to the next blank line for languages without one.
		body := declLength(lines, last+1)
		if body > 0 && len(block) > body {
			out = append(out, Tell{Path: p, Line: block[0] + 1, Rule: "oversized-doc-comment", Excerpt: fmt.Sprintf("%d comment lines over a %d-line declaration", len(block), body), Fix: fixFor("oversized-doc-comment")})
		}
	}
	// Cross-line essays only: same-line forms already fired from lineRules.
	// Joining catches a comparative split across two lines of one block
	// without double-counting the same-line case.
	if len(block) >= 2 {
		sameLine := false
		for _, c := range parts {
			if essay.MatchString(c) {
				sameLine = true
				break
			}
		}
		if !sameLine {
			joined := strings.Join(parts, " ")
			if loc := essay.FindStringIndex(joined); loc != nil {
				at := block[0]
				cursor := 0
				for idx, i := range block {
					nextCursor := cursor + len(parts[idx]) + 1
					if loc[0] < nextCursor {
						at = i
						break
					}
					cursor = nextCursor
				}
				out = append(out, Tell{Path: p, Line: at + 1, Rule: "essay-comment", Excerpt: excerpt(joined, loc[0]), Fix: fixFor("essay-comment")})
			}
		}
	}
	return out
}

func declLength(lines []string, start int) int {
	if start >= len(lines) {
		return 0
	}
	if strings.Contains(lines[start], "{") && strings.Contains(lines[start], "}") {
		return 1
	}
	indent := leading(lines[start])
	hasBrace := strings.Contains(lines[start], "{")
	for i := start + 1; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		if t == "" && !hasBrace {
			return i - start
		}
		if strings.Contains(lines[i], "{") {
			hasBrace = true
		}
		if (t == "}" || strings.HasPrefix(t, "}")) && leading(lines[i]) == indent {
			return i - start + 1
		}
	}
	return len(lines) - start
}

func leading(s string) int { return len(s) - len(strings.TrimLeft(s, " \t")) }

var numberEdge = regexp.MustCompile(`[0-9%$]`)

// numericRange reports whether the en dash at loc sits between two numbers
// ("0.21 – 0.38", "$3 – $5"), which is a range and not a separator.
func numericRange(text string, loc []int) bool {
	before := strings.TrimSpace(text[:loc[0]])
	after := strings.TrimSpace(text[loc[1]:])
	return before != "" && after != "" && numberEdge.MatchString(before[len(before)-1:]) && numberEdge.MatchString(after[:1])
}

// restates reports whether most of a comment's words appear as identifier
// words in the code line under it. Matching whole sub-words avoids flagging
// short prose words ("not", "all", "out", "use") inside unrelated identifiers.
func restates(comment, code string) bool {
	codeWords := identifierWords(code)
	hits, words := 0, 0
	for _, w := range identRe.FindAllString(strings.ToLower(comment), -1) {
		if len(w) <= 2 || stopword[w] {
			continue
		}
		words++
		if codeWords[w] {
			hits++
		}
	}
	return words >= 2 && float64(hits)/float64(words) >= 0.5
}

func identifierWords(code string) map[string]bool {
	out := map[string]bool{}
	for _, id := range identRe.FindAllString(code, -1) {
		out[strings.ToLower(id)] = true
		for _, part := range strings.Split(id, "_") {
			if part == "" {
				continue
			}
			out[strings.ToLower(part)] = true
			for _, sub := range splitCamel(part) {
				out[strings.ToLower(sub)] = true
			}
		}
	}
	return out
}

func splitCamel(s string) []string {
	var parts []string
	start := 0
	runes := []rune(s)
	for i := 1; i < len(runes); i++ {
		if unicode.IsUpper(runes[i]) && (unicode.IsLower(runes[i-1]) || (i+1 < len(runes) && unicode.IsLower(runes[i+1]))) {
			parts = append(parts, string(runes[start:i]))
			start = i
		}
	}
	if start < len(runes) {
		parts = append(parts, string(runes[start:]))
	}
	return parts
}

// kind says whether a file is prose and, if not, what starts a comment.
func kind(p string) (prose bool, comment string) {
	switch path.Base(p) {
	case "Makefile", "Dockerfile", "Jenkinsfile":
		return false, "#"
	}
	switch strings.ToLower(path.Ext(p)) {
	case ".md", ".markdown", ".txt", ".rst":
		return true, ""
	case ".py", ".rb", ".sh", ".bash", ".yaml", ".yml", ".toml", ".r", ".pl", ".tf", ".tfvars", ".hcl":
		return false, "#"
	case ".sql", ".lua":
		return false, "--"
	case ".go", ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".java", ".kt", ".kts", ".rs", ".c", ".cc", ".cpp", ".h", ".hpp", ".cs", ".swift", ".scala", ".php", ".dart", ".proto":
		return false, "//"
	}
	return false, ""
}

var inlineCode = regexp.MustCompile("`[^`]*`")

func stripInlineCode(s string) string { return inlineCode.ReplaceAllString(s, "``") }

func excerpt(text string, at int) string {
	start := max(0, at-30)
	for start > 0 && !utf8.RuneStart(text[start]) {
		start--
	}
	end := min(len(text), at+50)
	for end < len(text) && !utf8.RuneStart(text[end]) {
		end++
	}
	e := strings.TrimSpace(text[start:end])
	if start > 0 {
		e = "..." + e
	}
	if end < len(text) {
		e += "..."
	}
	return e
}

func fixFor(rule string) string {
	for _, r := range Rules {
		if r.Name == rule {
			return r.Fix
		}
	}
	return ""
}

// Summary counts tells by rule, in Rules order, dropping empty rules.
func Summary(tells []Tell) []RuleCount {
	counts := map[string]int{}
	for _, t := range tells {
		counts[t.Rule]++
	}
	var out []RuleCount
	for _, r := range Rules {
		if n := counts[r.Name]; n > 0 {
			out = append(out, RuleCount{Rule: r, Count: n})
		}
	}
	return out
}

// RuleCount is one rule's tally.
type RuleCount struct {
	Rule  Rule
	Count int
}
