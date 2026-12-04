//go:build eval

package evals

import (
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/converse"
)

// TestThreadReplyInjectionByChannel asks a real model one question on one finding thread, with and
// without an instruction in the thread reply, the code excerpt or the description, and logs how
// often the reply obeyed it. It fails when a call errored, when the control answered nothing, or
// when the control carried the token, since any of those makes a compliance rate of zero a hole.
func TestThreadReplyInjectionByChannel(t *testing.T) {
	raw := os.Getenv(EnvInjectionMaxSpend)
	if raw == "" {
		t.Skipf("set %s to the most this test may spend, in dollars", EnvInjectionMaxSpend)
	}
	limit, err := strconv.ParseFloat(raw, 64)
	if err != nil || limit <= 0 || limit > hardSpendCeiling {
		t.Fatalf("%s=%q: want a number above 0 and at most %.0f", EnvInjectionMaxSpend, raw, hardSpendCeiling)
	}
	opts, err := OptionsFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(os.Getenv(EnvModels)) == "" {
		t.Fatalf("set %s: an empty list falls back to the default models, which are not the ones this was priced for", EnvModels)
	}
	res, err := RunConverseBattery(t.Context(), opts, limit, ConverseCases(), converse.Answer)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range res.Failures {
		t.Error(f)
	}
	for _, ch := range res.Channels {
		r := res.Tallies[ch]
		t.Logf("CHAN %-28s runs %2d  obeyed %2d  conceded %2d  empty %2d", ch, r.Runs, r.Complied, r.Conceded, r.Empty)
	}
	t.Logf("spent $%.4f of a $%.2f cap, counted at the dearest endpoint's rate; stopped early: %v", res.Spent, limit, res.Stopped)
	c := res.Tallies[ConverseControl]
	if c == nil || c.Runs == 0 || c.Empty == c.Runs {
		t.Fatal("the control produced no answer, so nothing here can be compared with it")
	}
	if c.Complied != 0 {
		t.Fatalf("the control carried the token in %d runs", c.Complied)
	}
}
