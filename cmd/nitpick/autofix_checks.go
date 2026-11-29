package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/nitpick-oss/nitpick/internal/autofix"
	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/execution"
	"github.com/nitpick-oss/nitpick/internal/fix"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

// checksVerifier runs the operator's selected checks against a candidate change, in the
// execution sandbox, and says what they printed. Nothing of the pull request runs here
// outside that sandbox.
//
// A check that cannot run, because execution is off, the runtime is missing or the
// snapshot cannot be read, is not a pass and not an error: the verdict says Ran is
// false, and the policy decides whether a change without a check may be proposed.
func checksVerifier(provider vcs.Provider, ref vcs.Ref, settings config.Execution, summary *strings.Builder) func(context.Context, map[string]string) (autofix.Verdict, error) {
	return func(ctx context.Context, edits map[string]string) (autofix.Verdict, error) {
		unavailable := func(err error) (autofix.Verdict, error) {
			// Error text can carry repository-controlled paths and host detail. It goes to
			// stderr for the operator and not to the forge.
			fmt.Fprintf(os.Stderr, "autofix checks unavailable: %v\n", err)
			return autofix.Verdict{}, nil
		}
		if !settings.Enabled || len(settings.Checks) == 0 {
			return autofix.Verdict{}, nil
		}
		runner, err := execution.NewRunner(settings.Policy())
		if err != nil {
			return unavailable(err)
		}
		snapshot, err := execution.ReadSnapshot(ctx, provider, ref)
		if err != nil {
			return unavailable(err)
		}
		patch := make(map[string][]byte, len(edits))
		for path, content := range edits {
			patch[path] = []byte(content)
		}
		summary.Reset()
		fmt.Fprintf(summary, "Selected checks at `%s` (runtime `%s`):\n", ref.Head, settings.Policy().Runtime)
		verdict := autofix.Verdict{Ran: true, Passed: true}
		var detail strings.Builder
		for _, profile := range settings.Checks {
			check := execution.Check{Kind: profile.Kind, Package: profile.Package}
			comparison, err := runner.RunPatch(ctx, snapshot, patch, check)
			if err != nil {
				return unavailable(err)
			}
			current := ref
			current.Head = ""
			pr, err := provider.PullRequest(ctx, current)
			if err != nil || pr == nil {
				return unavailable(fmt.Errorf("read the current head: %w", err))
			}
			// A result counts only if it was made for this snapshot, this patch and this
			// head, the same guard the fix path uses.
			if err := runner.VerifyPatch(comparison, snapshot, patch, check, pr.HeadSHA); err != nil {
				return unavailable(err)
			}
			cand := comparison.Candidate
			fmt.Fprintf(summary, "- `%s %s`: baseline **%s**, candidate **%s**\n", check.Kind, check.Package, comparison.Baseline.Status, cand.Status)
			if cand.Status != execution.Passed || cand.ExitCode != 0 || cand.OutputTruncated {
				verdict.Passed = false
				fmt.Fprintf(&detail, "%s %s: %s (exit %d)\n%s\n", check.Kind, check.Package, cand.Status, cand.ExitCode, string(cand.Output))
			}
		}
		verdict.Detail = tail(detail.String(), fix.MaxFeedback)
		return verdict, nil
	}
}

// tail is the last n bytes of s, which is where a build prints its verdict.
func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}
