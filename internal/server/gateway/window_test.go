package gateway

import (
	"math"
	"testing"
	"time"
)

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestWindowsAreUTCCalendarWindowsAndAWeekStartsOnMonday(t *testing.T) {
	// 2026-12-09 is a Wednesday.
	now := at("2026-12-09T15:42:11Z")
	for _, c := range []struct {
		w          Window
		start, end string
	}{
		{WindowHour, "2026-12-09T15:00:00Z", "2026-12-09T16:00:00Z"},
		{WindowDay, "2026-12-09T00:00:00Z", "2026-12-10T00:00:00Z"},
		{WindowWeek, "2026-12-07T00:00:00Z", "2026-12-14T00:00:00Z"},
		{WindowMonth, "2026-12-01T00:00:00Z", "2027-01-01T00:00:00Z"},
	} {
		s, e, err := c.w.Bounds(now)
		if err != nil || !s.Equal(at(c.start)) || !e.Equal(at(c.end)) {
			t.Errorf("%s = %v to %v (%v), want %s to %s", c.w, s, e, err, c.start, c.end)
		}
	}
}

func TestAWindowIsCountedInUTCWhateverZoneTheClockIsIn(t *testing.T) {
	zone := time.FixedZone("far east", 14*3600)
	// 01:00 on the 10th in +14 is 11:00 on the 9th in UTC.
	s, _, err := WindowDay.Bounds(time.Date(2026, 12, 10, 1, 0, 0, 0, zone))
	if err != nil || !s.Equal(at("2026-12-09T00:00:00Z")) {
		t.Errorf("start = %v (%v), want the UTC day of 2026-12-09", s, err)
	}
}

func TestWindowBoundsHoldOnSundayAndAcrossAYearAndALeapDay(t *testing.T) {
	// 2026-12-13 is a Sunday: the last day of the week that began on Monday the 7th.
	s, e, _ := WindowWeek.Bounds(at("2026-12-13T23:59:59Z"))
	if !s.Equal(at("2026-12-07T00:00:00Z")) || !e.Equal(at("2026-12-14T00:00:00Z")) {
		t.Errorf("a Sunday's week = %v to %v", s, e)
	}
	s, e, _ = WindowWeek.Bounds(at("2026-12-14T00:00:00Z"))
	if !s.Equal(at("2026-12-14T00:00:00Z")) || !e.Equal(at("2026-12-21T00:00:00Z")) {
		t.Errorf("Monday midnight belongs to the new week, got %v to %v", s, e)
	}
	s, e, _ = WindowMonth.Bounds(at("2028-02-29T12:00:00Z"))
	if !s.Equal(at("2028-02-01T00:00:00Z")) || !e.Equal(at("2028-03-01T00:00:00Z")) {
		t.Errorf("a leap February = %v to %v", s, e)
	}
}

func TestAnUnknownWindowIsAnError(t *testing.T) {
	if _, _, err := Window("year").Bounds(time.Now()); err == nil {
		t.Error("an unknown window had bounds")
	}
	if ValidWindow("") || ValidWindow("year") || !ValidWindow(WindowMonth) {
		t.Error("ValidWindow is wrong")
	}
}

func TestDollarsRoundTripToTheMillionthAndBadAmountsAreRefused(t *testing.T) {
	m, err := ParseDollars(12.345678)
	if err != nil || m != 12_345_678 || m.Dollars() != 12.345678 {
		t.Errorf("12.345678 = %d (%v)", m, err)
	}
	if m, err := ParseDollars(0); err != nil || m != 0 {
		t.Errorf("zero is a real limit: %d %v", m, err)
	}
	for _, bad := range []float64{-0.01, math.NaN(), math.Inf(1), 10_000_001, 1e300} {
		if _, err := ParseDollars(bad); err == nil {
			t.Errorf("ParseDollars(%v) was accepted", bad)
		}
	}
	if _, err := ParseDollars(10_000_000); err != nil {
		t.Errorf("the largest allowed amount was refused: %v", err)
	}
}

func TestACallCostsItsTokensTimesTheRateRoundedUp(t *testing.T) {
	card := Card{Input: 2.5, Output: 10, CacheRead: 1.25, CacheWrite: 3}
	// 1000*2.5 + 500*10 + 200*1.25 + 100*3 = 2500+5000+250+300 micro-dollars.
	if got := card.Cost(Usage{Input: 1000, Output: 500, CacheRead: 200, CacheWrite: 100}); got != 8050 {
		t.Errorf("cost = %d, want 8050", got)
	}
	// One token at $0.15 per million is 0.15 millionths, which rounds up to 1 and not down to 0.
	if got := (Card{Input: 0.15, Output: 0.6}).Cost(Usage{Input: 1}); got != 1 {
		t.Errorf("a fraction of a millionth rounded to %d, want 1", got)
	}
	if got := (Card{}).Cost(Usage{Input: 5_000_000}); got != 0 {
		t.Errorf("a free model cost %d", got)
	}
	// Omitting cache rates falls back to the input rate rather than billing cached tokens as free.
	if got := (Card{Input: 2, Output: 4}).Cost(Usage{Input: 100, CacheRead: 400, CacheWrite: 500}); got != 2000 {
		t.Errorf("omitted cache rates cost %d, want 2000 (input fallback)", got)
	}
}

func TestAnEstimateCountsEveryByteAsAnInputTokenAndTheWholeAnswerCeiling(t *testing.T) {
	card := Card{Input: 3, Output: 15, CacheWrite: 3.75}
	// 1000 bytes at the dearer of the input and cache-write rates, plus 200 output tokens.
	if got := card.Estimate(1000, 200, 1); got != Money(1000*3.75+200*15) {
		t.Errorf("estimate = %d", got)
	}
	if got := (Card{Input: 3, Output: 15}).Estimate(0, 0, 1); got != 0 {
		t.Errorf("an empty request estimated %d", got)
	}
}

func TestAnEstimateCountsTheOutputOnceForEveryAnswerAskedForAndNeverOverflows(t *testing.T) {
	card := Card{Input: 0, Output: 1000}
	one := card.Estimate(0, 50, 1)
	if got := card.Estimate(0, 50, 4); got != 4*one {
		t.Errorf("four answers = %d, want four times %d", got, one)
	}
	if got := card.Estimate(0, 50, 0); got != one {
		t.Errorf("no answers = %d, want it read as one: %d", got, one)
	}
	// The input is read once whatever the number of answers.
	priced := Card{Input: 2, Output: 0}
	if a, b := priced.Estimate(1000, 0, 1), priced.Estimate(1000, 0, 9); a != b || a != 2000 {
		t.Errorf("input = %d and %d, want 2000 for both", a, b)
	}
	for name, got := range map[string]Money{
		"a huge count":   card.Estimate(0, 1000, math.MaxInt),
		"a huge ceiling": card.Estimate(0, math.MaxInt, math.MaxInt),
		"both":           (Card{Input: 1e12, Output: 1e12}).Estimate(math.MaxInt, math.MaxInt, math.MaxInt),
	} {
		if got != MaxMoney {
			t.Errorf("%s = %d, want it held at MaxMoney (%d) so a cap refuses it and nothing wraps negative", name, got, MaxMoney)
		}
	}
}
