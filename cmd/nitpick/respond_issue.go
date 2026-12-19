package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/nitpick-oss/nitpick/internal/converse"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

type issueForge interface {
	CreateIssue(ctx context.Context, ref vcs.Ref, title, body string, labels []string) (vcs.CreatedIssue, error)
	ThreadComments(ctx context.Context, ref vcs.Ref, rootID int64) ([]vcs.ThreadComment, error)
	ReplyToReviewComment(ctx context.Context, ref vcs.Ref, rootID int64, body string) error
	CommentOnPullRequest(ctx context.Context, ref vcs.Ref, body string) error
	React(ctx context.Context, ref vcs.Ref, commentID int64, inline bool, reaction string) error
}

func runCreateIssue(ctx context.Context, gh issueForge, ref vcs.Ref, ev *converse.Event, text, mention string) error {
	extra := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), "issue"))
	if strings.EqualFold(strings.TrimSpace(text), "issue") {
		extra = ""
	}
	if !ev.Inline && extra == "" {
		return gh.CommentOnPullRequest(ctx, ref, fmt.Sprintf("@%s `%s issue` on a conversation comment needs a short title (for example `%s issue Track retry timeout`), or run it inside an inline finding thread.", ev.Author, mention, mention))
	}

	var title, detail string
	if ev.Inline {
		thread, err := gh.ThreadComments(ctx, ref, ev.RootID)
		if err != nil {
			_ = gh.React(ctx, ref, ev.CommentID, ev.Inline, "confused")
			return err
		}
		rootBody := ""
		if len(thread) > 0 {
			rootBody = strings.TrimSpace(thread[0].Body)
		}
		if extra != "" {
			title = extra
		} else {
			title = issueTitleFromFinding(ev.Path, ev.Line, rootBody)
		}
		var b strings.Builder
		fmt.Fprintf(&b, "Tracked from pull request #%d (`%s:%d`), requested by @%s.\n", ref.Number, ev.Path, ev.Line, ev.Author)
		if rootBody != "" {
			b.WriteString("\n### Original finding\n\n")
			b.WriteString(rootBody)
			b.WriteString("\n")
		}
		detail = b.String()
	} else {
		title = extra
		detail = fmt.Sprintf("Tracked from pull request #%d, requested by @%s.\n", ref.Number, ev.Author)
	}

	created, err := gh.CreateIssue(ctx, ref, title, detail, nil)
	if err != nil {
		_ = gh.React(ctx, ref, ev.CommentID, ev.Inline, "confused")
		return err
	}
	reply := fmt.Sprintf("@%s Opened #%d (%s) to track this.", ev.Author, created.Number, created.URL)
	if ev.Inline {
		if err := gh.ReplyToReviewComment(ctx, ref, ev.RootID, reply); err != nil {
			return err
		}
	} else {
		if err := gh.CommentOnPullRequest(ctx, ref, reply); err != nil {
			return err
		}
	}
	return gh.React(ctx, ref, ev.CommentID, ev.Inline, "+1")
}

func issueTitleFromFinding(filePath string, line int, rootBody string) string {
	for _, raw := range strings.Split(rootBody, "\n") {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "<!--") || strings.HasPrefix(trimmed, "<details") {
			continue
		}
		// Strip markdown bold/heading markers from nitpick's first finding line.
		cleaned := strings.TrimLeft(trimmed, "#*!>- ")
		cleaned = strings.ReplaceAll(cleaned, "**", "")
		cleaned = strings.TrimSpace(cleaned)
		if cleaned != "" {
			if runes := []rune(cleaned); len(runes) > 100 {
				cleaned = string(runes[:100]) + "..."
			}
			return fmt.Sprintf("nitpick: %s (%s:%d)", cleaned, filePath, line)
		}
	}
	return fmt.Sprintf("nitpick: follow up on %s:%d", filePath, line)
}
