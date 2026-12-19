package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/converse"
	"github.com/nitpick-oss/nitpick/internal/diff"
	"github.com/nitpick-oss/nitpick/internal/learnings"
	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

// runRespond answers a comment that mentioned the reviewer. It reads the
// GitHub event that carried the comment (the Actions environment, or
// -event), works out what was asked, and either reviews the pull request
// again, resolves the thread, or answers the question in the thread with
// the change and the thread as context.
// envRespondOnly names the one kind of request a workflow answers. The learn workflow sets it,
// because it can write and its gate is looser than the parser.
const envRespondOnly = "NITPICK_RESPOND_ONLY"

// What settleRequest decided about a comment.
const (
	skipNone         = ""
	skipNotAddressed = "not addressed"
	skipOtherKind    = "other kind"
)

// settleRequest reads the request again against the mention the accepted policy names, and holds
// a workflow that answers only one kind to that kind.
//
// The mention is the parser's origin, not a yes-or-no gate: the verb is read relative to it, so a
// change setting `mention: please` turns a maintainer's "please fix all of these" into a fix that
// writes to the repository. The first parse is a pre-filter that may over-match and now cannot
// over-act. The restriction is checked on what this returns, so a mention the change chose cannot
// turn an acceptance into another kind after the check.
//
// Unset, NITPICK_RESPOND_ONLY restricts nothing, as in the read-only workflows.
func settleRequest(body string, fromFile bool, mention, policyMention string, kind converse.Kind, text string) (converse.Kind, string, string, string) {
	if fromFile && policyMention != mention {
		k, t, ok := converse.Command(body, policyMention)
		if !ok {
			return kind, text, mention, skipNotAddressed
		}
		kind, text, mention = k, t, policyMention
	}
	if only := os.Getenv(envRespondOnly); only != "" && string(kind) != only {
		return kind, text, mention, skipOtherKind
	}
	return kind, text, mention, skipNone
}

// capForge is what enforceAnswerCap needs of a forge.
type capForge interface {
	CountAnswers(ctx context.Context, ref vcs.Ref) (int, error)
	ReplyToReviewComment(ctx context.Context, ref vcs.Ref, commentID int64, body string) error
}

// enforceAnswerCap reports whether review.respond.max_per_pull_request is spent. A spent cap
// stays silent for every kind but an accept, because a person who typed a hash expects an
// outcome and would otherwise see nothing happen. That one notice carries no AnswerMarker, so it
// does not count toward the cap it reports.
func enforceAnswerCap(ctx context.Context, gh capForge, policy *config.Config, ref vcs.Ref, ev *converse.Event, kind converse.Kind, log *slog.Logger) (bool, error) {
	cap := policy.Review.Respond.MaxPerPullRequest
	if cap <= 0 {
		return false, nil
	}
	answered, err := gh.CountAnswers(ctx, ref)
	switch {
	case err != nil && !callsAModel(kind):
		log.Warn("could not count prior answers; this comment calls no model, so it carries on",
			"error", err, "cap", cap, "kind", kind)
		return false, nil
	case err != nil:
		// The cap exists to bound model spend, and a count that cannot be read cannot show the cap
		// is unspent, so a kind that calls a model stops. Silent, like a spent cap: a notice here
		// would itself be an answer nobody counted.
		log.Warn("could not count prior answers, so this comment is not answered",
			"error", err, "cap", cap, "kind", kind)
		return true, nil
	case answered < cap:
		return false, nil
	}
	log.Info("this pull request has had its answers", "answered", answered, "cap", cap)
	if kind == converse.KindAcceptLearning && ev.Inline {
		notice := fmt.Sprintf("@%s Nothing was proposed: this pull request has used its %d answers (`review.respond.max_per_pull_request`).", ev.Author, cap)
		return true, gh.ReplyToReviewComment(ctx, ref, ev.RootID, notice)
	}
	return true, nil
}

// callsAModel is whether answering this kind spends model credit. Resolve,
// accept-learning, and issue change the forge and nothing else, which is why
// a cap that bounds spend does not need to stop them when it cannot be read.
func callsAModel(kind converse.Kind) bool {
	return kind != converse.KindResolve && kind != converse.KindAcceptLearning && kind != converse.KindIssue
}

func runRespond(ctx context.Context, args []string) error {
	var (
		f         reviewFlags
		eventPath string
		eventName string
		mention   string
	)
	fs := flag.NewFlagSet("respond", flag.ContinueOnError)
	fs.StringVar(&f.repo, "repo", ".", "repository root (the checkout)")
	fs.StringVar(&f.configPath, "config", "", "path to .nitpick.yaml (default: <repo>/.nitpick.yaml)")
	fs.StringVar(&eventPath, "event", os.Getenv("GITHUB_EVENT_PATH"), "the event payload (default: GITHUB_EVENT_PATH)")
	fs.StringVar(&eventName, "event-name", os.Getenv("GITHUB_EVENT_NAME"), "the event name (default: GITHUB_EVENT_NAME)")
	fs.StringVar(&mention, "mention", "", "the handle to answer to (default: review.mention, @nitpick-review)")
	fs.StringVar(&f.owner, "owner", "", "GitHub repository owner (default: GITHUB_REPOSITORY)")
	fs.StringVar(&f.repoName, "repo-name", "", "GitHub repository name (default: GITHUB_REPOSITORY)")
	fs.BoolVar(&f.verbose, "v", false, "verbose logging")
	fs.StringVar(&f.logFormat, "log-format", "text", "log format: text or json")
	f.gateway.register(fs)
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "Usage: nitpick respond [flags]\n\nAnswers a pull request comment that mentions the reviewer: \"@nitpick-review review\" resumes the review,\n\"@nitpick-review restart-review\" starts a fresh review,\n\"@nitpick-review resolve\" on a thread resolves it, anything else is a question answered in the thread.\nRuns inside GitHub Actions on issue_comment and pull_request_review_comment events.\n\nFlags:")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if eventPath == "" {
		return errors.New("no event: set GITHUB_EVENT_PATH or -event")
	}
	payload, err := os.ReadFile(eventPath)
	if err != nil {
		return err
	}
	ev, err := converse.ParseEvent(eventName, payload)
	if err != nil {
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
	// Whether the handle is the operator's word or the checkout's. Only the
	// checkout's is re-checked below; an explicit flag is the operator naming
	// it out of band, which no config may override.
	fromFile := mention == ""
	if fromFile {
		mention = cfg.Review.Mention
	}
	log := newLogger(f.verbose, f.logFormat)
	ctx, err = gatewayContextWithFlags(ctx, cfg, f.gateway, log, openStore(), time.Now())
	if err != nil {
		return err
	}

	kind, text, ok := converse.Command(ev.Body, mention)
	if !ok {
		// A reply inside a thread is read without a mention, because the
		// finding it sits under is the address. Whether that thread is one of
		// the reviewer's own is settled below, from the forge, before anything
		// is spent.
		if !ev.Inline || ev.RootID == ev.CommentID || !cfg.Review.Respond.RepliesEnabled() {
			log.Info("comment does not address the reviewer; nothing to do", "comment", ev.CommentID)
			return nil
		}
		kind, text = converse.KindReply, ev.Body
		// A reply carries no command, so there is nothing to parse again
		// against the resolved mention below.
		fromFile = false
	}
	ref, err := refForEvent(&f, ev)
	if err != nil {
		return err
	}
	gh, err := githubProvider(repo)
	if err != nil {
		return err
	}
	// The reviewer's own comments carry the marker; a mention inside one
	// is the reviewer quoting itself, not a request.
	if strings.Contains(ev.Body, gh.Bot) {
		log.Info("the comment is the reviewer's own; nothing to do", "comment", ev.CommentID)
		return nil
	}
	// A change may not supply the policy it is answered under. Resolving needs
	// the change's file list, so it happens here and not at the load.
	policy, diffBytes, err := respondPolicy(ctx, gh, repo, cfg, ref, log)
	if err != nil {
		return err
	}

	// The command, parsed again against the mention the resolved policy names.
	// The mention is the parser's origin, not a yes-or-no gate: the verb is
	// read relative to it, so a change setting `mention: please` turns a
	// maintainer's "please fix all of these" into a fix that writes to the
	// repository. The first parse above is a pre-filter that may over-match
	// and now cannot over-act, and this costs no forge call, since the policy
	// is already in hand.
	// The mention comes back too: every message below quotes it, and telling somebody to retype
	// the checkout's mention is telling them to retype the one this parser has just stopped
	// accepting.
	kind, text, mention, skip := settleRequest(ev.Body, fromFile, mention, policy.Review.Mention, kind, text)
	switch skip {
	case skipNotAddressed:
		log.Info("the comment addresses the mention this change names, not the accepted one; nothing to do",
			"comment", ev.CommentID)
		return nil
	case skipOtherKind:
		log.Info("this workflow answers only one kind of request; nothing to do",
			"kind", kind, "only", os.Getenv(envRespondOnly), "comment", ev.CommentID)
		return nil
	}

	// Who is allowed to spend the repository's money by talking to the
	// reviewer. Checked before the reaction, not only before the model call: a
	// reaction tells a stranger the mention was seen, which is an invitation to
	// try again, and the whole point here is to be boring to poke at.
	if !policy.Review.Respond.Allows(ev.Association) {
		log.Info("ignoring a mention from outside the allowed set; "+
			"answering it would spend this repository's model credit",
			"author", ev.Author, "association", strings.ToLower(ev.Association),
			"allowed", policy.Review.Respond.String(), "comment", ev.CommentID)
		return nil
	}

	if stop, err := enforceAnswerCap(ctx, gh, policy, ref, ev, kind, log); stop || err != nil {
		return err
	}

	// Before the acknowledgement, for the reason the association check is:
	// most replies under a finding are people talking to each other, and a
	// reaction on every one would be the reviewer listening in.
	var finding *replyTarget
	if kind == converse.KindReply {
		if !policy.Review.Respond.RepliesEnabled() {
			return nil
		}
		finding, err = findingBeingAnswered(ctx, gh, ref, ev, log)
		if err != nil || finding == nil {
			return err
		}
		if ok, err := allowClose(ctx, gh, policy, ref, ev, converse.KindReply, log); !ok {
			return err
		}
	}

	log.Info("answering a comment", "kind", kind, "pr", ref.Number, "comment", ev.CommentID, "author", ev.Author)
	if err := gh.React(ctx, ref, ev.CommentID, ev.Inline, "eyes"); err != nil {
		log.Warn("could not acknowledge the comment", "error", err)
	}

	switch kind {
	case converse.KindReply:
		if err := runReply(ctx, gh, policy, ref, ev, finding, diffBytes, log); err != nil {
			_ = gh.React(ctx, ref, ev.CommentID, ev.Inline, "confused")
			return err
		}
		return gh.React(ctx, ref, ev.CommentID, ev.Inline, "+1")

	case converse.KindReview, converse.KindRestartReview:
		reviewArgs := mentionReviewArgs(f, ref, kind)
		err := runReview(ctx, reviewArgs)
		if errors.Is(err, errRoundLimit) {
			// Asked for a review the series has no rounds left for. Said in
			// the conversation, because a confused reaction does not tell the
			// person what to change.
			return gh.CommentOnPullRequest(ctx, ref, fmt.Sprintf(
				"@%s this pull request has had the review.max_rounds reviews it is allowed, so no model was called. "+
					"Another review needs review.max_rounds raised in the base branch's configuration, "+
					"or the workflow's max-rounds input changed.", ev.Author))
		}
		if err != nil && !errors.Is(err, errFindings) {
			_ = gh.React(ctx, ref, ev.CommentID, ev.Inline, "confused")
			return err
		}
		return gh.React(ctx, ref, ev.CommentID, ev.Inline, "+1")

	case converse.KindResolve:
		if !ev.Inline {
			return gh.CommentOnPullRequest(ctx, ref, fmt.Sprintf("@%s `%s resolve` works on an inline thread; on the conversation there is nothing to resolve.", ev.Author, mention))
		}
		return resolveOnRequest(ctx, gh, policy, ref, ev, log)

	case converse.KindIssue:
		return runCreateIssue(ctx, gh, ref, ev, text, mention)

	case converse.KindLearn:
		// The model client is built when a draft needs one, so a request the repository has not
		// enabled, or one refused for its class, is answered without needing a key.
		generate := func(ctx context.Context, text string) (learnings.Entry, error) {
			client, err := llm.BuildContext(ctx, policy.Models.ResolveModel(config.RoleReview))
			if err != nil {
				return learnings.Entry{}, err
			}
			client.SetLogger(log)
			if err := attachClientTracer(client, policy.Observability, log); err != nil {
				return learnings.Entry{}, err
			}
			return learnDrafter(client)(ctx, text)
		}
		drafted, err := runLearn(ctx, gh, policy, ref, ev, text, mention, generate, log)
		if err != nil {
			_ = gh.React(ctx, ref, ev.CommentID, ev.Inline, "confused")
			return err
		}
		if !drafted {
			// Refused, and the reply in the thread says why. A thumbs up would read as done.
			return nil
		}
		return gh.React(ctx, ref, ev.CommentID, ev.Inline, "+1")

	case converse.KindAcceptLearning:
		accepted, err := runAcceptLearning(ctx, gh, policy, ref, ev, text, mention, gh.Bot, log)
		if err != nil {
			_ = gh.React(ctx, ref, ev.CommentID, ev.Inline, "confused")
			return err
		}
		if !accepted {
			// Refused, and the reply in the thread says why.
			return nil
		}
		return gh.React(ctx, ref, ev.CommentID, ev.Inline, "+1")

	case converse.KindFix:
		return runFix(ctx, gh, policy, ref, ev, converse.FixesAll(text), log)

	case converse.KindImprove:
		// The config as loaded. runImprove builds a reviewing engine and
		// resolves for itself. Handing it a resolved one would resolve twice.
		if err := runImprove(ctx, gh, repo, cfg, ref, ev, log); err != nil {
			_ = gh.React(ctx, ref, ev.CommentID, ev.Inline, "confused")
			return err
		}
		return nil

	default:
		client, err := llm.BuildContext(ctx, policy.Models.ResolveModel(config.RoleReview))
		if err != nil {
			return err
		}
		client.SetLogger(log)
		if err := attachClientTracer(client, policy.Observability, log); err != nil {
			return err
		}
		pr, err := gh.PullRequest(ctx, ref)
		if err != nil {
			return err
		}
		// The diff respondPolicy already read.
		c := converse.Context{Title: pr.Title, Body: pr.Body, Diff: string(diffBytes)}
		if ev.Inline {
			c.Path = ev.Path
			if content, err := gh.FileContent(ctx, ref, ev.Path); err == nil {
				c.Excerpt = converse.Excerpt(string(content), ev.Line, 25)
			}
			if thread, err := gh.ThreadComments(ctx, ref, ev.RootID); err == nil {
				for _, t := range thread {
					if t.ID == ev.CommentID {
						continue
					}
					c.Thread = append(c.Thread, t.Author+": "+strings.TrimSpace(strings.ReplaceAll(t.Body, gh.Bot, "")))
				}
			}
		}
		answer, err := converse.Answer(ctx, client, c, text)
		if err != nil {
			_ = gh.React(ctx, ref, ev.CommentID, ev.Inline, "confused")
			return err
		}
		// Marked as an answer, which is what review.respond.max_per_pull_request
		// counts. Without it the cap would count published findings too, and a
		// review that posted five of them would refuse the first question.
		answer += "\n\n" + vcs.AnswerMarker
		if ev.Inline {
			err = gh.ReplyToReviewComment(ctx, ref, ev.RootID, answer)
		} else {
			err = gh.CommentOnPullRequest(ctx, ref, fmt.Sprintf("@%s %s", ev.Author, answer))
		}
		if err != nil {
			return err
		}
		return gh.React(ctx, ref, ev.CommentID, ev.Inline, "+1")
	}
}

// refForEvent names the pull request a comment event is about: the number
// from the event, the repository from the flags or GITHUB_REPOSITORY. The
// review command's resolver cannot serve here, since on a comment event
// GITHUB_REF names a branch, not a pull request.
func refForEvent(f *reviewFlags, ev *converse.Event) (vcs.Ref, error) {
	owner, name := f.owner, f.repoName
	if owner == "" || name == "" {
		if o, n, ok := strings.Cut(os.Getenv("GITHUB_REPOSITORY"), "/"); ok {
			owner, name = o, n
		}
	}
	if owner == "" || name == "" {
		return vcs.Ref{}, errors.New("answering a comment needs -owner and -repo-name, or GITHUB_REPOSITORY")
	}
	if ev.Number <= 0 {
		return vcs.Ref{}, errors.New("the event names no pull request")
	}
	return vcs.Ref{Owner: owner, Repo: name, Number: ev.Number}, nil
}

// respondPolicy resolves the configuration this answer runs under, and returns
// the diff it read so the caller does not fetch it twice.
//
// The seam the review path has had since config.BasePolicy existed and respond
// never built. It costs one diff read per addressed comment. Only the question
// arm reuses it, so the others pay for a read they did not need, which is the
// price of resolving before the gates. See docs/trust-model.md.
func respondPolicy(ctx context.Context, provider vcs.Provider, repo string, cfg *config.Config,
	ref vcs.Ref, log *slog.Logger) (*config.Config, []byte, error) {

	raw, err := provider.Diff(ctx, ref)
	if err != nil {
		// Fatal, and deliberately. Continuing would answer under the config on
		// disk. That is the thing this exists to stop.
		return nil, nil, fmt.Errorf("read the change to resolve the policy: %w", err)
	}

	files, err := diff.Parse(raw)
	if err != nil {
		return nil, nil, fmt.Errorf("parse the change to resolve the policy: %w", err)
	}

	// Both paths of a rename. internal/review's resolver sends them the same way.
	changed := make([]string, 0, len(files))
	for _, f := range files {
		changed = append(changed, f.Path)
		if f.OldPath != "" && f.OldPath != f.Path {
			changed = append(changed, f.OldPath)
		}
	}

	policy := &config.BasePolicy{RepoRoot: repo, Loaded: cfg, Provider: provider}
	resolved, modified, err := policy.ResolvePolicy(ctx, ref, nil, changed)
	switch {
	case err != nil:
		return nil, nil, fmt.Errorf("resolve the policy this answer runs under: %w", err)
	case !modified:
		return cfg, raw, nil
	case resolved == nil:
		// Falling back here would apply the change's own policy at the one
		// moment it must not be applied.
		return nil, nil, errors.New("the change modifies the configuration but no replacement policy was returned")
	}

	log.Warn("the change modifies the configuration; the version in the change was not applied",
		"policy", resolved.Policy.String())
	return resolved, raw, nil
}

func mentionReviewArgs(f reviewFlags, ref vcs.Ref, kind converse.Kind) []string {
	args := []string{"-repo", f.repo, "-owner", ref.Owner, "-repo-name", ref.Repo, "-pr", strconv.Itoa(ref.Number)}
	if kind == converse.KindRestartReview {
		args = append(args, "-full")
	}
	if f.configPath != "" {
		args = append(args, "-config", f.configPath)
	}
	if f.gateway.url != "" {
		args = append(args, "-gateway", f.gateway.url)
	}
	if f.gateway.oidcAudience != "" {
		args = append(args, "-gateway-oidc-audience", f.gateway.oidcAudience)
	}
	return args
}
