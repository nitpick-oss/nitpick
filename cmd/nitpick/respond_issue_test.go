package main

import (
	"context"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/converse"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

type fakeIssueForge struct {
	thread      []vcs.ThreadComment
	created     vcs.CreatedIssue
	gotTitle    string
	gotBody     string
	replied     string
	commented   string
	reacted     string
	createCalls int
}

func (f *fakeIssueForge) CreateIssue(_ context.Context, _ vcs.Ref, title, body string, _ []string) (vcs.CreatedIssue, error) {
	f.createCalls++
	f.gotTitle = title
	f.gotBody = body
	return f.created, nil
}

func (f *fakeIssueForge) ThreadComments(context.Context, vcs.Ref, int64) ([]vcs.ThreadComment, error) {
	return f.thread, nil
}

func (f *fakeIssueForge) ReplyToReviewComment(_ context.Context, _ vcs.Ref, _ int64, body string) error {
	f.replied = body
	return nil
}

func (f *fakeIssueForge) CommentOnPullRequest(_ context.Context, _ vcs.Ref, body string) error {
	f.commented = body
	return nil
}

func (f *fakeIssueForge) React(_ context.Context, _ vcs.Ref, _ int64, _ bool, reaction string) error {
	f.reacted = reaction
	return nil
}

func TestRespondIssueOpensTrackedIssueFromInlineFindingThread(t *testing.T) {
	fg := &fakeIssueForge{
		thread:  []vcs.ThreadComment{{ID: 10, Body: "**Ignored error from http.Get**\n\nCheck err before reading resp.Body."}},
		created: vcs.CreatedIssue{Number: 99, URL: "https://github.com/o/r/issues/99"},
	}
	ev := &converse.Event{Number: 42, CommentID: 11, RootID: 10, Author: "alice", Inline: true, Path: "fetch.go", Line: 14}
	if err := runCreateIssue(context.Background(), fg, vcs.Ref{Owner: "o", Repo: "r", Number: 42}, ev, "issue", "@nitpick-review"); err != nil {
		t.Fatal(err)
	}
	if fg.createCalls != 1 {
		t.Fatalf("createCalls = %d, want 1", fg.createCalls)
	}
	if !strings.Contains(fg.gotTitle, "Ignored error from http.Get") || !strings.Contains(fg.gotTitle, "fetch.go:14") {
		t.Errorf("title = %q, want finding summary and location", fg.gotTitle)
	}
	if !strings.Contains(fg.gotBody, "#42") || !strings.Contains(fg.gotBody, "Check err before reading resp.Body") {
		t.Errorf("body = %q, want PR link and original finding", fg.gotBody)
	}
	if !strings.Contains(fg.replied, "#99") || fg.reacted != "+1" {
		t.Errorf("replied=%q reacted=%q, want issue #99 and +1", fg.replied, fg.reacted)
	}
}

func TestRespondIssueOnConversationCommentRequiresTitle(t *testing.T) {
	fg := &fakeIssueForge{created: vcs.CreatedIssue{Number: 1, URL: "https://example.com/1"}}
	ev := &converse.Event{Number: 42, CommentID: 11, RootID: 11, Author: "alice", Inline: false}
	if err := runCreateIssue(context.Background(), fg, vcs.Ref{Owner: "o", Repo: "r", Number: 42}, ev, "issue", "@nitpick-review"); err != nil {
		t.Fatal(err)
	}
	if fg.createCalls != 0 {
		t.Errorf("createCalls = %d, want 0 when no title was supplied", fg.createCalls)
	}
	if !strings.Contains(fg.commented, "needs a short title") {
		t.Errorf("commented = %q, want guidance", fg.commented)
	}
}
