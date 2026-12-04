package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
)

// reviewRuleReader is the part of the forge `learn check` needs.
type reviewRuleReader interface {
	DefaultBranchHead(ctx context.Context, owner, repo string) (branch, sha string, err error)
	RequiresReview(ctx context.Context, owner, repo, branch string) (bool, error)
}

// errLearnNotReady is returned when the check ran and the repository is not ready, so a script
// can tell that from a check that could not run.
var errLearnNotReady = errors.New("learning from replies is not safe to enable on this repository")

// runLearningCheck says whether the default branch's rules would let `learn accept` proceed. It
// reads them through the same methods the accept step does. A personal token can read more than
// the App can, so only the App's own credential gives the faithful answer. It cannot see the
// bypass list, and says so on a pass.
func runLearningCheck(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("learn check", flag.ContinueOnError)
	repository := fs.String("repository", "", "owner/repository to check")
	if err := fs.Parse(args); err != nil {
		return err
	}
	owner, repo, ok := strings.Cut(*repository, "/")
	if fs.NArg() != 0 || !ok || owner == "" || repo == "" {
		return errors.New("learn check requires -repository owner/repository")
	}
	gh, err := githubProvider("")
	if err != nil {
		return err
	}
	return checkReviewRule(ctx, gh, owner, repo, out)
}

// checkReviewRule is runLearningCheck apart from building the forge client.
func checkReviewRule(ctx context.Context, gh reviewRuleReader, owner, repo string, out io.Writer) error {
	branch, _, err := gh.DefaultBranchHead(ctx, owner, repo)
	if err != nil {
		return err
	}
	required, err := gh.RequiresReview(ctx, owner, repo, branch)
	if err != nil {
		return fmt.Errorf("could not read the rules on %s: %w", branch, err)
	}
	if !required {
		if _, err := fmt.Fprintf(out, "FAIL %s/%s: %s has no active ruleset requiring an approving review, so `learn accept` will refuse. "+
			"Classic branch protection is not read. Add a ruleset, with the app off its bypass list.\n", owner, repo, branch); err != nil {
			return err
		}
		return errLearnNotReady
	}
	_, err = fmt.Fprintf(out, "ok   %s/%s: %s requires an approving review. This cannot see the bypass list: confirm the app is not on it.\n",
		owner, repo, branch)
	return err
}
