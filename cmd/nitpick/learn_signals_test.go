package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/signals"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

type signalFake struct {
	facts *vcs.ThreadFacts
	err   error
}

func (f signalFake) MergedThreadFacts(context.Context, string, string, int) (*vcs.ThreadFacts, error) {
	return f.facts, f.err
}

func (signalFake) Permission(context.Context, vcs.Ref, string) (string, error) { return "write", nil }

func TestTheSignalsCommandPrintsAReportWithItsReason(t *testing.T) {
	src := signalFake{facts: &vcs.ThreadFacts{PullRequests: 3}}
	var out bytes.Buffer

	if err := printSignals(t.Context(), src, "o", "r", "nitpick", 50, &out); err != nil {
		t.Fatal(err)
	}

	var report signals.Report
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatalf("output is not a report: %v\n%s", err, out.String())
	}
	if !strings.Contains(report.Reason, "3 merged pull requests were read and none has a review thread") {
		t.Errorf("reason = %q", report.Reason)
	}
}

func TestAFailedReadIsPrintedWithItsReasonAndStillReturnsTheError(t *testing.T) {
	src := signalFake{err: vcs.ErrRateLimited}
	var out bytes.Buffer

	err := printSignals(t.Context(), src, "o", "r", "nitpick", 50, &out)

	if !errors.Is(err, vcs.ErrRateLimited) || !strings.Contains(out.String(), "rate limiting") {
		t.Errorf("err=%v out=%q, want the error returned and the reason printed", err, out.String())
	}
}

func TestTheSignalsCommandNeedsARepositoryAndTheReviewersLogin(t *testing.T) {
	// The login and token are present, so only the repository can be what refuses each of these.
	t.Setenv("NITPICK_BOT_LOGIN", "nitpick")
	t.Setenv("NITPICK_GITHUB_TOKEN", "t")
	for _, args := range [][]string{{"signals"}, {"signals", "-repository", "noslash"}, {"signals", "-repository", "a/b/c"}, {"signals", "-repository", "/r"}} {
		err := runLearnings(t.Context(), args, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "-repository owner/repo") {
			t.Errorf("%v: err = %v, want the repository refused", args, err)
		}
	}
	t.Setenv("NITPICK_BOT_LOGIN", "")
	if err := runLearnings(t.Context(), []string{"signals", "-repository", "o/r"}, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "NITPICK_BOT_LOGIN") {
		t.Errorf("err = %v, want the missing login named", err)
	}
}
