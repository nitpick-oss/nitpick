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
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

type capFake struct {
	answered  int
	countErr  error
	counted   int
	replies   []string
	repliedTo []int64
	replyErr  error
}

func (f *capFake) CountAnswers(context.Context, vcs.Ref) (int, error) {
	f.counted++
	return f.answered, f.countErr
}

func (f *capFake) ReplyToReviewComment(_ context.Context, _ vcs.Ref, id int64, body string) error {
	f.repliedTo = append(f.repliedTo, id)
	f.replies = append(f.replies, body)
	return f.replyErr
}

func capPolicy(cap int) *config.Config {
	p := &config.Config{}
	p.Review.Respond.MaxPerPullRequest = cap
	return p
}

func capCheck(t *testing.T, f *capFake, cap int, kind converse.Kind, inline bool) (bool, error) {
	t.Helper()
	ev := &converse.Event{CommentID: 4, RootID: 1, Inline: inline, Author: "alice"}
	return enforceAnswerCap(t.Context(), f, capPolicy(cap), vcs.Ref{Owner: "example", Repo: "project", Number: 7}, ev, kind,
		slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func TestAnAcceptAfterTheAnswerCapIsToldWhyNothingWasProposed(t *testing.T) {
	f := &capFake{answered: 3}

	stop, err := capCheck(t, f, 3, converse.KindAcceptLearning, true)

	if err != nil || !stop || len(f.replies) != 1 {
		t.Fatalf("stop=%v err=%v replies=%q, want one notice and a stop", stop, err, f.replies)
	}
	for _, want := range []string{"Nothing was proposed", "review.respond.max_per_pull_request", "@alice"} {
		if !strings.Contains(f.replies[0], want) {
			t.Errorf("notice %q lacks %q", f.replies[0], want)
		}
	}
	if f.repliedTo[0] != 1 {
		t.Errorf("replied on comment %d, want the thread root 1", f.repliedTo[0])
	}
	if strings.Contains(f.replies[0], vcs.AnswerMarker) {
		t.Error("the notice carries the answer marker, so it would count toward the cap it reports")
	}
}

func TestEveryOtherKindStaysSilentAfterTheAnswerCap(t *testing.T) {
	for _, kind := range []converse.Kind{converse.KindAsk, converse.KindLearn, converse.KindReview} {
		f := &capFake{answered: 3}

		stop, err := capCheck(t, f, 3, kind, true)

		if err != nil || !stop || len(f.replies) != 0 {
			t.Errorf("%s: stop=%v err=%v replies=%q, want a silent stop", kind, stop, err, f.replies)
		}
	}
}

func TestAnAcceptOutsideAThreadHasNowhereToBeToldAndStaysSilent(t *testing.T) {
	f := &capFake{answered: 3}

	stop, err := capCheck(t, f, 3, converse.KindAcceptLearning, false)

	if err != nil || !stop || len(f.replies) != 0 {
		t.Errorf("stop=%v err=%v replies=%q, want a silent stop", stop, err, f.replies)
	}
}

func TestBelowTheAnswerCapNothingIsStoppedOrSaid(t *testing.T) {
	f := &capFake{answered: 2}

	stop, err := capCheck(t, f, 3, converse.KindAcceptLearning, true)

	if err != nil || stop || len(f.replies) != 0 || f.counted != 1 {
		t.Errorf("stop=%v err=%v replies=%q counted=%d, want to carry on after one count", stop, err, f.replies, f.counted)
	}
}

func TestNoCapMeansNoCountingAndNoStop(t *testing.T) {
	f := &capFake{answered: 99}

	stop, err := capCheck(t, f, 0, converse.KindAcceptLearning, true)

	if err != nil || stop || f.counted != 0 {
		t.Errorf("stop=%v err=%v counted=%d, want no count and no stop", stop, err, f.counted)
	}
}

// Every kind that spends model credit stops when the count is unavailable, because the cap exists
// to bound that spend and a count that cannot be read cannot show it is not already exceeded.
func TestACountThatFailsStopsEveryKindThatCallsAModel(t *testing.T) {
	for _, kind := range []converse.Kind{converse.KindReview, converse.KindRestartReview, converse.KindAsk,
		converse.KindFix, converse.KindImprove, converse.KindLearn, converse.KindReply} {
		f := &capFake{countErr: errors.New("forge down")}

		stop, err := capCheck(t, f, 3, kind, true)

		if err != nil || !stop || len(f.replies) != 0 {
			t.Errorf("%s: stop=%v err=%v replies=%q, want a stop with nothing posted", kind, stop, err, f.replies)
		}
	}
}

// A resolve and an accept call no model, so an unreadable count costs nothing they could overspend
// and a person who typed one still gets the outcome.
func TestACountThatFailsDoesNotStopAKindThatCallsNoModel(t *testing.T) {
	for _, kind := range []converse.Kind{converse.KindResolve, converse.KindAcceptLearning} {
		f := &capFake{countErr: errors.New("forge down")}

		stop, err := capCheck(t, f, 3, kind, true)

		if err != nil || stop || len(f.replies) != 0 {
			t.Errorf("%s: stop=%v err=%v replies=%q, want to carry on", kind, stop, err, f.replies)
		}
	}
}

// With no cap set nothing is counted, so a failing count is never reached and nothing stops.
func TestNoCapMeansAFailingCountIsNeverReached(t *testing.T) {
	f := &capFake{countErr: errors.New("forge down")}

	stop, err := capCheck(t, f, 0, converse.KindAsk, true)

	if err != nil || stop || f.counted != 0 {
		t.Errorf("stop=%v err=%v counted=%d, want no count and no stop", stop, err, f.counted)
	}
}

func TestANoticeThatCannotBePostedIsAnErrorAndStillStopsTheRun(t *testing.T) {
	f := &capFake{answered: 3, replyErr: errors.New("forge refused")}

	stop, err := capCheck(t, f, 3, converse.KindAcceptLearning, true)

	if err == nil || !stop {
		t.Errorf("stop=%v err=%v, want the failure reported and the run stopped", stop, err)
	}
}
