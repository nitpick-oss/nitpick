package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nitpick-oss/nitpick/internal/autofix"
	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/fix"
	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/review"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

// fixBranchPrefix is what every branch this tool proposes starts with.
const fixBranchPrefix = "nitpick/fix/"

// autofixForge is what a pass needs of the forge. *vcs.GitHub is one.
type autofixForge interface {
	vcs.Provider
	FixBranches(ctx context.Context, ref vcs.Ref) ([]string, error)
	PriorReview(ctx context.Context, ref vcs.Ref) (*vcs.PriorReview, error)
	FileContent(ctx context.Context, ref vcs.Ref, path string) ([]byte, error)
	TreePaths(ctx context.Context, ref vcs.Ref) ([]string, error)
	OwnComments(ctx context.Context, ref vcs.Ref, text string) ([]string, error)
	ProposeChange(ctx context.Context, ref vcs.Ref, p vcs.Proposal) (*vcs.ProposedChange, error)
	CommentOnPullRequest(ctx context.Context, ref vcs.Ref, body string) error
}

// runAutofix fixes published findings without anyone asking, under review.autofix. It
// is the only command that writes to a repository unprompted, so it asks for less than
// the commands that write because someone asked: it works only on findings a policy
// selects, only on changes that pass the configured checks, and never on a fork.
func runAutofix(ctx context.Context, args []string) error {
	var (
		f         reviewFlags
		eventPath string
		number    int
		dry       bool
	)
	fs := flag.NewFlagSet("autofix", flag.ContinueOnError)
	fs.StringVar(&f.repo, "repo", ".", "repository root (the checkout)")
	fs.StringVar(&f.configPath, "config", "", "path to .nitpick.yaml (default: <repo>/.nitpick.yaml)")
	fs.StringVar(&f.owner, "owner", "", "GitHub repository owner (default: GITHUB_REPOSITORY)")
	fs.StringVar(&f.repoName, "repo-name", "", "GitHub repository name (default: GITHUB_REPOSITORY)")
	fs.IntVar(&number, "pr", 0, "the pull request (default: read from the event)")
	fs.StringVar(&eventPath, "event", os.Getenv("GITHUB_EVENT_PATH"), "the event payload (default: GITHUB_EVENT_PATH)")
	fs.BoolVar(&dry, "dry-run", false, "work out the fix and say what would be proposed, and write nothing")
	fs.BoolVar(&f.verbose, "v", false, "verbose logging")
	fs.StringVar(&f.logFormat, "log-format", "text", "log format: text or json")
	f.gateway.register(fs)
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "Usage: nitpick autofix [flags]\n\nFixes the findings a review published on a pull request, without being asked, when\nreview.autofix.enabled is set in the base configuration. It applies the exact replacement a\nfinding carries, asks the fix model for the rest when review.autofix.use_model is set,\nchecks the result, and opens a draft pull request only if the checks pass.\n\nFlags:")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	repo, err := filepath.Abs(f.repo)
	if err != nil {
		return err
	}
	cfg, err := loadConfig(repo, f.configPath)
	if err != nil {
		return err
	}
	ref, err := autofixRef(&f, number, eventPath)
	if err != nil {
		return err
	}
	gh, err := githubProvider(repo)
	if err != nil {
		return err
	}
	log := newLogger(f.verbose, f.logFormat)
	ctx, err = gatewayContextWithFlags(ctx, cfg, f.gateway, log, openStore(), time.Now())
	if err != nil {
		return err
	}
	return autofixPass(ctx, gh, cfg, repo, ref, dry, log, os.Stdout)
}

// autofixRef names the pull request: the -pr flag, or the one the event is about.
func autofixRef(f *reviewFlags, number int, eventPath string) (vcs.Ref, error) {
	owner, name := f.owner, f.repoName
	if owner == "" || name == "" {
		if o, n, ok := strings.Cut(os.Getenv("GITHUB_REPOSITORY"), "/"); ok {
			owner, name = o, n
		}
	}
	if owner == "" || name == "" {
		return vcs.Ref{}, errors.New("autofix needs -owner and -repo-name, or GITHUB_REPOSITORY")
	}
	if number <= 0 {
		if eventPath == "" {
			return vcs.Ref{}, errors.New("autofix needs -pr, or an event that names a pull request")
		}
		payload, err := os.ReadFile(eventPath)
		if err != nil {
			return vcs.Ref{}, err
		}
		n, err := pullRequestInEvent(payload)
		if err != nil {
			return vcs.Ref{}, err
		}
		number = n
	}
	return vcs.Ref{Owner: owner, Repo: name, Number: number}, nil
}

// pullRequestInEvent reads the pull request number from a pull_request event or from a
// workflow_run event of a run that was made for one.
func pullRequestInEvent(payload []byte) (int, error) {
	var ev struct {
		Number      int `json:"number"`
		PullRequest struct {
			Number int `json:"number"`
		} `json:"pull_request"`
		WorkflowRun struct {
			PullRequests []struct {
				Number int `json:"number"`
			} `json:"pull_requests"`
		} `json:"workflow_run"`
	}
	if err := json.Unmarshal(payload, &ev); err != nil {
		return 0, fmt.Errorf("the event is not JSON: %w", err)
	}
	switch {
	case ev.PullRequest.Number > 0:
		return ev.PullRequest.Number, nil
	case len(ev.WorkflowRun.PullRequests) == 1 && ev.WorkflowRun.PullRequests[0].Number > 0:
		return ev.WorkflowRun.PullRequests[0].Number, nil
	case len(ev.WorkflowRun.PullRequests) > 1:
		return 0, errors.New("the run was made for more than one pull request; name one with -pr")
	case ev.Number > 0:
		return ev.Number, nil
	}
	return 0, errors.New("the event names no pull request")
}

// autofixPass is one pass over one pull request. It says what it did on out, and a pass
// that proposes nothing is a normal result and not an error.
func autofixPass(ctx context.Context, gh autofixForge, cfg *config.Config, repo string, ref vcs.Ref, dry bool, log *slog.Logger, out io.Writer) error {
	pr, err := gh.PullRequest(ctx, ref)
	if err != nil {
		return err
	}
	if refusal := autofixRefusal(pr); refusal != "" {
		log.Info("autofix does nothing here", "reason", refusal)
		say(out, "autofix: not run (%s)\n", refusal)
		return nil
	}

	// A change may not supply the policy it is fixed under. A pull request that could turn
	// on auto-fix, empty the denied paths or switch off the checks for itself would hold
	// the keys to its own write. This is the same resolution `respond` uses.
	policy, _, err := respondPolicy(ctx, gh, repo, cfg, ref, log)
	if err != nil {
		return err
	}
	ac := policy.Review.Autofix
	if !ac.Enabled {
		say(out, "autofix: not run (review.autofix.enabled is off in the base configuration)\n")
		return nil
	}

	existing, err := gh.FixBranches(ctx, ref)
	if err != nil {
		return err
	}
	if len(existing) >= ac.PerPullRequest() {
		reason := fmt.Sprintf("%d fix branch(es) already exist for this pull request, at the cap of %d", len(existing), ac.PerPullRequest())
		say(out, "autofix: not run (%s)\n", reason)
		return nil
	}

	prior, err := gh.PriorReview(ctx, ref)
	if err != nil {
		return err
	}
	// A finding's line numbers hold for the revision it was made on. If the pull request
	// has moved since, a suggestion would replace the wrong lines, so wait for a review of
	// this head. The review that finishes next runs this again.
	if prior.Head != pr.HeadSHA {
		say(out, "autofix: not run (the latest completed review is of %q and the pull request is at %q)\n", short(prior.Head), short(pr.HeadSHA))
		return nil
	}
	comments := make([]autofix.Comment, 0, len(prior.Comments))
	for _, c := range prior.Comments {
		partial := review.PartialConfirmation(c.Body)
		comments = append(comments, autofix.Comment{
			Path: c.Path, Line: c.Line, StartLine: c.StartLine, Fingerprint: c.Fingerprint,
			Class: c.Class, Severity: c.Severity, Body: c.Body,
			Unsettled: strings.Contains(c.Body, review.NotSettled) && !partial, Partial: partial,
		})
	}
	pol := autofixPolicy(ac)
	cands, skipped := pol.Select(comments)

	// A finding whose fix was already proposed is left alone, whether or not its branch still
	// exists, and before any model is asked. A listing that fails ends the pass: carrying on
	// could propose a fix a second time.
	records, err := gh.OwnComments(ctx, ref, autofix.RecordPrefix)
	if err != nil {
		return err
	}
	if done := autofix.AlreadyProposed(records); len(done) > 0 {
		kept := cands[:0:0]
		for _, c := range cands {
			if done[autofix.RecordFingerprint(c.Finding.Fingerprint)] {
				skipped = append(skipped, autofix.Skip{Path: c.Finding.Path, Line: c.Finding.Line, Fingerprint: c.Finding.Fingerprint,
					Reason: "a fix for it was already proposed on this pull request"})
				continue
			}
			kept = append(kept, c)
		}
		cands = kept
	}

	var checksText strings.Builder
	atHead := ref.At(pr.HeadSHA)
	deps := autofix.Deps{
		Read: func(ctx context.Context, path string) (string, error) {
			b, err := gh.FileContent(ctx, atHead, path)
			return string(b), err
		},
		Verify: checksVerifier(gh, atHead, policy.Execution, &checksText),
		Guards: autofix.Guards{
			DeniedPaths: ac.DeniedPaths, MaxFiles: ac.MaxFiles, MaxChangedLines: ac.MaxChangedLines,
			MaxFileBytes: autofix.DefaultGuards().MaxFileBytes,
		},
	}
	if deps.Guards.MaxFiles == 0 {
		deps.Guards.MaxFiles = autofix.DefaultGuards().MaxFiles
	}
	if deps.Guards.MaxChangedLines == 0 {
		deps.Guards.MaxChangedLines = autofix.DefaultGuards().MaxChangedLines
	}
	if ac.UseModel {
		if spec, ok := policy.Models.ResolveFix(); ok {
			client, err := llm.BuildContext(ctx, spec)
			if err != nil {
				return err
			}
			client.SetLogger(log)
			if err := attachClientTracer(client, policy.Observability, log); err != nil {
				return err
			}
			deps.Model = func(ctx context.Context, r fix.Request) (fix.Result, error) {
				return fix.Apply(llm.WithCallRole(ctx, "fix"), client, r)
			}
			if ac.Agentic || ac.EscalateToAgent || ac.VerifyCompleteness {
				clients := roleClients{Implement: client}
				for _, role := range []struct {
					into    **llm.Client
					resolve func() (config.ModelSpec, bool)
				}{
					{&clients.Review, policy.Models.ResolveFixReview},
					{&clients.Critic, policy.Models.ResolveFixCritic},
				} {
					rspec, _ := role.resolve()
					c, err := llm.BuildContext(ctx, rspec)
					if err != nil {
						return err
					}
					c.SetLogger(log)
					if err := attachClientTracer(c, policy.Observability, log); err != nil {
						return err
					}
					*role.into = c
				}
				deps.Roles = rolesFor(gh, atHead, clients, ac, deps.Guards.DeniedPaths, out)
			}
		}
	}

	rep, err := autofix.Run(ctx, pol, cands, skipped, deps)
	if err != nil {
		return err
	}
	say(out, "%s", rep.Summary())
	if rep.Outcome != autofix.Proposed {
		return nil
	}
	if dry {
		say(out, "autofix: dry run, would propose %d file(s)\n", len(rep.Edits))
		return nil
	}
	// The same guards, once more, on the exact edits about to be written.
	if v := deps.Guards.Check(rep.Before, rep.Edits); v != nil {
		say(out, "autofix: refused at the write (%s)\n", v.Error())
		return nil
	}
	return autofixPropose(ctx, gh, ref, pr, rep, checksText.String(), out)
}

// autofixRefusal says why a pull request is not one to fix, or "" when it is.
func autofixRefusal(pr *vcs.PullRequest) string {
	switch {
	case pr.HeadRepo == "" || pr.BaseRepo == "" || pr.HeadRepo != pr.BaseRepo:
		// Before anything is read: a fork's code and comments are the least trusted input
		// there is, and a write token must never act on them.
		return "the pull request comes from a fork"
	case strings.HasPrefix(pr.HeadRef, fixBranchPrefix):
		return "the pull request is itself a fix this tool opened"
	case pr.Closed:
		return "the pull request is closed"
	}
	return ""
}

func autofixPolicy(ac config.Autofix) autofix.Policy {
	return autofix.Policy{
		MinSeverity:        strings.ToLower(strings.TrimSpace(ac.MinSeverity)),
		Classes:            ac.Classes,
		MaxFindings:        ac.MaxFindings,
		MaxAttempts:        ac.MaxAttempts,
		UseModel:           ac.UseModel,
		Agentic:            ac.Agentic && ac.UseModel,
		VerifyCompleteness: ac.VerifyCompleteness && ac.UseModel,
		EscalateToAgent:    ac.EscalateToAgent && ac.UseModel && !ac.Agentic,
		MaxRounds:          ac.AgentRounds,
		AddTests:           ac.AddsTests(),
		RequireChecks:      ac.RequireChecks,
		FixPartial:         ac.FixPartial,
	}
}

// autofixPropose writes the change as a draft pull request and links it from the pull
// request it fixes.
func autofixPropose(ctx context.Context, gh autofixForge, ref vcs.Ref, pr *vcs.PullRequest, rep autofix.Report, checks string, out io.Writer) error {
	branch := fmt.Sprintf("%s%d-%s", fixBranchPrefix, ref.Number, autofix.BranchKey(rep.Fixed))
	body := autofix.Body(rep, ref.Number, pr.HeadSHA, checks)
	title := fmt.Sprintf("fix: apply %d finding(s) from #%d automatically", len(rep.Fixed), ref.Number)
	edits := make([]vcs.FileEdit, 0, len(rep.Edits))
	allow := make([]string, 0, len(rep.Edits))
	for path, content := range rep.Edits {
		edits = append(edits, vcs.FileEdit{Path: path, Content: []byte(content)})
		allow = append(allow, path)
	}
	change, err := gh.ProposeChange(ctx, ref, vcs.Proposal{
		Base: pr.HeadSHA, Branch: branch, Into: pr.HeadRef, Title: title, Body: body,
		Message: title + "\n\n" + body, Edits: edits, AllowPaths: allow,
	})
	switch {
	case errors.Is(err, vcs.ErrRefExists):
		say(out, "autofix: %s already exists, so this is a repeat and nothing was written\n", branch)
		return nil
	case errors.Is(err, vcs.ErrHeadMoved):
		say(out, "autofix: the pull request moved while the fix was made, so nothing was written\n")
		return nil
	case err != nil:
		return err
	case change == nil:
		say(out, "autofix: the change was empty, so nothing was written\n")
		return nil
	}
	say(out, "autofix: opened %s\n", change.URL)
	fps := make([]string, 0, len(rep.Fixed))
	for _, it := range rep.Fixed {
		fps = append(fps, it.Candidate.Finding.Fingerprint)
	}
	return gh.CommentOnPullRequest(ctx, ref, fmt.Sprintf("I opened %s as a draft with fixes for %d finding(s). No one asked for it: auto-fix is on for this repository.\n\n%s",
		change.URL, len(rep.Fixed), autofix.Record(autofix.BranchKey(rep.Fixed), fps)))
}

// say writes a line of the pass's output. A closed output is not a failed pass, so the
// write error is dropped.
func say(w io.Writer, format string, a ...any) { _, _ = fmt.Fprintf(w, format, a...) }

// short is the first seven characters of a revision, or "none".
func short(rev string) string {
	if rev == "" {
		return "none"
	}
	if len(rev) > 7 {
		return rev[:7]
	}
	return rev
}
