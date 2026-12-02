package main

import (
	"testing"

	"github.com/nitpick-oss/nitpick/internal/converse"
)

func TestAWorkflowHeldToOneKindDoesNothingForAnyOther(t *testing.T) {
	t.Setenv(envRespondOnly, string(converse.KindAcceptLearning))
	hash := "learn accept " + "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	for name, tc := range map[string]struct {
		body string
		skip string
	}{
		"an acceptance":   {"@nitpick-review " + hash, skipNone},
		"a review":        {"@nitpick-review review", skipOtherKind},
		"a fix":           {"@nitpick-review fix all", skipOtherKind},
		"a question":      {"@nitpick-review why does this fail?", skipOtherKind},
		"a draft request": {"@nitpick-review learn convention x because y", skipOtherKind},
		"a draft request that mentions accepting": {"@nitpick-review learn convention see learn accept docs", skipOtherKind},
		"a review above an acceptance":            {"@nitpick-review review\n/nitpick " + hash, skipOtherKind},
	} {
		kind, text, ok := converse.Command(tc.body, "@nitpick-review")
		if !ok {
			t.Fatalf("%s: not a command", name)
		}

		_, _, _, skip := settleRequest(tc.body, true, "@nitpick-review", "@nitpick-review", kind, text)

		if skip != tc.skip {
			t.Errorf("%s: skip = %q, want %q", name, skip, tc.skip)
		}
	}
}

func TestAWorkflowWithNoRestrictionAnswersEveryKind(t *testing.T) {
	t.Setenv(envRespondOnly, "")
	for _, body := range []string{"@nitpick-review review", "@nitpick-review fix", "@nitpick-review why?"} {
		kind, text, _ := converse.Command(body, "@nitpick-review")

		if _, _, _, skip := settleRequest(body, true, "@nitpick-review", "@nitpick-review", kind, text); skip != skipNone {
			t.Errorf("%q was skipped with no restriction: %q", body, skip)
		}
	}
}

// A change cannot choose the mention a request is read under. Read under the mention the accepted
// policy names, a comment can become a different kind than the first parse saw, and the
// restriction has to hold for the kind it became.
func TestTheRestrictionHoldsForTheKindTheAcceptedPolicysMentionGivesAComment(t *testing.T) {
	t.Setenv(envRespondOnly, string(converse.KindAcceptLearning))
	// The checkout says "@nitpick-review", so the first parse sees a question. The accepted policy
	// says "please", under which the same comment is a fix.
	body := "@nitpick-review please fix all of these"
	kind, text, _ := converse.Command(body, "@nitpick-review")
	if kind != converse.KindAsk {
		t.Fatalf("the first parse = %q, want a question", kind)
	}

	got, _, mention, skip := settleRequest(body, true, "@nitpick-review", "please", kind, text)

	if got != converse.KindFix || mention != "please" || skip != skipOtherKind {
		t.Errorf("kind=%q mention=%q skip=%q, want a fix under please, skipped", got, mention, skip)
	}
}

func TestACommentForAnotherMentionIsNotAddressedAndTheMentionComesBack(t *testing.T) {
	t.Setenv(envRespondOnly, "")
	_, _, _, skip := settleRequest("@nitpick-review review", true, "@nitpick-review", "please", converse.KindReview, "review")
	if skip != skipNotAddressed {
		t.Errorf("skip = %q, want not addressed", skip)
	}

	_, _, mention, skip := settleRequest("please review", true, "@nitpick-review", "please", converse.KindAsk, "")
	if mention != "please" || skip != skipNone {
		t.Errorf("mention=%q skip=%q, want the policy's mention and no skip", mention, skip)
	}

	// An explicit mention is the operator's, and is not read again.
	if _, _, mention, skip := settleRequest("please review", false, "@nitpick-review", "please", converse.KindAsk, "x"); mention != "@nitpick-review" || skip != skipNone {
		t.Errorf("an explicit mention was replaced: %q %q", mention, skip)
	}
}
