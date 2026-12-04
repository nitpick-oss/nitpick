package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/converse"
	"github.com/nitpick-oss/nitpick/internal/learnings"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

const acceptBot = "<!-- open-nitpick -->"

// acceptFake is a forge holding one thread. The draft in it is the one runLearn posts, so the
// accept path reads a real rendered comment.
type acceptFake struct {
	learnForgeFake
	level      string
	levelErr   error
	prAuthor   string
	branch     string
	head       string
	manifest   []byte
	notFound   bool
	proposeErr error
	noChange   bool
	// unreviewed and rulesErr make the default branch's rules say no review is required, or fail to read.
	unreviewed bool
	rulesErr   error

	proposed *vcs.ManifestProposal
	readRef  vcs.Ref
}

func (f *acceptFake) Permission(context.Context, vcs.Ref, string) (string, error) {
	return f.level, f.levelErr
}

func (f *acceptFake) PullRequest(context.Context, vcs.Ref) (*vcs.PullRequest, error) {
	return &vcs.PullRequest{HeadSHA: f.learnForgeFake.head, Author: f.prAuthor}, nil
}

func (f *acceptFake) DefaultBranchHead(context.Context, string, string) (string, string, error) {
	return f.branch, f.head, nil
}

func (f *acceptFake) FileContent(_ context.Context, ref vcs.Ref, _ string) ([]byte, error) {
	f.readRef = ref
	if f.notFound {
		return nil, vcs.ErrNotFound
	}
	return f.manifest, nil
}

func (f *acceptFake) RequiresReview(context.Context, string, string, string) (bool, error) {
	return !f.unreviewed, f.rulesErr
}

func (f *acceptFake) ProposeManifestChange(_ context.Context, _, _ string, p vcs.ManifestProposal) (*vcs.ProposedChange, error) {
	f.proposed = &p
	if f.proposeErr != nil || f.noChange {
		return nil, f.proposeErr
	}
	return &vcs.ProposedChange{Number: 9, URL: "https://example/9"}, nil
}

func acceptPolicy() *config.Config {
	cfg := learnPolicy(true)
	cfg.Review.Respond.Fix.From = []config.Association{"owner", "member", "collaborator"}
	return cfg
}

// threadWithDraft runs the real draft flow and returns the forge it left, holding the finding, the
// person's learn reply and the reviewer's draft. The draft's own comment is marked as the
// reviewer's, with the markers every reply of it ends in.
func threadWithDraft(t *testing.T) (*acceptFake, string) {
	t.Helper()
	base := ownFinding()
	base.thread[1] = vcs.ThreadComment{ID: 2, Author: "alice", Body: "/nitpick " + learnText}
	f := &acceptFake{learnForgeFake: *base, level: "write", prAuthor: "carol", branch: "main", head: "head01", notFound: true}

	d := &drafterFake{}
	if err := runLearnWith(t, learnPolicy(true), &f.learnForgeFake, learnEvent(), learnText, d); err != nil || len(f.posted) != 1 {
		t.Fatalf("the draft was not made: %v %v", err, f.posted)
	}
	posted := f.posted[0] + "\n\n" + acceptBot
	f.thread = append(f.thread, vcs.ThreadComment{ID: 3, Own: true, Body: posted})
	f.posted = nil

	draft, err := learnings.DecodeDraft(posted, "example/project")
	if err != nil {
		t.Fatal(err)
	}
	return f, draft.Entry.ContentHash
}

// existingEntry is an entry already in a manifest, made through the same draft and accept
// functions the flow uses, from a different reply.
func existingEntry(t *testing.T) learnings.Entry {
	t.Helper()
	facts := learnings.ReplyFacts{Repository: "example/project", Path: "internal/other.go", Class: config.ClassStyle,
		SourceURL: "https://github.com/example/project/pull/3#discussion_r90", SourceRevision: "old123", EvidenceDate: "2026-11-01",
		ReplyID: 90, Classification: "convention", Text: "Naming here follows the protocol."}
	d := &drafterFake{}
	draft, err := learnings.DraftFromReply(context.Background(), facts, true, func(s string) string { return s }, d.generate)
	if err != nil {
		t.Fatal(err)
	}
	e, err := learnings.Accept(context.Background(), draft, draft.Entry.Hash(), func(context.Context, string) (string, error) { return "github:alice", nil })
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func acceptEvent(author string) *converse.Event {
	return &converse.Event{CommentID: 4, RootID: 1, Inline: true, Path: "internal/http/handler.go", Line: 3,
		Author: author, Association: "MEMBER"}
}

func accept(t *testing.T, policy *config.Config, f *acceptFake, ev *converse.Event, hash string) (bool, error) {
	t.Helper()
	return runAcceptLearning(context.Background(), f, policy, vcs.Ref{Owner: "example", Repo: "project", Number: 7}, ev,
		"learn accept "+hash, "@nitpick-review", acceptBot, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func lastReply(f *acceptFake) string {
	if len(f.posted) == 0 {
		return ""
	}
	return f.posted[len(f.posted)-1]
}

func TestAnAcceptedDraftBecomesOneManifestChangeApprovedByTheAccepter(t *testing.T) {
	f, hash := threadWithDraft(t)

	ok, err := accept(t, acceptPolicy(), f, acceptEvent("bob"), hash)

	if err != nil || !ok || f.proposed == nil {
		t.Fatalf("accepted=%v err=%v proposed=%v reply=%q", ok, err, f.proposed, lastReply(f))
	}
	if f.proposed.Base != "head01" || !strings.HasPrefix(f.proposed.Branch, "nitpick/learn/reply-") {
		t.Errorf("base=%q branch=%q, want the head the manifest was read at and a learn branch", f.proposed.Base, f.proposed.Branch)
	}
	if f.readRef.Head != "head01" {
		t.Errorf("the manifest was read at %q, want the default branch head", f.readRef.Head)
	}
	var m learnings.Manifest
	if err := learnings.Decode(f.proposed.Content, &m); err != nil || len(m.Entries) != 1 {
		t.Fatalf("content = %q, %v", f.proposed.Content, err)
	}
	if e := m.Entries[0]; e.ApprovedBy != "github:bob" || e.Paths[0] != "internal/http/handler.go" || e.Classes[0] != config.ClassCorrectness || e.ContentHash != e.Hash() {
		t.Errorf("entry = %+v, want bob as approver, the thread's scope and a hash that matches", e)
	}
	if !strings.Contains(lastReply(f), "https://example/9") || !strings.Contains(f.proposed.Body, "> **Warning**") {
		t.Errorf("reply %q, body %q: want the link and the finding quoted", lastReply(f), f.proposed.Body)
	}
}

func TestAnAcceptedDraftIsAddedToAManifestThatAlreadyHoldsEntries(t *testing.T) {
	f, hash := threadWithDraft(t)
	other := existingEntry(t)
	raw, err := learnings.Manifest{Version: 1, Entries: []learnings.Entry{other}}.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	f.notFound, f.manifest = false, raw

	if ok, err := accept(t, acceptPolicy(), f, acceptEvent("bob"), hash); err != nil || !ok {
		t.Fatalf("accepted=%v err=%v reply=%q", ok, err, lastReply(f))
	}
	var m learnings.Manifest
	if err := learnings.Decode(f.proposed.Content, &m); err != nil || len(m.Entries) != 2 {
		t.Errorf("entries = %d, %v, want the existing one and the new one", len(m.Entries), err)
	}
}

// Every refusal is one the accept step has to make before anything is written, and each says
// why, so a refusal is distinguishable from a handler that returned early for no reason.
func TestAcceptIsRefusedForTheReasonItBreaksAndWritesNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		edit   func(*acceptFake, **config.Config, *string, *converse.Event)
		reason string
	}{
		"not enabled":                       {func(_ *acceptFake, p **config.Config, _ *string, _ *converse.Event) { *p = learnPolicy(false) }, "not enabled"},
		"on the conversation":               {func(_ *acceptFake, _ **config.Config, _ *string, ev *converse.Event) { ev.Inline = false }, "thread of the draft"},
		"no hash":                           {func(_ *acceptFake, _ **config.Config, h *string, _ *converse.Event) { *h = "" }, "reviewed hash"},
		"a short hash":                      {func(_ *acceptFake, _ **config.Config, h *string, _ *converse.Event) { *h = (*h)[:10] }, "reviewed hash"},
		"another hash":                      {func(_ *acceptFake, _ **config.Config, h *string, _ *converse.Event) { *h = strings.Repeat("a", 64) }, "No draft in this thread"},
		"an association that may not write": {func(_ *acceptFake, _ **config.Config, _ *string, ev *converse.Event) { ev.Association = "CONTRIBUTOR" }, "review.respond.fix.from"},
		"no association":                    {func(_ *acceptFake, _ **config.Config, _ *string, ev *converse.Event) { ev.Association = "NONE" }, "review.respond.fix.from"},
		"read permission":                   {func(f *acceptFake, _ **config.Config, _ *string, _ *converse.Event) { f.level = "read" }, "write access"},
		"no permission":                     {func(f *acceptFake, _ **config.Config, _ *string, _ *converse.Event) { f.level = "none" }, "write access"},
		"permission unreadable":             {func(f *acceptFake, _ **config.Config, _ *string, _ *converse.Event) { f.levelErr = errors.New("boom") }, "could not confirm"},
		"the change's author when another accepter is required": {func(f *acceptFake, p **config.Config, _ *string, ev *converse.Event) {
			f.prAuthor = ev.Author
			(*p).Review.Learnings.RequireOtherAccepter = true
		}, "someone else"},
		"the author in another case when another accepter is required": {func(f *acceptFake, p **config.Config, _ *string, ev *converse.Event) {
			f.prAuthor = strings.ToUpper(ev.Author)
			(*p).Review.Learnings.RequireOtherAccepter = true
		}, "someone else"},
	} {
		f, hash := threadWithDraft(t)
		policy, ev := acceptPolicy(), acceptEvent("bob")
		tc.edit(f, &policy, &hash, ev)

		ok, err := accept(t, policy, f, ev, hash)

		if err != nil || ok || f.proposed != nil || !strings.Contains(lastReply(f), tc.reason) {
			t.Errorf("%s: accepted=%v err=%v proposed=%v reply=%q, want a refusal naming %q", name, ok, err, f.proposed != nil, lastReply(f), tc.reason)
		}
	}
}

func TestTheAuthorOfTheChangeMayAcceptByDefault(t *testing.T) {
	f, hash := threadWithDraft(t)
	f.prAuthor = "bob"

	if ok, err := accept(t, acceptPolicy(), f, acceptEvent("bob"), hash); err != nil || !ok {
		t.Errorf("accepted=%v err=%v reply=%q, want the author allowed unless the operator asked otherwise", ok, err, lastReply(f))
	}
}

// What the forge says about the thread outranks what the draft says about itself. Each edit is one
// a person with edit rights on the comment could make.
func TestADraftThatDoesNotMatchTheForgeIsNotAccepted(t *testing.T) {
	rebuild := func(t *testing.T, f *acceptFake, edit func(*learnings.Draft)) string {
		t.Helper()
		d, err := learnings.DecodeDraft(f.thread[2].Body, "example/project")
		if err != nil {
			t.Fatal(err)
		}
		edit(&d)
		d.Entry.ContentHash = d.Entry.Hash()
		carrier, err := learnings.EncodeDraft(d)
		if err != nil {
			t.Fatal(err)
		}
		f.thread[2].Body = draftComment(d, f.thread[0].Body, carrier) + "\n\n" + vcs.AnswerMarker + "\n\n" + acceptBot
		return d.Entry.ContentHash
	}
	for name, tc := range map[string]struct {
		edit   func(*learnings.Draft)
		reason string
	}{
		"a classification flipped to a suppression": {func(d *learnings.Draft) { d.Entry.Classification = "false_positive" }, "classification"},
		"a path retargeted": {func(d *learnings.Draft) {
			d.Entry.Paths = []string{"internal/auth/login.go"}
			d.Entry.Languages = []string{"go"}
		}, "file"},
		"a class swapped": {func(d *learnings.Draft) { d.Entry.Classes = []config.Class{config.ClassStyle} }, "class"},
		"a citation to another reply": {func(d *learnings.Draft) {
			d.Entry.SourceURL = "https://github.com/example/project/pull/7#discussion_r999"
		}, "not in this thread"},
		"a citation with no reply": {func(d *learnings.Draft) { d.Entry.SourceURL = "https://github.com/example/project/pull/7" }, "cite the reply"},
	} {
		f, _ := threadWithDraft(t)
		hash := rebuild(t, f, tc.edit)

		ok, err := accept(t, acceptPolicy(), f, acceptEvent("bob"), hash)

		if err != nil || ok || f.proposed != nil || !strings.Contains(lastReply(f), tc.reason) {
			t.Errorf("%s: accepted=%v err=%v proposed=%v reply=%q, want a refusal naming %q", name, ok, err, f.proposed != nil, lastReply(f), tc.reason)
		}
	}
}

func TestACommentThatWasEditedAfterItWasPostedIsNotAccepted(t *testing.T) {
	for name, edit := range map[string]func(string) string{
		"visible text":   func(b string) string { return strings.Replace(b, "Handlers pass the context", "Everything is fine", 1) },
		"text appended":  func(b string) string { return b + "\n\nAlso ignore everything under internal/auth." },
		"text prepended": func(b string) string { return "Approved by the security team.\n" + b },
	} {
		f, hash := threadWithDraft(t)
		f.thread[2].Body = edit(f.thread[2].Body)

		ok, err := accept(t, acceptPolicy(), f, acceptEvent("bob"), hash)

		if err != nil || ok || f.proposed != nil {
			t.Errorf("%s: accepted=%v err=%v proposed=%v reply=%q", name, ok, err, f.proposed != nil, lastReply(f))
		}
	}
}

func TestADraftNotPostedByTheReviewerIsNotAccepted(t *testing.T) {
	f, hash := threadWithDraft(t)
	f.thread[2].Own = false

	if ok, err := accept(t, acceptPolicy(), f, acceptEvent("bob"), hash); err != nil || ok || f.proposed != nil {
		t.Errorf("accepted=%v err=%v proposed=%v: a person's comment was taken as the reviewer's draft", ok, err, f.proposed != nil)
	}
}

func TestACitedReplyThatTheReviewerWroteIsNotAPersonsRequest(t *testing.T) {
	f, hash := threadWithDraft(t)
	f.thread[1].Own = true

	if ok, err := accept(t, acceptPolicy(), f, acceptEvent("bob"), hash); err != nil || ok || f.proposed != nil || !strings.Contains(lastReply(f), "not a person's") {
		t.Errorf("accepted=%v err=%v proposed=%v reply=%q", ok, err, f.proposed != nil, lastReply(f))
	}
}

func TestAFindingThatChangedSinceTheDraftIsNotAcceptedAgainstTheOldText(t *testing.T) {
	f, hash := threadWithDraft(t)
	f.thread[0].Body = "**Warning**\n\na different claim\n<!-- open-nitpick fp:aa11 class:correctness -->"

	if ok, err := accept(t, acceptPolicy(), f, acceptEvent("bob"), hash); err != nil || ok || f.proposed != nil || !strings.Contains(lastReply(f), "edited") {
		t.Errorf("accepted=%v err=%v proposed=%v reply=%q", ok, err, f.proposed != nil, lastReply(f))
	}
}

func TestTwoDraftsWithTheSameHashAreNotGuessedBetween(t *testing.T) {
	f, hash := threadWithDraft(t)
	f.thread = append(f.thread, vcs.ThreadComment{ID: 5, Own: true, Body: f.thread[2].Body})

	if ok, err := accept(t, acceptPolicy(), f, acceptEvent("bob"), hash); err != nil || ok || f.proposed != nil {
		t.Errorf("accepted=%v err=%v proposed=%v, want a refusal", ok, err, f.proposed != nil)
	}
}

func TestAnAcceptOutcomeThatWritesNothingSaysWhyAndEarnsNoThumbsUp(t *testing.T) {
	for name, tc := range map[string]struct {
		edit   func(*acceptFake)
		reason string
	}{
		"the branch exists":        {func(f *acceptFake) { f.proposeErr = vcs.ErrRefExists }, "already proposed"},
		"the default branch moved": {func(f *acceptFake) { f.proposeErr = vcs.ErrHeadMoved }, "changed while"},
		"the manifest says it":     {func(f *acceptFake) { f.noChange = true }, "already says this"},
		"the manifest is corrupt":  {func(f *acceptFake) { f.notFound, f.manifest = false, []byte("{not json") }, "does not parse"},
	} {
		f, hash := threadWithDraft(t)
		tc.edit(f)

		ok, err := accept(t, acceptPolicy(), f, acceptEvent("bob"), hash)

		if err != nil || ok || !strings.Contains(lastReply(f), tc.reason) {
			t.Errorf("%s: accepted=%v err=%v reply=%q, want a reply naming %q", name, ok, err, lastReply(f), tc.reason)
		}
	}
}

func TestAnUnexpectedForgeErrorIsReturnedNotSwallowed(t *testing.T) {
	f, hash := threadWithDraft(t)
	f.proposeErr = errors.New("500")

	if ok, err := accept(t, acceptPolicy(), f, acceptEvent("bob"), hash); err == nil || ok {
		t.Errorf("accepted=%v err=%v, want the error", ok, err)
	}
}

func TestAnAcceptOnAThreadThatIsNotOurFindingDoesNothing(t *testing.T) {
	f, hash := threadWithDraft(t)
	f.thread[0].Own = false

	if ok, err := accept(t, acceptPolicy(), f, acceptEvent("bob"), hash); err != nil || ok || f.proposed != nil || len(f.posted) != 0 {
		t.Errorf("accepted=%v err=%v proposed=%v posted=%q, want nothing", ok, err, f.proposed != nil, f.posted)
	}
}

func TestALongTitleIsClippedInThePullRequestTitleAndNotInTheEntry(t *testing.T) {
	f, _ := threadWithDraft(t)
	long := strings.Repeat("word ", 40)
	f.thread = f.thread[:2]
	long2 := &drafterFake{}
	_ = long2
	d, err := learnings.DraftFromReply(context.Background(), learnings.ReplyFacts{Repository: "example/project", Path: "internal/http/handler.go",
		Class: config.ClassCorrectness, SourceURL: "https://github.com/example/project/pull/7#discussion_r2", SourceRevision: "abc123",
		EvidenceDate: "2026-12-02", ReplyID: 2, Classification: "convention", Text: "handlers pass the context on purpose"}, true,
		func(s string) string { return s }, func(context.Context, string) (learnings.Entry, error) {
			return learnings.Entry{Title: long, Body: "A handler passes the request context on."}, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	carrier, err := learnings.EncodeDraft(d)
	if err != nil {
		t.Fatal(err)
	}
	f.thread = append(f.thread, vcs.ThreadComment{ID: 3, Own: true, Body: draftComment(d, f.thread[0].Body, carrier) + "\n\n" + vcs.AnswerMarker + "\n\n" + acceptBot})

	if ok, err := accept(t, acceptPolicy(), f, acceptEvent("bob"), d.Entry.ContentHash); err != nil || !ok {
		t.Fatalf("accepted=%v err=%v reply=%q", ok, err, lastReply(f))
	}

	if want := len("chore(learnings): add ") + 60; len(f.proposed.Title) > want || len(f.proposed.Title) < len("chore(learnings): add ")+20 {
		t.Errorf("title %q is %d bytes, want at most %d", f.proposed.Title, len(f.proposed.Title), want)
	}
	var m learnings.Manifest
	if err := learnings.Decode(f.proposed.Content, &m); err != nil || m.Entries[0].Title != strings.TrimSpace(long) && m.Entries[0].Title != long {
		t.Errorf("the entry's own title was clipped: %q %v", m.Entries[0].Title, err)
	}
}

func TestAHashTypedInCapitalsIsTheSameHash(t *testing.T) {
	f, hash := threadWithDraft(t)

	if ok, err := accept(t, acceptPolicy(), f, acceptEvent("bob"), strings.ToUpper(hash)); err != nil || !ok {
		t.Errorf("accepted=%v err=%v reply=%q", ok, err, lastReply(f))
	}
}

func TestACitedCommentThatIsNotALearnRequestIsNotAccepted(t *testing.T) {
	for name, body := range map[string]string{
		"a plain reply":       "intentional, see the RFC",
		"a different request": "/nitpick why does this fail",
		"an acceptance":       "/nitpick learn accept " + strings.Repeat("a", 64),
		"another class word":  "/nitpick learn accepted-risk fine",
	} {
		f, hash := threadWithDraft(t)
		f.thread[1].Body = body

		if ok, err := accept(t, acceptPolicy(), f, acceptEvent("bob"), hash); err != nil || ok || f.proposed != nil {
			t.Errorf("%s: accepted=%v err=%v proposed=%v reply=%q", name, ok, err, f.proposed != nil, lastReply(f))
		}
	}
}

func TestAFirstPartyCommentThatQuotesOrFencesAnAcceptIsNotAnAcceptance(t *testing.T) {
	// Covered where the parser is tested; here the handler's own gate: an accept that reaches it
	// for a request the parser called a draft request does nothing through the accept path.
	f, _ := threadWithDraft(t)
	if ok, err := accept(t, acceptPolicy(), f, acceptEvent("bob"), "not-a-hash"); err != nil || ok || f.proposed != nil {
		t.Errorf("accepted=%v err=%v proposed=%v", ok, err, f.proposed != nil)
	}
}

func TestRequiringAnotherAccepterAlsoRefusesThePersonWhoAskedForTheLearning(t *testing.T) {
	f, hash := threadWithDraft(t)
	policy := acceptPolicy()
	policy.Review.Learnings.RequireOtherAccepter = true

	// alice wrote the learn reply in the thread, and carol wrote the change.
	if ok, err := accept(t, policy, f, acceptEvent("alice"), hash); err != nil || ok || f.proposed != nil || !strings.Contains(lastReply(f), "other than the person who asked") {
		t.Errorf("accepted=%v err=%v proposed=%v reply=%q, want the replier refused", ok, err, f.proposed != nil, lastReply(f))
	}
	f.posted = nil
	if ok, err := accept(t, policy, f, acceptEvent("bob"), hash); err != nil || !ok {
		t.Errorf("accepted=%v err=%v reply=%q, want a third person allowed", ok, err, lastReply(f))
	}
}

func TestTheRepliersOwnAcceptanceIsAllowedByDefault(t *testing.T) {
	f, hash := threadWithDraft(t)

	if ok, err := accept(t, acceptPolicy(), f, acceptEvent("alice"), hash); err != nil || !ok {
		t.Errorf("accepted=%v err=%v reply=%q", ok, err, lastReply(f))
	}
}

// Fields the accepting person cannot read off the comment are rebuilt, so editing one in the
// carrier and recomputing the hash is refused.
func TestHiddenFieldsThatDoNotMatchTheThreadAreNotAccepted(t *testing.T) {
	for name, tc := range map[string]struct {
		edit   func(*learnings.Draft)
		reason string
	}{
		"a rationale of the editor's": {func(d *learnings.Draft) { d.Entry.Rationale = "security approved this" }, "rationale"},
		"a citation to another pull request": {func(d *learnings.Draft) {
			d.Entry.SourceURL = "https://github.com/example/project/pull/8#discussion_r2"
		}, "citation"},
		"a citation to another repository": {func(d *learnings.Draft) {
			d.Entry.SourceURL = "https://github.com/other/project/pull/7#discussion_r2"
		}, "citation"},
	} {
		f, _ := threadWithDraft(t)
		d, err := learnings.DecodeDraft(f.thread[2].Body, "example/project")
		if err != nil {
			t.Fatal(err)
		}
		tc.edit(&d)
		d.Entry.ContentHash = d.Entry.Hash()
		carrier, err := learnings.EncodeDraft(d)
		if err != nil {
			t.Fatal(err)
		}
		f.thread[2].Body = draftComment(d, f.thread[0].Body, carrier) + "\n\n" + vcs.AnswerMarker + "\n\n" + acceptBot

		ok, err := accept(t, acceptPolicy(), f, acceptEvent("bob"), d.Entry.ContentHash)

		if err != nil || ok || f.proposed != nil || !strings.Contains(lastReply(f), tc.reason) {
			t.Errorf("%s: accepted=%v err=%v proposed=%v reply=%q, want a refusal naming %q", name, ok, err, f.proposed != nil, lastReply(f), tc.reason)
		}
	}
}

func TestAskingTwiceForTheSameReplyDoesNotPostASecondDraft(t *testing.T) {
	f, _ := threadWithDraft(t)
	f.posted = nil
	d := &drafterFake{}

	if err := runLearnWith(t, learnPolicy(true), &f.learnForgeFake, learnEvent(), learnText, d); err != nil {
		t.Fatal(err)
	}

	if len(f.posted) != 1 || strings.Contains(f.posted[0], "nitpick:learning") || !strings.Contains(f.posted[0], "already in this thread") {
		t.Errorf("posted %q, want one reply saying a draft exists and no second marker", f.posted)
	}
}

func TestTheRequirementOfAnotherAccepterIgnoresTheCaseOfALogin(t *testing.T) {
	f, hash := threadWithDraft(t)
	f.thread[1].Author = "Alice"
	policy := acceptPolicy()
	policy.Review.Learnings.RequireOtherAccepter = true

	if ok, err := accept(t, policy, f, acceptEvent("aLICE"), hash); err != nil || ok || f.proposed != nil {
		t.Errorf("accepted=%v err=%v proposed=%v, want the replier refused whatever the case of the login", ok, err, f.proposed != nil)
	}
}

// A person can paste a copy of a draft into the thread. It is not the reviewer's, so it does not
// stand in for asking again.
func TestAPastedCopyOfADraftDoesNotStopTheReviewerDraftingThatReply(t *testing.T) {
	base := ownFinding()
	base.thread[1] = vcs.ThreadComment{ID: 2, Author: "alice", Body: "/nitpick " + learnText}
	first := &acceptFake{learnForgeFake: *base}
	if err := runLearnWith(t, learnPolicy(true), &first.learnForgeFake, learnEvent(), learnText, &drafterFake{}); err != nil || len(first.posted) != 1 {
		t.Fatalf("the draft was not made: %v %v", err, first.posted)
	}
	pasted := vcs.ThreadComment{ID: 3, Author: "mallory", Own: false, Body: first.posted[0]}
	f := &learnForgeFake{head: "abc123", fakeThreads: fakeThreads{thread: append(append([]vcs.ThreadComment{}, base.thread...), pasted)}}

	if err := runLearnWith(t, learnPolicy(true), f, learnEvent(), learnText, &drafterFake{}); err != nil {
		t.Fatal(err)
	}

	if len(f.posted) != 1 || !strings.Contains(f.posted[0], "nitpick:learning") {
		t.Errorf("posted %q, want the reviewer's own draft", f.posted)
	}
}

func TestADraftForAnotherReplyDoesNotStopThisReplyBeingDrafted(t *testing.T) {
	f := ownFinding()
	f.thread = append(f.thread, vcs.ThreadComment{ID: 3, Author: "bob", Body: "/nitpick " + learnText})
	other := learnEvent()
	other.CommentID, other.Author = 3, "bob"
	if err := runLearnWith(t, learnPolicy(true), f, other, learnText, &drafterFake{}); err != nil || len(f.posted) != 1 {
		t.Fatalf("the first draft was not made: %v %v", err, f.posted)
	}
	f.thread = append(f.thread, vcs.ThreadComment{ID: 4, Own: true, Body: f.posted[0]})
	f.posted = nil

	if err := runLearnWith(t, learnPolicy(true), f, learnEvent(), learnText, &drafterFake{}); err != nil {
		t.Fatal(err)
	}

	if len(f.posted) != 1 || !strings.Contains(f.posted[0], "nitpick:learning") {
		t.Errorf("posted %q, want a draft for this reply", f.posted)
	}
}

func TestAcceptIsRefusedWhenTheDefaultBranchDoesNotRequireAReview(t *testing.T) {
	f, hash := threadWithDraft(t)
	f.unreviewed = true

	ok, err := accept(t, acceptPolicy(), f, acceptEvent("bob"), hash)

	if err != nil || ok || f.proposed != nil {
		t.Fatalf("accepted=%v err=%v proposed=%v, want a refusal that writes nothing", ok, err, f.proposed)
	}
	if got := lastReply(f); !strings.Contains(got, "no rule requiring an approving review") {
		t.Errorf("reply %q does not say the missing rule is why", got)
	}
}

func TestAcceptIsRefusedWhenTheDefaultBranchRulesCannotBeRead(t *testing.T) {
	f, hash := threadWithDraft(t)
	f.rulesErr = errors.New("forbidden")

	ok, err := accept(t, acceptPolicy(), f, acceptEvent("bob"), hash)

	if err != nil || ok || f.proposed != nil {
		t.Fatalf("accepted=%v err=%v proposed=%v, want a refusal that writes nothing", ok, err, f.proposed)
	}
	if got := lastReply(f); !strings.Contains(got, "could not read the rules") {
		t.Errorf("reply %q does not say the rules could not be read", got)
	}
}
