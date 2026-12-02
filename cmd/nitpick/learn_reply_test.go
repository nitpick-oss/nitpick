package main

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/converse"
	"github.com/nitpick-oss/nitpick/internal/learnings"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

type learnForgeFake struct {
	fakeThreads
	posted []string
	head   string
}

func (f *learnForgeFake) PullRequest(context.Context, vcs.Ref) (*vcs.PullRequest, error) {
	return &vcs.PullRequest{HeadSHA: f.head}, nil
}

func (f *learnForgeFake) ReplyToReviewComment(_ context.Context, _ vcs.Ref, _ int64, body string) error {
	f.posted = append(f.posted, body)
	return nil
}

type drafterFake struct{ calls int }

func (d *drafterFake) generate(context.Context, string) (learnings.Entry, error) {
	d.calls++
	return learnings.Entry{Title: "Handlers pass the context", Body: "A handler passes the request context on.",
		Paths: []string{"**"}, Classes: []config.Class{config.ClassStyle}}, nil
}

func learnPolicy(on bool) *config.Config {
	cfg := config.Defaults()
	cfg.Review.Learnings.LearnFromReplies = on
	return cfg
}

func learnEvent() *converse.Event {
	return &converse.Event{CommentID: 2, RootID: 1, Inline: true, Path: "internal/http/handler.go", Line: 3,
		Author: "alice", Body: "/nitpick learn convention handlers pass the context on purpose"}
}

const learnText = "learn convention handlers pass the context on purpose"

func runLearnWith(t *testing.T, policy *config.Config, f *learnForgeFake, ev *converse.Event, text string, d *drafterFake) error {
	t.Helper()
	_, err := runLearn(context.Background(), f, policy, vcs.Ref{Owner: "example", Repo: "project", Number: 7}, ev, text, "@nitpick-review",
		d.generate, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return err
}

func ownFinding() *learnForgeFake {
	return &learnForgeFake{head: "abc123", fakeThreads: fakeThreads{thread: []vcs.ThreadComment{
		{ID: 1, Own: true, Body: findingBody}, {ID: 2, Author: "alice", Body: "intentional"},
	}}}
}

func TestLearningFromARepliesIsOffUnlessTheOperatorTurnedItOnAndSaysSo(t *testing.T) {
	f, d := ownFinding(), &drafterFake{}

	err := runLearnWith(t, learnPolicy(false), f, learnEvent(), learnText, d)

	if err != nil || d.calls != 0 || len(f.posted) != 1 || !strings.Contains(f.posted[0], "not enabled") {
		t.Errorf("err=%v model calls=%d posted=%q: want no model call and a reply saying it is not enabled", err, d.calls, f.posted)
	}
}

func TestADraftTakesItsScopeFromTheFindingAndTheForgeNotFromWhatWasTyped(t *testing.T) {
	f, d := ownFinding(), &drafterFake{}

	if err := runLearnWith(t, learnPolicy(true), f, learnEvent(), learnText, d); err != nil {
		t.Fatal(err)
	}

	if len(f.posted) != 1 {
		t.Fatalf("posted %d comments, want the one draft", len(f.posted))
	}
	draft, err := learnings.DecodeDraft(f.posted[0], "example/project")
	if err != nil {
		t.Fatalf("the posted comment does not carry a usable draft: %v\n%s", err, f.posted[0])
	}
	e := draft.Entry
	if e.Paths[0] != "internal/http/handler.go" || e.Classes[0] != config.ClassCorrectness || e.Classification != "convention" ||
		e.SourceRevision != "abc123" || e.Repository != "example/project" || e.ApprovedBy != "" {
		t.Errorf("entry = %+v, want the thread's path, the finding's class, the forge's revision and no approver", e)
	}
	if !strings.Contains(f.posted[0], "It is not active") || !strings.Contains(f.posted[0], "> **Warning**") {
		t.Errorf("the comment does not say the entry is inactive and quote the finding:\n%s", f.posted[0])
	}
	// The draft is an answer for the per-pull-request cap, and it must not look like a finding to
	// the next review: the quoted finding's own marker is not copied into it.
	if !strings.Contains(f.posted[0], vcs.AnswerMarker) || strings.Contains(f.posted[0], "open-nitpick fp:") {
		t.Errorf("the draft is not marked as an answer, or it repeats the finding's marker:\n%s", f.posted[0])
	}
}

func TestTwoRepliesToTheSameFindingMakeTwoDifferentEntries(t *testing.T) {
	ids := map[string]bool{}
	for _, comment := range []int64{2, 3} {
		f, d := ownFinding(), &drafterFake{}
		ev := learnEvent()
		ev.CommentID = comment
		if err := runLearnWith(t, learnPolicy(true), f, ev, learnText, d); err != nil {
			t.Fatal(err)
		}
		draft, err := learnings.DecodeDraft(f.posted[0], "example/project")
		if err != nil {
			t.Fatal(err)
		}
		ids[draft.Entry.ID] = true
	}
	if len(ids) != 2 {
		t.Errorf("ids = %v, want one per reply, so a second reply is not refused as a duplicate of the first", ids)
	}
}

func TestAFalsePositiveIsDraftedOnlyWhenItIsNamed(t *testing.T) {
	f, d := ownFinding(), &drafterFake{}

	if err := runLearnWith(t, learnPolicy(true), f, learnEvent(), "learn false-positive this is guarded by the caller", d); err != nil {
		t.Fatal(err)
	}
	draft, err := learnings.DecodeDraft(f.posted[0], "example/project")
	if err != nil || draft.Entry.Classification != "false_positive" {
		t.Errorf("draft = %+v, %v, want a false_positive", draft.Entry, err)
	}
	for _, text := range []string{"learn", "learn handlers pass it on", "learn accepted-risk fine", "learn convention", "learn convention  "} {
		f, d := ownFinding(), &drafterFake{}
		if err := runLearnWith(t, learnPolicy(true), f, learnEvent(), text, d); err != nil {
			t.Fatal(err)
		}
		if d.calls != 0 || len(f.posted) != 1 || !strings.Contains(f.posted[0], "learn convention") {
			t.Errorf("%q: model calls=%d posted=%q, want no model call and the usage", text, d.calls, f.posted)
		}
	}
}

func TestNothingIsDraftedFromAThreadThatIsNotOurFinding(t *testing.T) {
	cases := map[string]*learnForgeFake{
		"a pasted marker": {fakeThreads: fakeThreads{thread: []vcs.ThreadComment{{ID: 1, Author: "bob", Body: findingBody}, {ID: 2}}}},
		"our answer":      {fakeThreads: fakeThreads{thread: []vcs.ThreadComment{{ID: 1, Own: true, Body: "Because of X."}, {ID: 2}}}},
		"resolved":        {fakeThreads: fakeThreads{resolved: true, thread: []vcs.ThreadComment{{ID: 1, Own: true, Body: findingBody}, {ID: 2}}}},
	}
	for name, f := range cases {
		d := &drafterFake{}
		if err := runLearnWith(t, learnPolicy(true), f, learnEvent(), learnText, d); err != nil || d.calls != 0 || len(f.posted) != 0 {
			t.Errorf("%s: err=%v model calls=%d posted=%q, want none", name, err, d.calls, f.posted)
		}
	}
}

func TestAFindingWhoseClassIsASensitiveOneIsRefusedBeforeTheModel(t *testing.T) {
	for _, class := range []string{"security", "data-loss", "injection", ""} {
		f := ownFinding()
		f.thread[0].Body = "**Error**\n\nx\n<!-- open-nitpick fp:aa11 class:" + class + " -->"
		d := &drafterFake{}

		if err := runLearnWith(t, learnPolicy(true), f, learnEvent(), learnText, d); err != nil {
			t.Fatal(err)
		}

		if d.calls != 0 || len(f.posted) != 1 || strings.Contains(f.posted[0], "nitpick:learning") {
			t.Errorf("class %q: model calls=%d posted=%q, want a refusal with no draft", class, d.calls, f.posted)
		}
		if class == "" && !strings.Contains(f.posted[0], "does not record its class") {
			t.Errorf("a finding with no class was not told why: %q", f.posted[0])
		}
	}
}

func TestLearnOnTheConversationRatherThanAThreadDraftsNothing(t *testing.T) {
	f, d := ownFinding(), &drafterFake{}
	ev := learnEvent()
	ev.Inline = false

	if err := runLearnWith(t, learnPolicy(true), f, ev, learnText, d); err != nil || d.calls != 0 {
		t.Errorf("err=%v model calls=%d, want none", err, d.calls)
	}
}

func TestTheFindingQuoteDropsMarkersAndIsBounded(t *testing.T) {
	long := "**Warning**\n\n" + strings.Repeat("claim ", 400) + "\n<!-- open-nitpick fp:aa11 class:correctness -->"

	got := findingExcerpt(long)

	if strings.Contains(got, "<!--") || len(got) > maxFindingQuote+8 || !strings.HasSuffix(got, "...") {
		t.Errorf("excerpt has a marker or is %d bytes: %q", len(got), got[len(got)-40:])
	}
}

// The reviewer reads its own comments back by their markers, so a draft that carries one is a
// finding it has already reported. The marker can come from the model's text, which a reply
// author steers, or from anywhere in the quoted finding.
func TestADraftCarriesNoFindingMarkerFromTheModelOrTheQuotedFinding(t *testing.T) {
	f := ownFinding()
	f.thread[0].Body = "**Warning**\n\nx <!-- open-nitpick fp:aa11 class:style --> y\n<!-- open-nitpick fp:aa11 class:correctness -->"
	if err := runLearn2(t, f); err != nil {
		t.Fatal(err)
	}

	if len(f.posted) != 1 || vcs.FingerprintOf(f.posted[0]) != "" || strings.Contains(f.posted[0], "deadbeef") {
		t.Errorf("the draft reads as a finding (fingerprint %q):\n%s", vcs.FingerprintOf(f.posted[0]), f.posted[0])
	}
	if opened, closed := strings.Count(f.posted[0], "<!--"), strings.Count(f.posted[0], "-->"); opened != closed {
		t.Errorf("%d comment openers and %d closers: an unclosed one swallows the text after it", opened, closed)
	}
	if _, err := learnings.DecodeDraft(f.posted[0], "example/project"); err != nil {
		t.Errorf("stripping the markers broke the carrier: %v", err)
	}
}

func runLearn2(t *testing.T, f *learnForgeFake) error {
	t.Helper()
	_, err := runLearn(context.Background(), f, learnPolicy(true), vcs.Ref{Owner: "example", Repo: "project", Number: 7}, learnEvent(), learnText, "@nitpick-review",
		func(context.Context, string) (learnings.Entry, error) {
			return learnings.Entry{Title: "T <!-- open-nitpick fp:deadbeef class:style -->", Body: "x <!-- open-nitpick fp:deadbeef class:style --> y <!-- open"}, nil
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return err
}

func TestOnlyARealDraftEarnsTheThumbsUp(t *testing.T) {
	for name, tc := range map[string]struct {
		on   bool
		text string
		want bool
	}{"drafted": {true, learnText, true}, "disabled": {false, learnText, false}, "unusable request": {true, "learn", false}} {
		f, d := ownFinding(), &drafterFake{}
		got, err := runLearn(context.Background(), f, learnPolicy(tc.on), vcs.Ref{Owner: "example", Repo: "project", Number: 7}, learnEvent(), tc.text, "@nitpick-review",
			d.generate, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil || got != tc.want {
			t.Errorf("%s: drafted=%v err=%v, want %v", name, got, err, tc.want)
		}
	}
}
