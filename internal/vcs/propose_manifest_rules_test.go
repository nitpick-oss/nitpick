package vcs

import (
	"testing"

	"github.com/google/go-github/v74/github"
)

func TestOnlyAPullRequestRuleThatNeedsAnApprovalCountsAsRequiringReview(t *testing.T) {
	withCount := func(n int) *github.BranchRules {
		return &github.BranchRules{PullRequest: []*github.PullRequestBranchRule{
			{Parameters: github.PullRequestRuleParameters{RequiredApprovingReviewCount: n}},
		}}
	}
	cases := []struct {
		name  string
		rules *github.BranchRules
		want  bool
	}{
		{"no rules", nil, false},
		{"rules without a pull request rule", &github.BranchRules{Deletion: []*github.BranchRuleMetadata{{}}}, false},
		{"a pull request rule asking for no approvals", withCount(0), false},
		{"a pull request rule asking for one approval", withCount(1), true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := rulesRequireReview(c.rules); got != c.want {
				t.Errorf("rulesRequireReview = %v, want %v", got, c.want)
			}
		})
	}
}
