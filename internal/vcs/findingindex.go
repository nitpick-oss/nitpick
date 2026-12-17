package vcs

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/nitpick-oss/nitpick/internal/md"
)

// maxIndexTitleRunes keeps one finding to one readable line of the index.
const maxIndexTitleRunes = 110

// webBase is the address of the forge's web pages, which differs from the API
// base on an Enterprise server: the API is at /api/v3 on the same host, and
// github.com serves its API from a separate host.
func (g *GitHub) webBase() string {
	if base := g.client.BaseURL; base != nil && base.Host != "api.github.com" {
		return base.Scheme + "://" + base.Host
	}
	return "https://github.com"
}

// diffAnchor is the fragment the files tab gives a line of one file's diff:
// the SHA-256 of the path, then R or L and the line.
//
// A comment's own id is only known once GitHub has stored it, and the summary
// is part of the same request that stores it, so the index points at the line
// in the diff rather than at the thread. The thread sits on that line.
func diffAnchor(path, side string, line int) string {
	sum := sha256.Sum256([]byte(path))
	s := "R"
	if side == SideLeft {
		s = "L"
	}
	return fmt.Sprintf("diff-%s%s%d", hex.EncodeToString(sum[:]), s, line)
}

// maxTableRows is how many findings the list shows open. More than this
// collapses, so a long review does not push everything else off the screen.
const maxTableRows = 12

// findingIndex lists the inline comments being published as a table, each
// linked to its line. Empty when there is nothing to list.
//
// Titles are flattened and escaped here as well as upstream: this is the place
// they enter a markdown link and a table cell, and a title is model-authored
// text taken from a diff the change's author controls.
func (g *GitHub) findingIndex(ref Ref, comments []Comment) string {
	if len(comments) == 0 {
		return ""
	}

	base := fmt.Sprintf("%s/%s/%s/pull/%d/files", g.webBase(),
		url.PathEscape(ref.Owner), url.PathEscape(ref.Repo), ref.Number)

	var b strings.Builder
	// The blank lines inside the div are what make GitHub read the table as
	// Markdown. Browsers centre a block table inside align="center", which a
	// bare Markdown table never is.
	b.WriteString("\n\n<div align=\"center\">\n\n")
	label := fmt.Sprintf("Findings (%d)", len(comments))
	collapse := len(comments) > maxTableRows
	if collapse {
		fmt.Fprintf(&b, "<details><summary><b>%s</b></summary>\n\n", label)
	} else {
		fmt.Fprintf(&b, "**%s**\n\n", label)
	}

	b.WriteString("| Severity | Finding | Location |\n|:-:|:--|:-:|\n")
	for _, c := range comments {
		title := indexTitle(c.Title)
		if title == "" {
			title = "(untitled)"
		}
		mark := c.Mark
		if mark == "" {
			mark = strings.TrimSpace(c.Severity)
			if mark != "" {
				mark = strings.ToUpper(mark[:1]) + mark[1:]
			}
		}
		fmt.Fprintf(&b, "| %s | [%s](%s#%s) | %s |\n",
			cell(mark), title, base, diffAnchor(c.Path, c.Side, c.Line),
			md.CodeCell(fmt.Sprintf("%s:%d", c.Path, c.Line)))
	}
	if collapse {
		b.WriteString("\n</details>\n")
	}
	b.WriteString("\n</div>\n")
	return b.String()
}

// cell keeps a severity mark inside one table cell. The mark is built by the renderer, an
// emoji chip or an image tag, and never holds text from a diff, so a pipe is all that could end
// the cell. A path or a title goes through md, which knows its own context.
func cell(s string) string {
	return strings.ReplaceAll(md.Flat(s), "|", `\|`)
}

// indexTitle makes a finding title the text of a link in a table cell: on one line, cut to
// a readable length, and shown exactly as it was typed. It is cut before it is escaped, so the
// cut never lands inside an escape.
func indexTitle(s string) string {
	s = md.Flat(s)
	if utf8.RuneCountInString(s) > maxIndexTitleRunes {
		r := []rune(s)
		s = string(r[:maxIndexTitleRunes-1]) + "…"
	}
	return md.Literal(s)
}
