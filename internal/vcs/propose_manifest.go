package vcs

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/google/go-github/v74/github"
)

// ManifestPath is the one file ProposeManifestChange writes. The learnings package owns the
// name, and a test in cmd/nitpick fails if the two differ.
const ManifestPath = ".nitpick/learnings/manifest.json"

// maxManifestBytes bounds what one proposal writes. A manifest holds at most a hundred entries of
// a few kilobytes each, so a larger body is not one this tool made.
const maxManifestBytes = 1 << 20

// manifestBranchPattern is the only shape a manifest proposal may name. It is disjoint from the
// fix branches, so neither capability can write to a ref the other owns.
var manifestBranchPattern = regexp.MustCompile(`^nitpick/learn/[a-z0-9][a-z0-9._-]*$`)

// ManifestProposal is one change to the learnings manifest on the default branch.
type ManifestProposal struct {
	// Base is the default branch's head as the manifest was read at it, and the parent of the
	// commit. The caller read the manifest it is replacing at this revision.
	Base string
	// Branch is a new ref, without refs/heads/.
	Branch string

	Message string
	Title   string
	Body    string

	// Content is the whole manifest. It is not merged here.
	Content []byte
}

// DefaultBranchHead returns the repository's default branch and the revision it points at. The
// accept step reads the manifest at this revision and hands it back to ProposeManifestChange as
// Base, which refuses if the branch has moved since.
func (g *GitHub) DefaultBranchHead(ctx context.Context, owner, repo string) (branch, sha string, err error) {
	if owner == "" || repo == "" {
		return "", "", errors.New("github: owner and repo are required")
	}
	meta, _, err := g.client.Repositories.Get(ctx, owner, repo)
	if err != nil {
		return "", "", fmt.Errorf("github: read %s/%s: %w", owner, repo, err)
	}
	branch = meta.GetDefaultBranch()
	if branch == "" {
		return "", "", fmt.Errorf("github: %s/%s reports no default branch", owner, repo)
	}
	head, _, err := g.client.Git.GetRef(ctx, owner, repo, "heads/"+branch)
	if err != nil {
		return "", "", fmt.Errorf("github: read the head of %s: %w", branch, err)
	}
	if sha = head.GetObject().GetSHA(); sha == "" {
		return "", "", fmt.Errorf("github: %s reports no head revision", branch)
	}
	return branch, sha, nil
}

// ProposeManifestChange publishes a replacement manifest as a branch and a draft pull request
// into the repository's default branch.
//
// This is the write the learning flow ends in, and it is as narrow as the flow allows. It writes
// one path, which a proposal about a pull request's own files may never write (ProposeChange
// refuses everything under .nitpick). It parents the commit on the default branch and refuses if
// that branch has moved since the manifest was read. It creates a ref and never moves one. It
// opens a draft, so the entry is active only when a person merges it, and an unapproved entry is
// still not in the trusted base.
func (g *GitHub) ProposeManifestChange(ctx context.Context, owner, repo string, p ManifestProposal) (*ProposedChange, error) {
	if owner == "" || repo == "" {
		return nil, errors.New("github: owner and repo are required")
	}
	if !manifestBranchPattern.MatchString(p.Branch) {
		return nil, fmt.Errorf("github: %q is not a branch a manifest change may create", p.Branch)
	}
	// A forge that reported no head would match an empty Base, so a blank one is refused here and
	// not left to the head comparison.
	if strings.TrimSpace(p.Base) == "" {
		return nil, errors.New("github: a manifest change needs the revision the manifest was read at")
	}
	if len(p.Content) == 0 || len(p.Content) > maxManifestBytes {
		return nil, errors.New("github: the manifest is empty or larger than one this tool writes")
	}

	meta, _, err := g.client.Repositories.Get(ctx, owner, repo)
	if err != nil {
		return nil, fmt.Errorf("github: read %s/%s: %w", owner, repo, err)
	}
	into := meta.GetDefaultBranch()
	if into == "" {
		return nil, fmt.Errorf("github: %s/%s reports no default branch", owner, repo)
	}
	head, _, err := g.client.Git.GetRef(ctx, owner, repo, "heads/"+into)
	if err != nil {
		return nil, fmt.Errorf("github: read the head of %s: %w", into, err)
	}
	if got := head.GetObject().GetSHA(); got != p.Base {
		return nil, fmt.Errorf("github: %w: read at %s, %s is now at %s", ErrHeadMoved, short(p.Base), into, short(got))
	}

	base, _, err := g.client.Git.GetCommit(ctx, owner, repo, p.Base)
	if err != nil {
		return nil, fmt.Errorf("github: read commit %s: %w", short(p.Base), err)
	}
	modes, err := g.treeModes(ctx, Ref{Owner: owner, Repo: repo}, base.GetTree().GetSHA())
	if err != nil {
		return nil, err
	}
	// The mode of a manifest that exists is kept, and one that is a symlink or a submodule is
	// refused: its content is a target or a revision, and writing a file over it is not what the
	// proposal says it does.
	mode := "100644"
	if existing, ok := modes[ManifestPath]; ok {
		if existing != "100644" && existing != "100755" {
			return nil, fmt.Errorf("github: %s is mode %s, which this does not write", ManifestPath, existing)
		}
		mode = existing
	}
	tree, _, err := g.client.Git.CreateTree(ctx, owner, repo, base.GetTree().GetSHA(), []*github.TreeEntry{{
		Path:    github.Ptr(ManifestPath),
		Mode:    github.Ptr(mode),
		Type:    github.Ptr("blob"),
		Content: github.Ptr(string(p.Content)),
	}})
	if err != nil {
		return nil, writeErr("create tree", err)
	}
	// Nothing to propose: the manifest already says this.
	if tree.GetSHA() == base.GetTree().GetSHA() {
		return nil, nil
	}
	commit, _, err := g.client.Git.CreateCommit(ctx, owner, repo, &github.Commit{
		Message: github.Ptr(p.Message),
		Tree:    &github.Tree{SHA: tree.SHA},
		Parents: []*github.Commit{{SHA: github.Ptr(p.Base)}},
	}, nil)
	if err != nil {
		return nil, writeErr("create commit", err)
	}

	fullRef := "refs/heads/" + p.Branch
	if _, _, err := g.client.Git.CreateRef(ctx, owner, repo, &github.Reference{
		Ref:    github.Ptr(fullRef),
		Object: &github.GitObject{SHA: commit.SHA},
	}); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "already exists") {
			return nil, fmt.Errorf("github: %w: %s", ErrRefExists, p.Branch)
		}
		return nil, writeErr("create "+fullRef, err)
	}

	// A re-read that fails is treated as moved, as ProposeChange does: opening the pull request
	// with no check on a transient error is the failure this guard is for.
	now, _, err := g.client.Git.GetRef(ctx, owner, repo, "heads/"+into)
	if err != nil || now.GetObject().GetSHA() != p.Base {
		if _, delErr := g.client.Git.DeleteRef(ctx, owner, repo, fullRef); delErr != nil {
			return nil, fmt.Errorf("github: %w: %s moved while the change was built, and %s could not be removed: %w", ErrHeadMoved, into, p.Branch, delErr)
		}
		return nil, fmt.Errorf("github: %w: %s moved while the change was built", ErrHeadMoved, into)
	}

	created, _, err := g.client.PullRequests.Create(ctx, owner, repo, &github.NewPullRequest{
		Title: github.Ptr(p.Title), Body: github.Ptr(p.Body), Head: github.Ptr(p.Branch), Base: github.Ptr(into),
		Draft: github.Ptr(true), MaintainerCanModify: github.Ptr(true),
	})
	if err != nil {
		if _, delErr := g.client.Git.DeleteRef(ctx, owner, repo, fullRef); delErr != nil {
			return nil, fmt.Errorf("github: open the pull request: %w, and %s could not be removed: %w", err, p.Branch, delErr)
		}
		return nil, writeErr("open the pull request", err)
	}
	return &ProposedChange{Branch: p.Branch, CommitSHA: commit.GetSHA(), Number: created.GetNumber(), URL: created.GetHTMLURL()}, nil
}

// RequiresReview reports whether an active repository rule makes a pull request into branch wait
// for at least one approving review. A review is what keeps a draft this tool opened from being
// merged by this tool: the App cannot approve its own pull request, so the rule holds only while
// the App is not on a bypass list, which a read with the App's permissions cannot see. This is
// therefore the necessary half of the check, and an operator still owns the bypass list.
//
// Only rulesets are read. Classic branch protection needs administration permission to read, which
// the App does not hold, so a repository protected only that way reports false and is refused.
func (g *GitHub) RequiresReview(ctx context.Context, owner, repo, branch string) (bool, error) {
	if owner == "" || repo == "" || branch == "" {
		return false, errors.New("github: owner, repo and branch are required")
	}
	rules, _, err := g.client.Repositories.GetRulesForBranch(ctx, owner, repo, branch, nil)
	if err != nil {
		return false, fmt.Errorf("github: read the rules for %s: %w", branch, err)
	}
	return rulesRequireReview(rules), nil
}

// rulesRequireReview is the decision RequiresReview makes, apart from the read.
func rulesRequireReview(rules *github.BranchRules) bool {
	if rules == nil {
		return false
	}
	for _, r := range rules.PullRequest {
		if r != nil && r.Parameters.RequiredApprovingReviewCount >= 1 {
			return true
		}
	}
	return false
}
