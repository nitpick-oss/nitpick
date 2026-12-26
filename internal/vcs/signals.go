package vcs

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// ErrRateLimited and ErrReadRefused separate the two forge failures an operator can act on from
// any other, so a collector that read nothing can say which of them stopped it. ErrReadRefused is
// not ErrForbidden, which says a token may not publish.
var (
	ErrRateLimited = errors.New("the forge is rate limiting this credential")
	ErrReadRefused = errors.New("the forge refused this credential a read")
)

// maxFactPullRequests is the most merged pull requests one read asks for, which is what GraphQL
// allows in one page.
const maxFactPullRequests = 100

// ThreadFact is what the forge records about one review thread of one merged pull request. It
// carries no comment text: the root comment is read for the markers this reviewer writes into it
// and nothing else, so nothing a person typed reaches the value.
type ThreadFact struct {
	PullRequest int
	PRAuthor    string
	// Fork is true when the pull request came from a fork, where a resolver's identity may be
	// withheld, so a caller can see whether it is.
	Fork       bool
	Path       string
	Resolved   bool
	ResolvedBy string
	// Outdated is the forge's own statement that the line the thread was on has since changed.
	Outdated bool
	// Ours is true when the root comment was written by this reviewer and carries its fingerprint.
	// Both are required, so a person pasting a copy of a finding does not make a thread ours.
	Ours        bool
	Class       string
	Fingerprint string
}

// ThreadFacts is one read of the review threads of a repository's recent merged pull requests.
type ThreadFacts struct {
	Facts        []ThreadFact
	PullRequests int
	// Truncated counts pull requests with more threads than one page, whose later threads were
	// not read.
	Truncated int
}

// MergedThreadFacts reads the review threads of the last pull requests merged in a repository.
func (g *GitHub) MergedThreadFacts(ctx context.Context, owner, repo string, last int) (*ThreadFacts, error) {
	if owner == "" || repo == "" {
		return nil, errors.New("github: a repository is required")
	}
	if last <= 0 || last > maxFactPullRequests {
		return nil, fmt.Errorf("github: read between 1 and %d pull requests", maxFactPullRequests)
	}
	actor, err := g.postingActor(ctx)
	if err != nil {
		return nil, classifyForgeError(err)
	}
	var resp struct {
		Repository struct {
			PullRequests struct {
				Nodes []struct {
					Number            int  `json:"number"`
					IsCrossRepository bool `json:"isCrossRepository"`
					Author            *struct {
						Login string `json:"login"`
					} `json:"author"`
					ReviewThreads struct {
						PageInfo struct {
							HasNextPage bool `json:"hasNextPage"`
						} `json:"pageInfo"`
						Nodes []struct {
							IsResolved bool   `json:"isResolved"`
							IsOutdated bool   `json:"isOutdated"`
							Path       string `json:"path"`
							ResolvedBy *struct {
								Login string `json:"login"`
							} `json:"resolvedBy"`
							Comments struct {
								Nodes []struct {
									Body   string `json:"body"`
									Author *struct {
										DatabaseID int64 `json:"databaseId"`
									} `json:"author"`
								} `json:"nodes"`
							} `json:"comments"`
						} `json:"nodes"`
					} `json:"reviewThreads"`
				} `json:"nodes"`
			} `json:"pullRequests"`
		} `json:"repository"`
	}
	const query = `query($owner:String!,$name:String!,$last:Int!){repository(owner:$owner,name:$name){
pullRequests(states:MERGED,last:$last){nodes{number isCrossRepository author{login}
reviewThreads(first:100){pageInfo{hasNextPage} nodes{isResolved isOutdated path resolvedBy{login}
comments(first:1){nodes{body author{__typename login ... on User{databaseId} ... on Bot{databaseId}}}}}}}}}}`
	if err := g.graphql(ctx, query, map[string]any{"owner": owner, "name": repo, "last": last}, &resp); err != nil {
		return nil, classifyForgeError(err)
	}

	out := &ThreadFacts{}
	for _, pr := range resp.Repository.PullRequests.Nodes {
		out.PullRequests++
		if pr.ReviewThreads.PageInfo.HasNextPage {
			out.Truncated++
		}
		author := ""
		if pr.Author != nil {
			author = pr.Author.Login
		}
		for _, t := range pr.ReviewThreads.Nodes {
			fact := ThreadFact{PullRequest: pr.Number, PRAuthor: author, Fork: pr.IsCrossRepository,
				Path: t.Path, Resolved: t.IsResolved, Outdated: t.IsOutdated}
			if t.ResolvedBy != nil {
				fact.ResolvedBy = t.ResolvedBy.Login
			}
			if len(t.Comments.Nodes) > 0 {
				root := t.Comments.Nodes[0]
				if root.Author != nil && root.Author.DatabaseID == actor && strings.Contains(root.Body, g.Bot) {
					if fingerprint, class, ok := parseFingerprint(root.Body); ok {
						fact.Ours, fact.Fingerprint, fact.Class = true, fingerprint, class
					}
				}
			}
			out.Facts = append(out.Facts, fact)
		}
	}
	return out, nil
}

// sameAccount compares two logins the way the forge's two APIs spell them: REST names an app's
// account with a [bot] suffix and GraphQL does not.
func sameAccount(a, b string) bool {
	norm := func(s string) string { return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(s), "[bot]")) }
	return norm(a) != "" && norm(a) == norm(b)
}

// SameAccount is sameAccount for callers outside the package that hold two spellings of a login.
func SameAccount(a, b string) bool { return sameAccount(a, b) }

func classifyForgeError(err error) error {
	text := strings.ToLower(err.Error())
	switch {
	case strings.Contains(text, "rate limit") || strings.Contains(text, "429"):
		return fmt.Errorf("%w: %w", ErrRateLimited, err)
	case strings.Contains(text, "403") || strings.Contains(text, "forbidden") || strings.Contains(text, "resource not accessible"):
		return fmt.Errorf("%w: %w", ErrReadRefused, err)
	}
	return err
}
