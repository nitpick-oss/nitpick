package gateway

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
)

const usd = Money(1_000_000)

func setBudget(tb testing.TB, r *rig, scope, subject string, w Window, dollars float64) Budget {
	tb.Helper()
	m, err := ParseDollars(dollars)
	if err != nil {
		tb.Fatal(err)
	}
	b, err := r.store.SetBudget(bg, scope, subject, w, m, "root")
	if err != nil {
		tb.Fatal(err)
	}
	return b
}

func reserve(tb testing.TB, r *rig, subject string, want Money) (Hold, []Refusal) {
	tb.Helper()
	h, ref, err := r.store.Reserve(bg, subject, want, 0)
	if err != nil {
		tb.Fatal(err)
	}
	return h, ref
}

func settle(tb testing.TB, r *rig, h Hold, subject string, cost Money) {
	tb.Helper()
	if err := r.store.Settle(bg, h, Call{Subject: subject, Provider: "openai", Model: "openai:gpt-4o", Cost: cost, PriceSource: SourceCatalog}); err != nil {
		tb.Fatal(err)
	}
}

func raise(tb testing.TB, r *rig, scope, subject string, w Window, add Money, lasts time.Duration) Raise {
	tb.Helper()
	out, err := r.store.CreateRaise(bg, NewRaise{Scope: scope, Subject: subject, Window: w, Add: add, ExpiresAt: time.Now().Add(lasts)}, "root")
	if err != nil {
		tb.Fatal(err)
	}
	return out
}

func release(tb testing.TB, r *rig, h Hold) {
	tb.Helper()
	if err := r.store.Release(bg, h); err != nil {
		tb.Fatal(err)
	}
}

func count(tb testing.TB, r *rig, table string) int64 {
	tb.Helper()
	var n int64
	if err := r.db.WithContext(bg).Table(table).Count(&n).Error; err != nil {
		tb.Fatal(err)
	}
	return n
}

func TestWithNoBudgetsARequestIsAdmittedAndTheCallIsStillRecorded(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		h, ref := reserve(t, r, "ana", 5*usd)
		if len(ref) != 0 || h.ID == 0 {
			t.Fatalf("with no caps the request was refused or unheld: %+v %+v", h, ref)
		}
		settle(t, r, h, "ana", 4*usd)
		if n := count(t, r, "gateway_ledger"); n != 1 {
			t.Errorf("%d ledger rows, want 1: no cap does not mean no record", n)
		}
		if n := count(t, r, "gateway_holds"); n != 0 {
			t.Errorf("%d holds left after settling", n)
		}
	})
}

func TestARequestThatDoesNotFitIsRefusedWithTheFiguresAndNothingIsHeld(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		setBudget(t, r, ScopePerson, "ana", WindowDay, 10)
		first, _ := reserve(t, r, "ana", 6*usd)
		settle(t, r, first, "ana", 6*usd)

		h, ref := reserve(t, r, "ana", 5*usd)
		if h.ID != 0 || len(ref) != 1 {
			t.Fatalf("a request of $5 with $4 left was admitted: %+v %+v", h, ref)
		}
		got := ref[0]
		if got.Scope != ScopePerson || got.Window != WindowDay || got.Limit != 10*usd || got.Spent != 6*usd || got.Headroom() != 4*usd || got.Wanted != 5*usd {
			t.Errorf("refusal figures = %+v", got)
		}
		_, end, _ := WindowDay.Bounds(time.Now())
		if !got.ResetsAt.Equal(end) {
			t.Errorf("resets at %v, want %v", got.ResetsAt, end)
		}
		for _, want := range []string{"your day budget is $10.00", "$6.00 is spent or reserved", "$4.00 is left", "up to $5.00"} {
			if !strings.Contains(got.Error(), want) {
				t.Errorf("the refusal text %q lacks %q", got.Error(), want)
			}
		}
		if n := count(t, r, "gateway_holds"); n != 0 {
			t.Errorf("a refused request left %d holds", n)
		}
		if h, ref = reserve(t, r, "ana", 4*usd); h.ID == 0 || len(ref) != 0 {
			t.Errorf("a request that exactly fits was refused: %+v", ref)
		}
	})
}

func TestAnOpenHoldCountsAgainstTheNextRequest(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		setBudget(t, r, ScopePerson, "ana", WindowHour, 10)
		first, _ := reserve(t, r, "ana", 7*usd)
		if first.ID == 0 {
			t.Fatal("the first request was refused")
		}
		_, ref := reserve(t, r, "ana", 4*usd)
		if len(ref) != 1 || ref[0].Held != 7*usd || ref[0].Spent != 0 {
			t.Fatalf("a second request beside a $7 hold = %+v, want a refusal that shows $7 held", ref)
		}
		if err := r.store.Release(bg, first); err != nil {
			t.Fatal(err)
		}
		if h, ref := reserve(t, r, "ana", 4*usd); h.ID == 0 {
			t.Errorf("releasing the hold did not give the room back: %+v", ref)
		}
	})
}

func TestSettlingBelowTheEstimateGivesTheDifferenceBack(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		setBudget(t, r, ScopePerson, "ana", WindowDay, 10)
		h, _ := reserve(t, r, "ana", 9*usd)
		settle(t, r, h, "ana", 1*usd)
		if h2, ref := reserve(t, r, "ana", 9*usd); h2.ID == 0 {
			t.Errorf("after settling at $1 the $9 estimate was not given back: %+v", ref)
		}
	})
}

func TestAHoldThatWasNeverSettledStopsCountingWhenItExpires(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		setBudget(t, r, ScopePerson, "ana", WindowDay, 10)
		stale, _, err := r.store.Reserve(bg, "ana", 9*usd, time.Millisecond)
		if err != nil || stale.ID == 0 {
			t.Fatalf("reserve = %+v %v", stale, err)
		}
		time.Sleep(20 * time.Millisecond)
		h, ref := reserve(t, r, "ana", 9*usd)
		if h.ID == 0 {
			t.Fatalf("a crashed request's hold still counted: %+v", ref)
		}
		if n := count(t, r, "gateway_holds"); n != 1 {
			t.Errorf("%d holds, want only the live one: the lapsed hold should be cleared", n)
		}
	})
}

func TestACallThatSettlesAfterItsHoldLapsedIsStillRecorded(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		setBudget(t, r, ScopePerson, "ana", WindowDay, 10)
		h, _, _ := r.store.Reserve(bg, "ana", 3*usd, time.Millisecond)
		time.Sleep(20 * time.Millisecond)
		reserve(t, r, "ana", 1*usd) // clears the lapsed hold
		settle(t, r, h, "ana", 3*usd)
		if _, ref := reserve(t, r, "ana", 7*usd+1); len(ref) != 1 || ref[0].Spent < 3*usd {
			t.Errorf("a slow call's spend was lost: %+v", ref)
		}
	})
}

func TestEveryCapThatAppliesMustHaveRoomAndEachOneRefuses(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		setBudget(t, r, ScopePerson, "ana", WindowHour, 2)
		setBudget(t, r, ScopePerson, "ana", WindowMonth, 100)
		setBudget(t, r, ScopeServer, "", WindowDay, 50)
		_, ref := reserve(t, r, "ana", 3*usd)
		if len(ref) != 1 || ref[0].Window != WindowHour || ref[0].Scope != ScopePerson {
			t.Errorf("only the hour cap binds at $3: %+v", ref)
		}
		_, ref = reserve(t, r, "ana", 60*usd)
		if len(ref) != 2 {
			t.Fatalf("a $60 request breaks the hour and the server's day, got %+v", ref)
		}
		seen := map[string]bool{}
		for _, f := range ref {
			seen[f.Scope+"/"+string(f.Window)] = true
		}
		if !seen["person/hour"] || !seen["server/day"] {
			t.Errorf("refusals = %v", seen)
		}
	})
}

func TestTheServerCapCountsEveryoneAndAPersonCapCountsOnlyThem(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		setBudget(t, r, ScopeServer, "", WindowDay, 10)
		setBudget(t, r, ScopePerson, "ana", WindowDay, 8)
		h, _ := reserve(t, r, "bob", 7*usd)
		settle(t, r, h, "bob", 7*usd)
		_, ref := reserve(t, r, "ana", 4*usd)
		if len(ref) != 1 || ref[0].Scope != ScopeServer || ref[0].Spent != 7*usd {
			t.Errorf("bob's spend should count against the server cap for ana: %+v", ref)
		}
		if h, ref := reserve(t, r, "ana", 3*usd); h.ID == 0 {
			t.Errorf("ana's own cap holds $8 and bob's spend is not hers: %+v", ref)
		}
	})
}

func TestADefaultBudgetBindsAPersonWithNoneOfTheirOwnAndAnOwnBudgetReplacesIt(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		setBudget(t, r, ScopeDefault, "", WindowDay, 5)
		if _, ref := reserve(t, r, "new-hire", 6*usd); len(ref) != 1 || ref[0].Scope != ScopePerson || ref[0].Subject != "new-hire" || ref[0].Limit != 5*usd {
			t.Fatalf("a new person is bound by the default: %+v", ref)
		}
		// The default is per person: one person's spend does not use up another's.
		h, _ := reserve(t, r, "new-hire", 5*usd)
		settle(t, r, h, "new-hire", 5*usd)
		if h2, ref := reserve(t, r, "other", 5*usd); h2.ID == 0 {
			t.Errorf("a default budget counted someone else's spend: %+v", ref)
		}
		setBudget(t, r, ScopePerson, "lead", WindowDay, 50)
		if h3, ref := reserve(t, r, "lead", 20*usd); h3.ID == 0 {
			t.Errorf("an own budget of $50 did not replace the $5 default: %+v", ref)
		}
		// A default for another window still applies beside an own budget for this one.
		setBudget(t, r, ScopeDefault, "", WindowHour, 1)
		if _, ref := reserve(t, r, "lead", 2*usd); len(ref) != 1 || ref[0].Window != WindowHour {
			t.Errorf("the hour default should still bind lead: %+v", ref)
		}
	})
}

func TestARaiseLiftsTheCapAndAnExpiredOrRevokedOneDoesNot(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		setBudget(t, r, ScopePerson, "ana", WindowDay, 5)
		if _, ref := reserve(t, r, "ana", 8*usd); len(ref) != 1 {
			t.Fatal("setup: $8 should not fit a $5 cap")
		}
		raise, err := r.store.CreateRaise(bg, NewRaise{Scope: ScopePerson, Subject: "ana", Window: WindowDay, Add: 5 * usd, ExpiresAt: time.Now().Add(time.Hour), Reason: "release week"}, "root")
		if err != nil {
			t.Fatal(err)
		}
		h, ref := reserve(t, r, "ana", 8*usd)
		if h.ID == 0 {
			t.Fatalf("a $5 raise on a $5 cap did not admit $8: %+v", ref)
		}
		release(t, r, h)

		if err := r.store.RevokeRaise(bg, raise.ID, "root"); err != nil {
			t.Fatal(err)
		}
		if _, ref := reserve(t, r, "ana", 8*usd); len(ref) != 1 || ref[0].Limit != 5*usd {
			t.Errorf("a revoked raise still lifted the cap: %+v", ref)
		}

		// A raise that has run out stops counting without anyone removing it.
		r.db.WithContext(bg).Table("gateway_raises").Where("id = ?", raise.ID).Updates(map[string]any{"revoked_at": nil, "expires_at": time.Now().Add(-time.Minute)})
		if _, ref := reserve(t, r, "ana", 8*usd); len(ref) != 1 || ref[0].Limit != 5*usd {
			t.Errorf("an expired raise still lifted the cap: %+v", ref)
		}
	})
}

func TestARaiseForAPersonAppliesWhenTheirLimitComesFromTheDefault(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		setBudget(t, r, ScopeDefault, "", WindowDay, 5)
		if _, err := r.store.CreateRaise(bg, NewRaise{Scope: ScopePerson, Subject: "ana", Window: WindowDay, Add: 10 * usd, ExpiresAt: time.Now().Add(time.Hour)}, "root"); err != nil {
			t.Fatal(err)
		}
		if h, ref := reserve(t, r, "ana", 12*usd); h.ID == 0 {
			t.Errorf("ana's raise did not lift her default: %+v", ref)
		}
		if _, ref := reserve(t, r, "bob", 12*usd); len(ref) != 1 {
			t.Errorf("ana's raise lifted bob's cap: %+v", ref)
		}
	})
}

func TestARaiseBelongsToItsWindowAndItsPerson(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		setBudget(t, r, ScopePerson, "ana", WindowDay, 5)
		setBudget(t, r, ScopePerson, "ana", WindowMonth, 5)
		raise(t, r, ScopePerson, "ana", WindowDay, 10*usd, time.Hour)
		if _, ref := reserve(t, r, "ana", 8*usd); len(ref) != 1 || ref[0].Window != WindowMonth {
			t.Errorf("a day raise must leave the month cap in force: %+v", ref)
		}
	})
}

func TestARaiseThatIsNotAcceptableIsRefusedWithAReasonAndWritesNothing(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		soon := time.Now().Add(time.Hour)
		for name, in := range map[string]NewRaise{
			"no amount":        {Scope: ScopePerson, Subject: "ana", Window: WindowDay, ExpiresAt: soon},
			"a negative":       {Scope: ScopePerson, Subject: "ana", Window: WindowDay, Add: -usd, ExpiresAt: soon},
			"already over":     {Scope: ScopePerson, Subject: "ana", Window: WindowDay, Add: usd, ExpiresAt: time.Now().Add(-time.Second)},
			"too long":         {Scope: ScopePerson, Subject: "ana", Window: WindowDay, Add: usd, ExpiresAt: time.Now().AddDate(0, 0, MaxRaiseDays+2)},
			"a default":        {Scope: ScopeDefault, Window: WindowDay, Add: usd, ExpiresAt: soon},
			"no person":        {Scope: ScopePerson, Window: WindowDay, Add: usd, ExpiresAt: soon},
			"server and named": {Scope: ScopeServer, Subject: "ana", Window: WindowDay, Add: usd, ExpiresAt: soon},
			"a bad window":     {Scope: ScopeServer, Window: "year", Add: usd, ExpiresAt: soon},
			"too much":         {Scope: ScopeServer, Window: WindowDay, Add: MaxMoney + 1, ExpiresAt: soon},
		} {
			if _, err := r.store.CreateRaise(bg, in, "root"); !errors.Is(err, ErrInvalid) {
				t.Errorf("%s: err = %v, want ErrInvalid", name, err)
			}
		}
		if n := count(t, r, "gateway_raises"); n != 0 {
			t.Errorf("%d raises were written by refused calls", n)
		}
	})
}

func TestAPersonAsksAnAdministratorDecidesAndApprovingCreatesTheRaise(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		setBudget(t, r, ScopePerson, "ana", WindowDay, 5)
		req, err := r.store.AskForMore(bg, "ana", WindowDay, 20*usd, "release week")
		if err != nil || req.Status != StatusPending {
			t.Fatalf("ask = %+v %v", req, err)
		}
		if _, ref := reserve(t, r, "ana", 8*usd); len(ref) != 1 {
			t.Fatal("asking must not raise anything")
		}
		got, err := r.store.Decide(bg, req.ID, Decision{Approve: true, Add: 6 * usd, ExpiresAt: time.Now().Add(24 * time.Hour), Note: "ok for a day"}, "root")
		if err != nil || got.Status != StatusApproved || got.RaiseID == nil || got.DecidedBy != "root" {
			t.Fatalf("approve = %+v %v", got, err)
		}
		// The administrator gave less than was asked for, and that is what applies.
		if h, ref := reserve(t, r, "ana", 10*usd); h.ID == 0 {
			t.Errorf("$5 plus the $6 granted should admit $10: %+v", ref)
		}
		if _, ref := reserve(t, r, "ana", 12*usd); len(ref) != 1 || ref[0].Limit != 11*usd {
			t.Errorf("the grant was $6, not the $20 asked for: %+v", ref)
		}
		raises, _ := r.store.Raises(bg, false)
		if len(raises) != 1 || raises[0].RequestID == nil || *raises[0].RequestID != req.ID || raises[0].Subject != "ana" {
			t.Errorf("the raise should point back at the request: %+v", raises)
		}
	})
}

func TestADeniedRequestRaisesNothingAndARequestIsDecidedOnce(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		setBudget(t, r, ScopePerson, "ana", WindowDay, 5)
		req, _ := r.store.AskForMore(bg, "ana", WindowDay, 20*usd, "")
		got, err := r.store.Decide(bg, req.ID, Decision{Note: "not this week"}, "root")
		if err != nil || got.Status != StatusDenied || got.DecisionNote != "not this week" || got.RaiseID != nil {
			t.Fatalf("deny = %+v %v", got, err)
		}
		if n := count(t, r, "gateway_raises"); n != 0 {
			t.Errorf("a denial wrote %d raises", n)
		}
		if _, err := r.store.Decide(bg, req.ID, Decision{Approve: true, Add: usd, ExpiresAt: time.Now().Add(time.Hour)}, "root"); !errors.Is(err, ErrConflict) {
			t.Errorf("a second decision = %v, want ErrConflict", err)
		}
		if n := count(t, r, "gateway_raises"); n != 0 {
			t.Errorf("a refused second decision wrote %d raises", n)
		}
		if _, err := r.store.Decide(bg, 9999, Decision{}, "root"); !errors.Is(err, ErrNotFound) {
			t.Errorf("an unknown request = %v", err)
		}
	})
}

func TestAnApprovalWithNoAmountOrNoEndIsRefusedAndTheRequestStaysOpen(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		req, _ := r.store.AskForMore(bg, "ana", WindowDay, 20*usd, "")
		for name, d := range map[string]Decision{
			"no amount": {Approve: true, ExpiresAt: time.Now().Add(time.Hour)},
			"no end":    {Approve: true, Add: usd},
		} {
			if _, err := r.store.Decide(bg, req.ID, d, "root"); !errors.Is(err, ErrInvalid) {
				t.Errorf("%s: %v, want ErrInvalid", name, err)
			}
		}
		open, _ := r.store.Requests(bg, StatusPending)
		if len(open) != 1 || open[0].Status != StatusPending {
			t.Errorf("a refused approval closed the request: %+v", open)
		}
	})
}

func TestAPersonCannotFillTheListWithRequests(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		for i := 0; i < MaxOpenRequests; i++ {
			if _, err := r.store.AskForMore(bg, "ana", WindowDay, usd, ""); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := r.store.AskForMore(bg, "ana", WindowDay, usd, ""); !errors.Is(err, ErrConflict) {
			t.Errorf("request %d = %v, want ErrConflict", MaxOpenRequests+1, err)
		}
		if _, err := r.store.AskForMore(bg, "bob", WindowDay, usd, ""); err != nil {
			t.Errorf("one person's limit stopped another: %v", err)
		}
		mine, _ := r.store.MyRequests(bg, Payer{Subject: "ana"})
		if len(mine) != MaxOpenRequests {
			t.Errorf("ana sees %d requests", len(mine))
		}
	})
}

func TestRequestsAtTheBoundaryNeverJointlyExceedACap(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		// Room for exactly 5 of the 10 requests of $2, from many people against one server cap.
		setBudget(t, r, ScopeServer, "", WindowDay, 10)
		var admitted atomic.Int32
		var wg sync.WaitGroup
		errs := make(chan error, 10)
		for i := 0; i < 10; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				h, ref, err := r.store.Reserve(bg, fmt.Sprintf("person-%d", i), 2*usd, 0)
				if err != nil {
					errs <- err
					return
				}
				if len(ref) == 0 && h.ID != 0 {
					admitted.Add(1)
				}
			}(i)
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Errorf("a concurrent reserve failed: %v", err)
		}
		if n := admitted.Load(); n != 5 {
			t.Errorf("%d of 10 requests of $2 were admitted against a $10 cap, want exactly 5", n)
		}
	})
}

func TestOnePersonsMachinesShareOneCapUnderConcurrency(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		setBudget(t, r, ScopePerson, "ana", WindowDay, 6)
		var admitted atomic.Int32
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if h, ref, err := r.store.Reserve(bg, "ana", 2*usd, 0); err == nil && len(ref) == 0 && h.ID != 0 {
					admitted.Add(1)
				}
			}()
		}
		wg.Wait()
		if n := admitted.Load(); n != 3 {
			t.Errorf("%d of 8 concurrent requests of $2 were admitted against ana's $6 cap, want 3", n)
		}
	})
}

func TestABudgetCanBeSetEditedAndDeletedAndEachChangeIsAudited(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		b := setBudget(t, r, ScopeServer, "", WindowMonth, 100)
		again := setBudget(t, r, ScopeServer, "", WindowMonth, 250)
		if again.ID != b.ID || again.LimitUSD != 250 {
			t.Errorf("editing made a second budget or kept the old limit: %+v then %+v", b, again)
		}
		if n := count(t, r, "gateway_budgets"); n != 1 {
			t.Errorf("%d budgets, want 1", n)
		}
		if err := r.store.DeleteBudget(bg, b.ID, "root"); err != nil {
			t.Fatal(err)
		}
		if err := r.store.DeleteBudget(bg, b.ID, "root"); !errors.Is(err, ErrNotFound) {
			t.Errorf("deleting twice = %v", err)
		}
		if h, ref := reserve(t, r, "ana", 1000*usd); h.ID == 0 {
			t.Errorf("a deleted cap still refused: %+v", ref)
		}
		var actions []string
		for _, e := range events(t, r) {
			actions = append(actions, e.Action+"/"+e.Outcome)
		}
		for _, want := range []string{"gateway.budget.set/ok", "gateway.budget.delete/ok"} {
			found := false
			for _, a := range actions {
				found = found || a == want
			}
			if !found {
				t.Errorf("no %s event in %v", want, actions)
			}
		}
	})
}

func TestABudgetThatIsNotAcceptableIsRefusedWithAReason(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		for name, c := range map[string]struct {
			scope, subject string
			w              Window
			limit          Money
		}{
			"a bad scope":           {"team", "", WindowDay, usd},
			"a bad window":          {ScopeServer, "", "year", usd},
			"a person with no name": {ScopePerson, "", WindowDay, usd},
			"a named server cap":    {ScopeServer, "ana", WindowDay, usd},
			"a named default":       {ScopeDefault, "ana", WindowDay, usd},
			"a negative limit":      {ScopeServer, "", WindowDay, -1},
			"too large":             {ScopeServer, "", WindowDay, MaxMoney + 1},
			"padded name":           {ScopePerson, " ana", WindowDay, usd},
		} {
			if _, err := r.store.SetBudget(bg, c.scope, c.subject, c.w, c.limit, "root"); !errors.Is(err, ErrInvalid) {
				t.Errorf("%s: %v, want ErrInvalid", name, err)
			}
		}
		if n := count(t, r, "gateway_budgets"); n != 0 {
			t.Errorf("%d budgets from refused calls", n)
		}
	})
}

func TestAZeroLimitBlocksEveryRequestThatCostsAnything(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		setBudget(t, r, ScopePerson, "ana", WindowDay, 0)
		if _, ref := reserve(t, r, "ana", 1); len(ref) != 1 || ref[0].Limit != 0 {
			t.Errorf("a $0 cap admitted a request: %+v", ref)
		}
		if h, ref := reserve(t, r, "ana", 0); h.ID == 0 {
			t.Errorf("a request that costs nothing (a free local model) was refused by a $0 cap: %+v", ref)
		}
	})
}

func TestBudgetsShowWhatIsSpentRaisedAndHeldAndWhenTheWindowResets(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		setBudget(t, r, ScopePerson, "ana", WindowDay, 10)
		h, _ := reserve(t, r, "ana", 3*usd)
		settle(t, r, h, "ana", 2*usd)
		reserve(t, r, "ana", 1*usd)
		raise(t, r, ScopePerson, "ana", WindowDay, 4*usd, time.Hour)
		bs, err := r.store.Budgets(bg)
		if err != nil || len(bs) != 1 {
			t.Fatalf("budgets = %+v %v", bs, err)
		}
		b := bs[0]
		_, end, _ := WindowDay.Bounds(time.Now())
		if b.LimitUSD != 10 || b.RaisedUSD != 4 || b.SpentUSD != 2 || b.HeldUSD != 1 || !b.ResetsAt.Equal(end) {
			t.Errorf("budget view = %+v", b)
		}
	})
}

func TestTheLedgerKeepsMetadataOnlyAndTheReportSumsIt(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		for _, c := range []struct {
			who, model string
			cost       Money
			outcome    string
		}{{"ana", "openai:gpt-4o", 3 * usd, OutcomeOK}, {"ana", "openai:gpt-4o", 1 * usd, OutcomeEstimated}, {"bob", "groq:llama", 2 * usd, OutcomeOK}} {
			err := r.store.Settle(bg, Hold{}, Call{Subject: c.who, Provider: "p", Model: c.model, Usage: Usage{Input: 100, Output: 50}, Cost: c.cost, PriceSource: SourceCatalog, Outcome: c.outcome})
			if err != nil {
				t.Fatal(err)
			}
		}
		rep, err := r.store.UsageReport(bg, time.Now().Add(-time.Hour), time.Now().Add(time.Hour), "")
		if err != nil {
			t.Fatal(err)
		}
		if rep.TotalUSD != 6 || rep.Calls != 3 || rep.Estimated != 1 {
			t.Errorf("totals = %+v", rep)
		}
		if len(rep.People) != 2 || rep.People[0].Key != "ana" || rep.People[0].CostUSD != 4 || rep.People[0].Calls != 2 || rep.People[0].InputTokens != 200 {
			t.Errorf("by person = %+v", rep.People)
		}
		if len(rep.Models) != 2 || rep.Models[0].Key != "openai:gpt-4o" {
			t.Errorf("by model = %+v", rep.Models)
		}
		if len(rep.Days) != 1 || rep.Days[0].CostUSD != 6 || rep.Days[0].Key != time.Now().UTC().Format("2006-01-02") {
			t.Errorf("by day = %+v", rep.Days)
		}
		own, _ := r.store.UsageReport(bg, time.Now().Add(-time.Hour), time.Now().Add(time.Hour), "bob")
		if own.TotalUSD != 2 || len(own.People) != 1 {
			t.Errorf("bob's report = %+v", own)
		}
		// No prompt or answer is stored: the ledger table has no column that could hold one.
		cols, _ := r.db.WithContext(bg).Migrator().ColumnTypes("gateway_ledger")
		for _, c := range cols {
			switch c.Name() {
			case "prompt", "content", "messages", "response", "body":
				t.Errorf("the ledger has a %q column", c.Name())
			}
		}
	})
}

func TestAReportOutsideTheBoundsIsRefused(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		now := time.Now()
		if _, err := r.store.UsageReport(bg, now, now, ""); !errors.Is(err, ErrInvalid) {
			t.Errorf("an empty period = %v", err)
		}
		if _, err := r.store.UsageReport(bg, now.AddDate(-3, 0, 0), now, ""); !errors.Is(err, ErrInvalid) {
			t.Errorf("a three-year period = %v", err)
		}
	})
}

func TestAnEmptyLedgerReportsZeroAndNoLines(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		rep, err := r.store.UsageReport(bg, time.Now().Add(-time.Hour), time.Now(), "")
		if err != nil || rep.TotalUSD != 0 || rep.Calls != 0 || len(rep.People) != 0 || len(rep.Days) != 0 {
			t.Errorf("an empty ledger = %+v %v", rep, err)
		}
	})
}

func TestSpendBeforeTheWindowStartedDoesNotCount(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		setBudget(t, r, ScopePerson, "ana", WindowHour, 5)
		h, _ := reserve(t, r, "ana", 5*usd)
		settle(t, r, h, "ana", 5*usd)
		if _, ref := reserve(t, r, "ana", 1*usd); len(ref) != 1 {
			t.Fatal("setup: the hour should be spent")
		}
		// Move that spend to just before this hour began: it must stop counting.
		start, _, _ := WindowHour.Bounds(time.Now())
		r.db.WithContext(bg).Table("gateway_ledger").Where("1 = 1").Update("created_at", start.Add(-time.Second))
		if h, ref := reserve(t, r, "ana", 5*usd); h.ID == 0 {
			t.Errorf("last hour's spend counted against this hour: %+v", ref)
		}
	})
}

func TestTheStoreRefusesAnUnnamedPersonAndANegativeAmount(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		if _, _, err := r.store.Reserve(bg, "", usd, 0); !errors.Is(err, ErrInvalid) {
			t.Errorf("no subject = %v", err)
		}
		if _, _, err := r.store.Reserve(bg, "ana", -1, 0); !errors.Is(err, ErrInvalid) {
			t.Errorf("a negative estimate = %v", err)
		}
		if err := r.store.Settle(bg, Hold{}, Call{Subject: "ana", Cost: -1}); err == nil {
			t.Error("a negative cost was written to the ledger")
		}
	})
}

func TestAnotherPersonsLapsedHoldDoesNotCountAgainstTheServerCap(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		setBudget(t, r, ScopeServer, "", WindowDay, 10)
		stale, _, err := r.store.Reserve(bg, "crashed", 9*usd, time.Millisecond)
		if err != nil || stale.ID == 0 {
			t.Fatalf("reserve = %+v %v", stale, err)
		}
		time.Sleep(20 * time.Millisecond)
		// Only the crashed person's own next request clears their hold, so this one meets it still in the table.
		if h, ref := reserve(t, r, "ana", 9*usd); h.ID == 0 {
			t.Errorf("a lapsed hold of someone else filled the server cap: %+v", ref)
		}
	})
}

func TestADefaultBudgetShowsTheMostOnePersonHasUsedAndNotTheServersTotal(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		setBudget(t, r, ScopeDefault, "", WindowDay, 10)
		setBudget(t, r, ScopeServer, "", WindowDay, 100)
		// carol's spend is the largest of the three, and is moved out of the window below, so counting it would
		// raise the figure the default budget shows.
		for who, cost := range map[string]Money{"ana": 3 * usd, "bob": 5 * usd, "carol": 9 * usd} {
			h, _ := reserve(t, r, who, cost)
			settle(t, r, h, who, cost)
		}
		reserve(t, r, "ana", 2*usd) // a hold that is the most any one person holds
		reserve(t, r, "bob", 1*usd)
		// Spend before the window began is not counted.
		start, _, _ := WindowDay.Bounds(time.Now())
		if err := r.db.WithContext(bg).Table("gateway_ledger").Where("subject = ?", "carol").Update("created_at", start.Add(-time.Second)).Error; err != nil {
			t.Fatal(err)
		}
		bs, err := r.store.Budgets(bg)
		if err != nil || len(bs) != 2 {
			t.Fatalf("budgets = %+v %v", bs, err)
		}
		byScope := map[string]Budget{}
		for _, b := range bs {
			byScope[b.Scope] = b
		}
		def, server := byScope[ScopeDefault], byScope[ScopeServer]
		if def.SpentUSD != 5 || def.HeldUSD != 2 {
			t.Errorf("default budget = spent %v held %v, want the most one person used (bob's $5) and held (ana's $2), and not the $8 everyone spent", def.SpentUSD, def.HeldUSD)
		}
		if server.SpentUSD != 8 || server.HeldUSD != 3 {
			t.Errorf("server budget = spent %v held %v, want everyone's $8 and $3", server.SpentUSD, server.HeldUSD)
		}
	})
}

func TestADefaultBudgetOfAQuietPeriodShowsZeroNotAnError(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		setBudget(t, r, ScopeDefault, "", WindowDay, 10)
		bs, err := r.store.Budgets(bg)
		if err != nil || len(bs) != 1 || bs[0].SpentUSD != 0 || bs[0].HeldUSD != 0 {
			t.Errorf("budgets = %+v %v, want one with nothing spent", bs, err)
		}
	})
}

func TestTheByDayReportAddsUpToTheTotalsWhateverTheNumberOfCalls(t *testing.T) {
	if testing.Short() {
		t.Skip("writes a ledger of more than 200000 rows")
	}
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		// More rows than the cap this report once had, over three days, so a cap on the day sums cannot
		// hide behind a small ledger. Each row costs one millionth of a dollar.
		const rows = 200_010
		now := time.Now().UTC()
		batch := make([]ledgerRow, 0, 5000)
		flush := func() {
			if len(batch) == 0 {
				return
			}
			if err := r.db.WithContext(bg).Create(&batch).Error; err != nil {
				t.Fatal(err)
			}
			batch = batch[:0]
		}
		for i := 0; i < rows; i++ {
			batch = append(batch, ledgerRow{CreatedAt: now.Add(-time.Duration(i%3) * 24 * time.Hour).Add(-time.Duration(i%1000) * time.Millisecond), Subject: "ana", Provider: "p", Model: "m", InputTokens: 1, OutputTokens: 1, CostMicro: 1, PriceSource: SourceCatalog, Outcome: OutcomeOK})
			if len(batch) == cap(batch) {
				flush()
			}
		}
		flush()
		rep, err := r.store.UsageReport(bg, now.Add(-5*24*time.Hour), now.Add(time.Hour), "")
		if err != nil {
			t.Fatal(err)
		}
		var calls int64
		var cost float64
		for _, d := range rep.Days {
			calls += d.Calls
			cost += d.CostUSD
		}
		if rep.Calls != rows || calls != rows || len(rep.Days) != 3 {
			t.Errorf("calls: total %d, days add up to %d over %d days, want all %d over 3: the breakdown dropped rows", rep.Calls, calls, len(rep.Days), rows)
		}
		if want := float64(rows) / 1e6; cost < want-1e-9 || cost > want+1e-9 {
			t.Errorf("cost: days add up to %v, want %v", cost, want)
		}
	})
}
