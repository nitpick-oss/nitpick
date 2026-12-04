package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/converse"
	"github.com/nitpick-oss/nitpick/internal/learnings"
	"github.com/nitpick-oss/nitpick/internal/security"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

// acceptForge is the part of the forge accepting a learning needs.
type acceptForge interface {
	threadReader
	PullRequest(ctx context.Context, ref vcs.Ref) (*vcs.PullRequest, error)
	ReplyToReviewComment(ctx context.Context, ref vcs.Ref, commentID int64, body string) error
	Permission(ctx context.Context, ref vcs.Ref, login string) (string, error)
	DefaultBranchHead(ctx context.Context, owner, repo string) (branch, sha string, err error)
	FileContent(ctx context.Context, ref vcs.Ref, path string) ([]byte, error)
	ProposeManifestChange(ctx context.Context, owner, repo string, p vcs.ManifestProposal) (*vcs.ProposedChange, error)
	RequiresReview(ctx context.Context, owner, repo, branch string) (bool, error)
}

var reviewedHashPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// replySourcePattern reads the id of the reply an entry was drafted from out of its citation.
var replySourcePattern = regexp.MustCompile(`#discussion_r(\d+)$`)

// acceptUsage is what an unusable request is told.
func acceptUsage(mention string) string {
	return fmt.Sprintf("Say which draft to accept by its reviewed hash, for example `%s learn accept <hash>`. The hash is on the draft.", mention)
}

// runAcceptLearning opens a draft pull request that adds a drafted learning to the manifest. The
// approver is the login the forge attached to this comment, checked against the forge now. The
// draft is rebuilt from the thread and compared before anything is written.
func runAcceptLearning(ctx context.Context, gh acceptForge, policy *config.Config, ref vcs.Ref, ev *converse.Event,
	text, mention, bot string, log *slog.Logger) (accepted bool, err error) {

	say := func(body string) (bool, error) {
		return false, gh.ReplyToReviewComment(ctx, ref, ev.RootID, body+"\n\n"+vcs.AnswerMarker)
	}
	learn := policy.Review.Learnings
	if !learn.LearnFromReplies {
		log.Info("an accept request on a repository that has not enabled learning from replies", "comment", ev.CommentID)
		return say("Learning from replies is not enabled for this repository, so nothing was proposed.")
	}
	if !ev.Inline {
		return say("`learn accept` works in the thread of the draft it accepts.")
	}
	target, err := findingBeingAnswered(ctx, gh, ref, ev, log)
	if err != nil || target == nil {
		return false, err
	}

	fields := strings.Fields(text)
	if len(fields) != 3 || !reviewedHashPattern.MatchString(strings.ToLower(fields[2])) {
		return say(acceptUsage(mention))
	}
	typed := strings.ToLower(fields[2])

	// The cheap half of the write gate, which refuses "none" whatever the configuration says.
	if !policy.Review.Respond.Fix.Allows(ev.Association) {
		return say(fmt.Sprintf("@%s I only accept learnings for people listed in `review.respond.fix.from`.", ev.Author))
	}

	// What the forge says this person may do, read now. An association is how the forge describes
	// someone, and COLLABORATOR covers read access.
	switch level, err := gh.Permission(ctx, ref, ev.Author); {
	case err != nil:
		log.Warn("could not read the accepter's permission; refusing", "author", ev.Author, "error", err)
		return say(fmt.Sprintf("@%s I could not confirm you have write access, so nothing was proposed.", ev.Author))
	case level != "admin" && level != "write":
		return say(fmt.Sprintf("@%s accepting a learning changes what I say about this repository, and that needs write access.", ev.Author))
	}
	pr, err := gh.PullRequest(ctx, ref)
	if err != nil {
		return false, err
	}
	if learn.RequireOtherAccepter && strings.EqualFold(pr.Author, ev.Author) {
		return say(fmt.Sprintf("@%s a learning drafted on your own change is accepted by someone else, "+
			"in this repository. `review.learnings.require_other_accepter` is on.", ev.Author))
	}

	repository := ref.Owner + "/" + ref.Repo
	draft, found, err := findDraft(target, repository, typed, bot)
	if err != nil {
		return say("Nothing was proposed: " + err.Error() + ".")
	}
	if !found {
		return say("No draft in this thread has that hash. Copy it from the draft you read.")
	}
	replier, err := verifyDraftAgainstForge(draft, target, ev, ref, mention)
	if err != nil {
		log.Info("a draft did not match the forge", "comment", ev.CommentID, "error", err)
		return say("Nothing was proposed: " + err.Error() + ". Ask for a new draft.")
	}
	if learn.RequireOtherAccepter && strings.EqualFold(replier, ev.Author) {
		return say(fmt.Sprintf("@%s someone other than the person who asked for this learning accepts it "+
			"in this repository. `review.learnings.require_other_accepter` is on.", ev.Author))
	}

	entry, err := learnings.Accept(ctx, draft, typed, func(context.Context, string) (string, error) {
		return "github:" + ev.Author, nil
	})
	if err != nil {
		return say("Nothing was proposed: " + err.Error() + ".")
	}

	branch, head, err := gh.DefaultBranchHead(ctx, ref.Owner, ref.Repo)
	if err != nil {
		return false, err
	}
	// An accepted learning is inactive until a person merges its pull request. That holds only when
	// the default branch makes a pull request wait for a review, so without one the draft could be
	// merged by the App that opened it and the person's accept would not be what activated it.
	switch required, err := gh.RequiresReview(ctx, ref.Owner, ref.Repo, branch); {
	case err != nil:
		log.Warn("could not read the default branch's rules; refusing", "branch", branch, "error", err)
		return say("I could not read the rules on `" + branch + "`, so nothing was proposed.")
	case !required:
		return say("Nothing was proposed: `" + branch + "` has no rule requiring an approving review, so this " +
			"pull request could be merged without a person. Add a ruleset that requires one, with this app off its bypass list, and ask again.")
	}
	manifest := learnings.Manifest{Version: 1}
	raw, err := gh.FileContent(ctx, vcs.Ref{Owner: ref.Owner, Repo: ref.Repo, Number: ref.Number, Head: head}, vcs.ManifestPath)
	switch {
	case errors.Is(err, vcs.ErrNotFound):
	case err != nil:
		return false, err
	default:
		if err := learnings.Decode(raw, &manifest); err != nil {
			return say("Nothing was proposed: the manifest on " + branch + " does not parse: " + err.Error() + ".")
		}
	}
	updated, err := manifest.Add(entry, repository)
	if err != nil {
		return say("Nothing was proposed: " + err.Error() + ".")
	}
	content, err := updated.Canonical()
	if err != nil {
		return false, err
	}

	title := "chore(learnings): add " + clipTitle(plain(entry.Title), 60)
	change, err := gh.ProposeManifestChange(ctx, ref.Owner, ref.Repo, vcs.ManifestProposal{
		Base: head, Branch: "nitpick/learn/" + entry.ID,
		Message: title, Title: title,
		Body:    manifestPullRequestBody(entry, target.root.Body, ev.Author, ref),
		Content: content,
	})
	switch {
	case errors.Is(err, vcs.ErrRefExists):
		return say("This learning was already proposed (`nitpick/learn/" + entry.ID + "`).")
	case errors.Is(err, vcs.ErrHeadMoved):
		return say("`" + branch + "` changed while this was prepared, so nothing was proposed. Ask again.")
	case err != nil:
		return false, err
	case change == nil:
		return say("The manifest on `" + branch + "` already says this, so nothing was proposed.")
	}
	_, err = say(fmt.Sprintf("@%s proposed the learning as a draft pull request: %s\n\nIt is active when it is merged, and not before.", ev.Author, change.URL))
	return err == nil, err
}

// findDraft returns the draft this reviewer posted in the thread whose reviewed hash is the one
// the person typed. A comment that is not the reviewer's own, or does not decode, is not a draft.
func findDraft(target *replyTarget, repository, typed, bot string) (learnings.Draft, bool, error) {
	var matches []learnings.Draft
	var bodies []string
	for _, c := range target.thread {
		if !c.Own {
			continue
		}
		d, err := learnings.DecodeDraft(c.Body, repository)
		if err != nil || d.Entry.ContentHash != typed {
			continue
		}
		matches = append(matches, d)
		bodies = append(bodies, c.Body)
	}
	switch len(matches) {
	case 0:
		return learnings.Draft{}, false, nil
	case 1:
	default:
		return learnings.Draft{}, false, errors.New("more than one draft in this thread has that hash")
	}
	rendered, err := renderedDraft(matches[0], target.root.Body)
	if err != nil {
		return learnings.Draft{}, false, err
	}
	if !isThatComment(bodies[0], rendered, bot) {
		return learnings.Draft{}, false, errors.New("the draft's comment was edited after it was posted")
	}
	return matches[0], true, nil
}

// renderedDraft is the comment this reviewer posts for a draft.
func renderedDraft(d learnings.Draft, findingBody string) (string, error) {
	carrier, err := learnings.EncodeDraft(d)
	if err != nil {
		return "", err
	}
	return draftComment(d, findingBody, carrier), nil
}

// isThatComment reports whether body is rendered followed by nothing but the markers every reply
// of this reviewer ends in.
func isThatComment(body, rendered, bot string) bool {
	// A body that does not start with rendered keeps the carrier in what is left, so the
	// emptiness check below refuses it without a separate test.
	rest := strings.TrimPrefix(body, rendered)
	rest = strings.ReplaceAll(rest, vcs.AnswerMarker, "")
	if bot != "" {
		rest = strings.ReplaceAll(rest, bot, "")
	}
	return strings.TrimSpace(rest) == ""
}

// verifyDraftAgainstForge compares what the draft claims with what the thread says, and returns
// the login of the person whose reply it was drafted from. The hidden fields a person cannot read
// off the comment, the citation and the rationale, are rebuilt and compared too. The evidence
// date and the revision cannot be rebuilt, and the pull request that adds the entry shows them.
func verifyDraftAgainstForge(d learnings.Draft, target *replyTarget, ev *converse.Event, ref vcs.Ref, mention string) (string, error) {
	e := d.Entry
	if got := config.Class(vcs.ClassOf(target.root.Body)); got == "" || e.Classes[0] != got {
		return "", errors.New("the finding's class is not the draft's")
	}
	if ev.Path == "" || e.Paths[0] != ev.Path {
		return "", errors.New("the thread's file is not the draft's")
	}
	m := replySourcePattern.FindStringSubmatch(e.SourceURL)
	if m == nil {
		return "", errors.New("the draft does not cite the reply it came from")
	}
	id, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return "", errors.New("the draft does not cite the reply it came from")
	}
	if e.SourceURL != replySourceURL(ref, id) {
		return "", errors.New("the draft's citation is not this pull request's")
	}
	for _, c := range target.thread {
		if c.ID != id {
			continue
		}
		if c.Own {
			return "", errors.New("the reply the draft cites is not a person's")
		}
		// A comment with no command has no text, and parseLearn accepts only a "learn
		// convention" or "learn false-positive" request, so any other cited comment fails there.
		_, text, _ := converse.Command(c.Body, mention)
		request, err := parseLearn(text)
		if err != nil || request.classification != e.Classification {
			return "", errors.New("the reply the draft cites does not ask for the draft's classification")
		}
		if e.Rationale != security.RedactSecrets(request.reason) {
			return "", errors.New("the draft's rationale is not the reply's")
		}
		return c.Author, nil
	}
	return "", errors.New("the reply the draft cites is not in this thread")
}

// manifestPullRequestBody says what the pull request does, for whom, and from what.
func manifestPullRequestBody(e learnings.Entry, findingBody, approver string, ref vcs.Ref) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Adds one learning to the manifest, accepted by @%s on #%d.\n\n", approver, ref.Number)
	fmt.Fprintf(&b, "**%s**\n\n%s\n\n", plain(e.Title), plain(e.Body))
	fmt.Fprintf(&b, "Applies to `%s`, %s findings, classified `%s`. Source: %s\n\n", e.Paths[0], e.Classes[0], e.Classification, e.SourceURL)
	b.WriteString("The finding it applies to:\n\n")
	for _, line := range strings.Split(findingExcerpt(findingBody), "\n") {
		b.WriteString("> " + line + "\n")
	}
	b.WriteString("\nThis is a draft. The entry is active when a person merges it.")
	return b.String()
}

// clipTitle cuts s to at most n bytes on a rune boundary.
func clipTitle(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= n {
		return s
	}
	return strings.TrimSpace(strings.ToValidUTF8(s[:n], ""))
}
