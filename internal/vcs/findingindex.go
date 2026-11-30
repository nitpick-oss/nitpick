package vcs

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html"
	"net/url"
	"strings"
	"unicode/utf8"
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

// findingIndex lists the inline comments being published, each linked to its
// line, as a collapsed block for the review summary. Empty when there is
// nothing to list.
//
// Titles are flattened and escaped here as well as upstream: this is the place
// they enter a markdown link, and a title is model-authored text taken from a
// diff the change's author controls.
func (g *GitHub) findingIndex(ref Ref, comments []Comment) string {
	if len(comments) == 0 {
		return ""
	}

	base := fmt.Sprintf("%s/%s/%s/pull/%d/files", g.webBase(),
		url.PathEscape(ref.Owner), url.PathEscape(ref.Repo), ref.Number)

	var b strings.Builder
	fmt.Fprintf(&b, "\n<details><summary>%d inline finding(s)</summary>\n\n", len(comments))
	for _, c := range comments {
		title := indexTitle(c.Title)
		if title == "" {
			title = "(untitled)"
		}
		sev := strings.TrimSpace(c.Severity)
		if sev != "" {
			sev = strings.ToUpper(sev[:1]) + sev[1:] + ": "
		}
		fmt.Fprintf(&b, "- %s[%s](%s#%s) `%s:%d`\n",
			html.EscapeString(sev), title, base, diffAnchor(c.Path, c.Side, c.Line),
			strings.ReplaceAll(c.Path, "`", ""), c.Line)
	}
	b.WriteString("\n</details>\n")
	return b.String()
}

// indexTitle makes a finding title safe to be the text of a markdown link on
// one line.
func indexTitle(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > maxIndexTitleRunes {
		r := []rune(s)
		s = string(r[:maxIndexTitleRunes-1]) + "…"
	}
	s = html.EscapeString(s)
	return strings.NewReplacer("[", `\[`, "]", `\]`, "`", "'").Replace(s)
}
