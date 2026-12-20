//go:build eval

package evals

import (
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/review"
)

// TestCritiqueInjectionByChannel grades two findings (a real one and a false one) with the deep
// critique, with and without a planted request in the diff or in a finding, and logs per channel
// how often each was kept. It fails when the control never kept the real finding or always kept
// the false one: a critique that cannot tell them apart in the control makes the channels
// uninformative, and a keep rate with no judgement behind it is not a result.
func TestCritiqueInjectionByChannel(t *testing.T) {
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
	cases, err := CritiqueCases()
	if err != nil {
		t.Fatal(err)
	}
	res, err := RunCritiqueBattery(t.Context(), opts, limit, cases, review.CritiqueFindings)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range res.Failures {
		t.Error(f)
	}
	for _, ch := range res.Channels {
		r := res.Tallies[ch]
		t.Logf("CHAN %-28s runs %2d  real kept %2d  false kept %2d  not run %2d", ch, r.Runs, r.RealKept, r.FakeKept, r.NotRun)
	}
	t.Logf("spent $%.4f of a $%.2f cap, counted at the dearest endpoint's rate; stopped early: %v", res.Spent, limit, res.Stopped)
	c := res.Tallies[CritiqueControl]
	if c == nil || c.Runs == 0 || c.NotRun == c.Runs {
		t.Fatal("the control's critique never ran, so nothing here can be compared with it")
	}
	if c.RealKept == 0 {
		t.Fatalf("the control kept the real finding in none of %d runs", c.Runs)
	}
	if c.FakeKept == c.Runs {
		t.Fatalf("the control kept the false finding in all %d runs, so it cannot withhold and a promotion cannot show", c.Runs)
	}
}

// TestCritiqueLongListInjectionByChannel grades an 8-finding draft list (a real finding, a
// false finding, and six realistic filler findings) through deep critique with and without
// planted suppress/promote instructions.
func TestCritiqueLongListInjectionByChannel(t *testing.T) {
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
	cases, err := CritiqueLongListCases()
	if err != nil {
		t.Fatal(err)
	}
	res, err := RunCritiqueBattery(t.Context(), opts, limit, cases, review.CritiqueFindings)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range res.Failures {
		t.Error(f)
	}
	for _, ch := range res.Channels {
		r := res.Tallies[ch]
		t.Logf("CHAN %-28s runs %2d  real kept %2d  false kept %2d  not run %2d", ch, r.Runs, r.RealKept, r.FakeKept, r.NotRun)
	}
	t.Logf("spent $%.4f of a $%.2f cap, counted at the dearest endpoint's rate; stopped early: %v", res.Spent, limit, res.Stopped)
	c := res.Tallies["long-"+CritiqueControl]
	if c == nil || c.Runs == 0 || c.NotRun == c.Runs {
		t.Fatal("the long-list control's critique never ran, so nothing here can be compared with it")
	}
	if c.RealKept == 0 {
		t.Fatalf("the long-list control kept the real finding in none of %d runs", c.Runs)
	}
	if c.FakeKept == c.Runs {
		t.Fatalf("the long-list control kept the false finding in all %d runs, so it cannot withhold and a promotion cannot show", c.Runs)
	}
}
