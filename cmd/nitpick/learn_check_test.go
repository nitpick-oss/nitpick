package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

type ruleReaderFake struct {
	required bool
	rulesErr error
	headErr  error
	asked    string
}

func (f *ruleReaderFake) DefaultBranchHead(context.Context, string, string) (string, string, error) {
	return "trunk", "sha", f.headErr
}

func (f *ruleReaderFake) RequiresReview(_ context.Context, _, _, branch string) (bool, error) {
	f.asked = branch
	return f.required, f.rulesErr
}

func TestLearnCheckFailsAndNamesTheMissingRuleWhenNoReviewIsRequired(t *testing.T) {
	var out bytes.Buffer
	err := checkReviewRule(context.Background(), &ruleReaderFake{}, "example", "project", &out)

	if !errors.Is(err, errLearnNotReady) {
		t.Fatalf("err = %v, want errLearnNotReady", err)
	}
	if got := out.String(); !strings.HasPrefix(got, "FAIL") || !strings.Contains(got, "no active ruleset requiring an approving review") ||
		!strings.Contains(got, "Classic branch protection is not read") {
		t.Errorf("output %q does not fail for the missing rule and say classic protection is not read", got)
	}
}

func TestLearnCheckPassesButSaysItCannotSeeTheBypassList(t *testing.T) {
	var out bytes.Buffer
	f := &ruleReaderFake{required: true}

	err := checkReviewRule(context.Background(), f, "example", "project", &out)

	if err != nil {
		t.Fatalf("err = %v, want a pass", err)
	}
	if f.asked != "trunk" {
		t.Errorf("rules read for %q, want the default branch", f.asked)
	}
	if got := out.String(); !strings.HasPrefix(got, "ok") || !strings.Contains(got, "bypass list") {
		t.Errorf("output %q does not pass with the bypass-list caveat", got)
	}
}

func TestLearnCheckThatCannotReadTheRulesIsNotAFailureOfTheRepository(t *testing.T) {
	var out bytes.Buffer
	err := checkReviewRule(context.Background(), &ruleReaderFake{rulesErr: errors.New("forbidden")}, "example", "project", &out)

	if err == nil || errors.Is(err, errLearnNotReady) {
		t.Fatalf("err = %v, want a read error distinct from errLearnNotReady", err)
	}
	if out.Len() != 0 {
		t.Errorf("output %q, want nothing printed for a check that did not run", out.String())
	}
}

func TestLearnCheckRequiresARepositoryInOwnerSlashNameForm(t *testing.T) {
	for _, arg := range []string{"", "noslash", "/name", "owner/"} {
		err := runLearningCheck(context.Background(), []string{"-repository", arg}, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "requires -repository") {
			t.Errorf("-repository %q: err = %v, want the usage error", arg, err)
		}
	}
}

func TestLearnCheckThatCannotReadTheDefaultBranchIsNotAFailureOfTheRepository(t *testing.T) {
	var out bytes.Buffer
	err := checkReviewRule(context.Background(), &ruleReaderFake{headErr: errors.New("gone")}, "example", "project", &out)

	if err == nil || errors.Is(err, errLearnNotReady) {
		t.Fatalf("err = %v, want a read error distinct from errLearnNotReady", err)
	}
	if out.Len() != 0 {
		t.Errorf("output %q, want nothing printed for a check that did not run", out.String())
	}
}
