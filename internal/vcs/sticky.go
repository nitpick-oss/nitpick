package vcs

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/go-github/v74/github"
)

// stickyMarker identifies the one pull request comment a sticky thread keeps
// editing. It is separate from the bot marker, which every comment carries.
const stickyMarker = "<!-- nitpick-sticky -->"

// upsertSticky writes body into the bot's sticky comment on the pull request,
// creating it when there is none, and returns the comment's address.
//
// A comment counts as the sticky one only when this bot wrote it and it carries
// the marker. The marker alone is not enough: anyone can paste it into a
// comment, and the next round would then edit a stranger's words, which GitHub
// would refuse and this run would take for a failure.
func (g *GitHub) upsertSticky(ctx context.Context, ref Ref, body string) (string, error) {
	actor, err := g.postingActor(ctx)
	if err != nil {
		return "", err
	}

	full := body + "\n" + g.Bot + "\n" + stickyMarker

	opts := &github.IssueListCommentsOptions{ListOptions: github.ListOptions{PerPage: 100}}
	var existing *github.IssueComment
	for existing == nil {
		comments, resp, err := g.client.Issues.ListComments(ctx, ref.Owner, ref.Repo, ref.Number, opts)
		if err != nil {
			return "", fmt.Errorf("github: list comments on %s: %w", ref, err)
		}
		for _, c := range comments {
			if c.GetUser().GetID() == actor && strings.HasSuffix(strings.TrimSpace(c.GetBody()), stickyMarker) {
				existing = c
				break
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}

	if existing != nil {
		edited, _, err := g.client.Issues.EditComment(ctx, ref.Owner, ref.Repo, existing.GetID(),
			&github.IssueComment{Body: github.Ptr(full)})
		if err != nil {
			return "", fmt.Errorf("github: edit summary comment on %s: %w", ref, err)
		}
		return edited.GetHTMLURL(), nil
	}

	created, _, err := g.client.Issues.CreateComment(ctx, ref.Owner, ref.Repo, ref.Number,
		&github.IssueComment{Body: github.Ptr(full)})
	if err != nil {
		return "", fmt.Errorf("github: create summary comment on %s: %w", ref, err)
	}
	return created.GetHTMLURL(), nil
}

// moveSummaryToSticky returns the review body for a sticky thread: the summary
// goes to the sticky comment and the review keeps a line pointing at it. The
// markers PriorReview reads back are added to the body by the caller, so they
// stay on the review whichever way the summary went.
//
// Any failure returns the summary unchanged. A sticky comment that could not be
// written must cost the reader nothing but the convenience, never the summary.
func (g *GitHub) moveSummaryToSticky(ctx context.Context, ref Ref, review Review, summary string, comments int) string {
	if !review.Sticky || strings.TrimSpace(summary) == "" {
		return summary
	}
	bounded := boundSummary(summary, maxSummaryBytes-reservedMarkerBytes)
	link, err := g.upsertSticky(ctx, ref, bounded)
	if err != nil || link == "" {
		return summary
	}
	if comments == 0 {
		return fmt.Sprintf("Summary: %s", link)
	}
	return fmt.Sprintf("Summary: %s\n\n%d inline comment(s) below.", link, comments)
}
