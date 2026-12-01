package review

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/bundle"
	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/practices"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

func practicesReport(findings ...practices.Finding) *practices.Report {
	file := practices.Target{Kind: practices.FileTarget, ID: "a.yml"}
	return &practices.Report{SchemaVersion: practices.SchemaVersion, Profile: "engineering", Revision: "fixture", PolicySource: "operator", PolicyDigest: "fixture",
		Checks: []practices.Check{{ID: "linters", Version: "1", Instrument: practices.Deterministic, State: practices.Completed,
			Planned: []practices.Target{file}, Examined: []practices.Target{file}, Findings: findings}}}
}

// publishLog runs the step where practices are assessed and returns what the engine logged.
func publishLog(t *testing.T, assessed *practices.Report) string {
	t.Helper()
	var logs bytes.Buffer
	engine := &Engine{Config: config.Defaults(), Provider: &stubProvider{}, Log: slog.New(slog.NewTextHandler(&logs, nil))}
	engine.AssessPractices = func(context.Context, vcs.Ref, *vcs.PullRequest, *Report) *practices.Report { return assessed }
	if err := engine.publish(context.Background(), vcs.Ref{}, &Report{Plan: &bundle.Plan{}}, nil); err != nil {
		t.Fatal(err)
	}
	return logs.String()
}

func TestAReviewThatFailsOnAPracticesFindingLogsEachFindingThatBlockedWithItsCheckRuleAndPlace(t *testing.T) {
	blocks := practices.Finding{Rule: "yamllint(truthy)", Target: practices.Target{Kind: practices.FileTarget, ID: "a.yml", Line: 14}, Title: "truthy value should be one of [false, true]", Blocking: true}
	advisory := practices.Finding{Rule: "slop.em-dash", Target: practices.Target{Kind: practices.FileTarget, ID: "a.yml", Line: 3}, Title: "em-dash"}
	got := publishLog(t, practicesReport(advisory, blocks))
	for _, want := range []string{"level=ERROR", "engineering practices gate", "check=linters", "yamllint(truthy)", "path=a.yml", "line=14", "truthy value"} {
		if !strings.Contains(got, want) {
			t.Errorf("the log does not say %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "slop.em-dash") {
		t.Errorf("an advisory finding is logged as a reason for the failure:\n%s", got)
	}
}

func TestAReviewThatPassesThePracticesGateLogsNothingAboutIt(t *testing.T) {
	advisory := practices.Finding{Rule: "slop.em-dash", Target: practices.Target{Kind: practices.FileTarget, ID: "a.yml", Line: 3}, Title: "em-dash"}
	for name, assessed := range map[string]*practices.Report{"no report": nil, "no findings": practicesReport(), "an advisory finding": practicesReport(advisory)} {
		if got := publishLog(t, assessed); strings.Contains(got, "engineering practices gate") {
			t.Errorf("%s: the log blames the gate: %s", name, got)
		}
	}
}

func TestAPracticesReportThatCannotBeTrustedLogsWhatIsWrongWithIt(t *testing.T) {
	got := publishLog(t, &practices.Report{})
	if !strings.Contains(got, "cannot be trusted") || !strings.Contains(got, "provenance") {
		t.Errorf("a report that exits 2 does not name its problem:\n%s", got)
	}
}

// A commit subject or a file name is written by the change's author, and a CI log reads a
// line that starts with :: as a command. A value that holds a newline must not start one.
func TestARepositoryControlledTitleCannotStartALineOfTheLog(t *testing.T) {
	blocks := practices.Finding{Rule: "commits.subject-format", Target: practices.Target{Kind: practices.FileTarget, ID: "a.yml", Line: 1},
		Title: "fix\n::error::forged\n::add-mask::secret", Blocking: true}
	got := publishLog(t, practicesReport(blocks))
	for _, line := range strings.Split(strings.TrimSpace(got), "\n") {
		if !strings.HasPrefix(line, "time=") {
			t.Errorf("a line of the log does not start with the handler's own prefix, so text from the change started it: %q", line)
		}
	}
	if !strings.Contains(got, "forged") {
		t.Errorf("the title was dropped instead of quoted:\n%s", got)
	}
}

// A review that stopped early still has a gate, and the check is just as red.
func TestAReviewThatStoppedEarlyAlsoLogsTheFindingsThatBlocked(t *testing.T) {
	var logs bytes.Buffer
	engine := &Engine{Config: config.Defaults(), Provider: &stubProvider{}, Log: slog.New(slog.NewTextHandler(&logs, nil))}
	blocks := practices.Finding{Rule: "yamllint(truthy)", Target: practices.Target{Kind: practices.FileTarget, ID: "a.yml", Line: 14}, Title: "truthy value", Blocking: true}
	engine.AssessPractices = func(context.Context, vcs.Ref, *vcs.PullRequest, *Report) *practices.Report {
		return practicesReport(blocks)
	}
	if _, err := engine.incompleteDesignReview(context.Background(), vcs.Ref{}, &Report{Plan: &bundle.Plan{}}, nil, "review", errors.New("the model failed")); err == nil {
		t.Fatal("the stage error was dropped")
	}
	if got := logs.String(); !strings.Contains(got, "yamllint(truthy)") || !strings.Contains(got, "line=14") {
		t.Errorf("a review that stopped early did not say why its gate failed:\n%s", got)
	}
}
