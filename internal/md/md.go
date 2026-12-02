// Package md writes text into Markdown so that GitHub shows it as it was typed.
//
// There is one function for each place text can land, because the rule is different in
// each and a rule borrowed from the wrong place is how a title came to show as `&lt;` and a
// path as `&amp;`. The rules were measured against GitHub's own renderer, not assumed:
//
//   - In prose, link text and a table cell, `&lt;` is shown as `<`, so a character that
//     could start markup is written as an entity, once.
//
//   - In a code span, an entity is shown as written, so nothing in it is an entity.
//
//   - Only a pipe needs a backslash in a table cell, in prose and in a code span alike.
//
//   - A bare URL becomes a link even from Literal, and no Markdown escape stops that without
//     breaking the address for anyone who copies it. A path goes in Code, where it does not.
//
//   - Inside an inline <code> element, or any other HTML element such as a summary line, Markdown
//     is shown as typed and entities are decoded, so a backslash would print.
//
// Text is for words that keep the markdown their author gave them. Literal and Code are for
// values that must not: a title in a link, a path, a reason that came from a diff.
package md

import (
	"html"
	"strings"
)

// Flat puts text on one line. A newline would end a table row, a link text or a list item.
func Flat(s string) string { return strings.Join(strings.Fields(s), " ") }

// Text writes prose, or text inside HTML, flattened and HTML-escaped once. It keeps the
// Markdown it was given, so `code` in a title is shown as code, and it is also the right
// escape inside an inline <code> element, where GitHub shows Markdown as typed and decodes
// entities. Use it for text the reviewer wrote and nothing else controls. Text that came from
// a diff and must be inert is Literal.
func Text(s string) string { return html.EscapeString(Flat(s)) }

// HTML writes text that sits inside an HTML element, a summary line for one. GitHub parses no
// Markdown there, so a backslash would print as a backslash and nothing else is needed: the text is
// flattened and HTML-escaped. An @ still gets the zero-width space, because a mention in a summary
// notifies like any other. Use Literal where Markdown is parsed, and HTML where it is not.
func HTML(s string) string { return strings.ReplaceAll(html.EscapeString(Flat(s)), "@", "@\u200b") }

// literalEscapes are the characters a reader would see disappear or change if they were left
// alone: the backslash itself, emphasis, a code span, a link, strikethrough, a table cell.
var literalEscapes = strings.NewReplacer(
	`\`, `\\`, "`", "\\`", "*", `\*`, "_", `\_`, "~", `\~`, "[", `\[`, "]", `\]`, "|", `\|`,
)

// Literal writes text that must be shown exactly as typed and must not become markup, in link
// text, a table cell or prose. HTML is escaped first, so the replacements never meet an entity.
// An @ gets a zero-width space so a diff cannot notify a user in this tool's name. A marker that
// would start a heading, a list or a quote is escaped where the text begins, since the text is
// one line and begins the line it is put on in a notice block; anywhere else those characters
// mean nothing, and escaping them would only clutter the source.
func Literal(s string) string {
	out := literalEscapes.Replace(html.EscapeString(Flat(s)))
	return strings.ReplaceAll(escapeBlockStart(out), "@", "@\u200b")
}

// escapeBlockStart puts a backslash before the character that would make the line a heading, a
// bullet or a numbered item. A greater-than sign is already an entity by now, so it is not one.
func escapeBlockStart(s string) string {
	if s == "" {
		return s
	}
	if strings.ContainsRune("#-+=", rune(s[0])) {
		return `\` + s
	}
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i > 0 && i < len(s) && (s[i] == '.' || s[i] == ')') {
		return s[:i] + `\` + s[i:]
	}
	return s
}

// lineBreaks turn into one space each. A line break would end a table row or a list item, and
// a code span reads it as a space anyway. Every other space and every tab is kept: GitHub shows
// them in a span, and a path with two spaces in it is a different path with one.
var lineBreaks = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ")

// Code writes text as an inline code span. A code span shows its content as written, so
// nothing is HTML-escaped, and a backtick inside is kept by opening the span with more
// backticks than the longest run in the text. It is empty when there is nothing to show, since
// a span with nothing in it is not one.
func Code(s string) string {
	s = lineBreaks.Replace(s)
	if strings.TrimSpace(s) == "" {
		return ""
	}
	fence := strings.Repeat("`", longestRun(s)+1)
	// One space is stripped from each end of a span that has a space at both, which is what
	// lets a span begin or end with a backtick, and a span begin and end with a space.
	if s[0] == '`' || s[len(s)-1] == '`' || (s[0] == ' ' && s[len(s)-1] == ' ') {
		s = " " + s + " "
	}
	return fence + s + fence
}

// CodeCell is Code inside a table cell, where an unescaped pipe would end the cell. The
// backslash is how the table parser is told the pipe is text, and it removes it before the
// span is read, so the span shows the pipe.
func CodeCell(s string) string { return strings.ReplaceAll(Code(s), "|", `\|`) }

func longestRun(s string) int {
	longest, run := 0, 0
	for i := 0; i < len(s); i++ {
		if s[i] == '`' {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	return longest
}
