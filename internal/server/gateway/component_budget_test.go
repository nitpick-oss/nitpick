package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
)

func TestEveryBudgetRouteRefusesAnonymousAndNonAdminCallersAndChangesNothing(t *testing.T) {
	eachSite(t, func(t *databasetest.Sub, s *site) {
		b := setBudget(t, s.rig, ScopeServer, "", WindowDay, 10)
		rq, _ := s.rig.store.AskForMore(bg, "ana", WindowDay, usd, "")
		rs, _ := s.rig.store.CreateRaise(bg, NewRaise{Scope: ScopeServer, Window: WindowDay, Add: usd, ExpiresAt: time.Now().Add(time.Hour)}, "root")
		routes := []struct{ method, path string }{
			{"GET", base + "/budgets"}, {"PUT", base + "/budgets"}, {"DELETE", fmt.Sprintf("%s/budgets/%d", base, b.ID)},
			{"GET", base + "/raises"}, {"POST", base + "/raises"}, {"DELETE", fmt.Sprintf("%s/raises/%d", base, rs.ID)},
			{"GET", base + "/requests"}, {"POST", fmt.Sprintf("%s/requests/%d/approve", base, rq.ID)}, {"POST", fmt.Sprintf("%s/requests/%d/deny", base, rq.ID)},
			{"GET", base + "/usage"},
		}
		staff := s.browser().signIn("ana", "staff")
		for _, rt := range routes {
			req, _ := http.NewRequest(rt.method, s.ts.URL+rt.path, strings.NewReader(`{}`))
			resp, err := s.anon.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized {
				t.Errorf("anonymous %s %s = %d, want 401", rt.method, rt.path, resp.StatusCode)
			}
			if code, _, _ := staff.do(rt.method, rt.path, `{}`, true); code != http.StatusForbidden {
				t.Errorf("a non-admin %s %s = %d, want 403", rt.method, rt.path, code)
			}
		}
		if n := count(t, s.rig, "gateway_budgets"); n != 1 {
			t.Errorf("%d budgets after refused calls, want the 1 seeded", n)
		}
		if got, _ := s.rig.store.Requests(bg, StatusPending); len(got) != 1 {
			t.Errorf("a refused call decided a request: %+v", got)
		}
		if got, _ := s.rig.store.Raises(bg, false); len(got) != 1 {
			t.Errorf("a refused call changed the raises: %+v", got)
		}
	})
}

func TestAnAdministratorSetsACapRaisesItAndAnswersARequestOverHTTP(t *testing.T) {
	eachSite(t, func(t *databasetest.Sub, s *site) {
		root := s.admin()
		code, body := root.send("PUT", base+"/budgets", map[string]any{"scope": "person", "subject": "ana", "window": "day", "limit_usd": 5.5})
		var b Budget
		if code != 200 || json.Unmarshal([]byte(body), &b) != nil || b.LimitUSD != 5.5 || b.Window != WindowDay || b.Subject != "ana" {
			t.Fatalf("set budget = %d %s", code, body)
		}
		code, body = root.send("PUT", base+"/budgets", map[string]any{"scope": "person", "subject": "ana", "window": "day", "limit_usd": 0})
		if code != 200 || !strings.Contains(body, `"limit_usd":0`) {
			t.Errorf("a zero limit is a real limit: %d %s", code, body)
		}
		code, body = root.send("GET", base+"/budgets", nil)
		if code != 200 || !strings.Contains(body, `"windows":["hour","day","week","month"]`) || !strings.Contains(body, `"resets_at"`) {
			t.Errorf("list budgets = %d %s", code, body)
		}

		code, body = root.send("POST", base+"/raises", map[string]any{"scope": "person", "subject": "ana", "window": "day", "add_usd": 3, "expires_at": time.Now().Add(2 * time.Hour).Format(time.RFC3339), "reason": "launch"})
		var r Raise
		if code != http.StatusCreated || json.Unmarshal([]byte(body), &r) != nil || r.AddUSD != 3 || !r.Active || r.GrantedBy != "fake:root" {
			t.Fatalf("create raise = %d %s", code, body)
		}

		rq, _ := s.rig.store.AskForMore(bg, "ana", WindowDay, 20*usd, "more please")
		code, body = root.send("GET", base+"/requests?status=pending", nil)
		if code != 200 || !strings.Contains(body, `"more please"`) {
			t.Errorf("list requests = %d %s", code, body)
		}
		code, body = root.send("POST", fmt.Sprintf("%s/requests/%d/approve", base, rq.ID), map[string]any{"add_usd": 4, "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339), "note": "fine"})
		if code != 200 || !strings.Contains(body, `"status":"approved"`) {
			t.Fatalf("approve = %d %s", code, body)
		}
		if code, body = root.send("POST", fmt.Sprintf("%s/requests/%d/deny", base, rq.ID), map[string]any{}); code != http.StatusConflict {
			t.Errorf("denying an approved request = %d %s, want 409", code, body)
		}
		if h, ref := reserve(t, s.rig, "ana", 7*usd); h.ID == 0 {
			t.Errorf("$0 + $3 raise + $4 approved should admit $7: %+v", ref)
		}

		code, body = root.send("DELETE", fmt.Sprintf("%s/raises/%d", base, r.ID), nil)
		if code != http.StatusNoContent {
			t.Errorf("revoke = %d %s", code, body)
		}
		code, body = root.send("GET", base+"/raises", nil)
		if code != 200 || strings.Contains(body, `"reason":"launch"`) {
			t.Errorf("a revoked raise is still listed as in force: %d %s", code, body)
		}
		code, body = root.send("GET", base+"/raises?all=1", nil)
		if code != 200 || !strings.Contains(body, `"reason":"launch"`) || !strings.Contains(body, `"active":false`) {
			t.Errorf("all=1 should list the revoked raise as inactive: %d %s", code, body)
		}
		code, body = root.send("DELETE", fmt.Sprintf("%s/budgets/%d", base, b.ID), nil)
		if code != http.StatusNoContent {
			t.Errorf("delete budget = %d %s", code, body)
		}
	})
}

func TestBadBudgetInputIsRefusedWithAReasonAndAnUnknownIdIsNotFound(t *testing.T) {
	eachSite(t, func(t *databasetest.Sub, s *site) {
		root := s.admin()
		for name, c := range map[string]struct {
			method, path string
			body         any
		}{
			"no limit":        {"PUT", "/budgets", map[string]any{"scope": "server", "window": "day"}},
			"a negative":      {"PUT", "/budgets", map[string]any{"scope": "server", "window": "day", "limit_usd": -1}},
			"a bad window":    {"PUT", "/budgets", map[string]any{"scope": "server", "window": "year", "limit_usd": 1}},
			"a bad scope":     {"PUT", "/budgets", map[string]any{"scope": "team", "window": "day", "limit_usd": 1}},
			"an extra field":  {"PUT", "/budgets", map[string]any{"scope": "server", "window": "day", "limit_usd": 1, "owner": "x"}},
			"raise no end":    {"POST", "/raises", map[string]any{"scope": "server", "window": "day", "add_usd": 1}},
			"raise a default": {"POST", "/raises", map[string]any{"scope": "default", "window": "day", "add_usd": 1, "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339)}},
			"a huge raise":    {"POST", "/raises", map[string]any{"scope": "server", "window": "day", "add_usd": 1e12, "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339)}},
			"bad status":      {"GET", "/requests?status=lost", nil},
			"bad days":        {"GET", "/usage?days=0", nil},
			"too many days":   {"GET", "/usage?days=9999", nil},
		} {
			code, out := root.send(c.method, base+c.path, c.body)
			var e struct {
				Error string `json:"error"`
			}
			if code != http.StatusBadRequest || json.Unmarshal([]byte(out), &e) != nil || e.Error == "" {
				t.Errorf("%s: %d %s, want 400 with a reason", name, code, out)
			}
		}
		for _, c := range []struct{ method, path string }{
			{"DELETE", "/budgets/9999"}, {"DELETE", "/raises/9999"}, {"POST", "/requests/9999/approve"}, {"POST", "/requests/9999/deny"},
			{"DELETE", "/budgets/abc"}, {"DELETE", "/raises/0"}, {"POST", "/requests/abc/deny"},
		} {
			body := map[string]any{"add_usd": 1, "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339)}
			if strings.HasSuffix(c.path, "/deny") {
				body = map[string]any{}
			}
			code, out := root.send(c.method, base+c.path, body)
			if code != http.StatusNotFound {
				t.Errorf("%s %s = %d %s, want 404", c.method, c.path, code, out)
			}
		}
	})
}

func TestDenyingARequestOverHTTPLeavesItDeniedWithNoRaise(t *testing.T) {
	eachSite(t, func(t *databasetest.Sub, s *site) {
		root := s.admin()
		rq, _ := s.rig.store.AskForMore(bg, "ana", WindowDay, 9*usd, "")
		code, body := root.send("POST", fmt.Sprintf("%s/requests/%d/deny", base, rq.ID), map[string]any{"note": "not now"})
		if code != 200 || !strings.Contains(body, `"status":"denied"`) || !strings.Contains(body, `"decision_note":"not now"`) {
			t.Fatalf("deny = %d %s", code, body)
		}
		if n := count(t, s.rig, "gateway_raises"); n != 0 {
			t.Errorf("denying a request wrote %d raises", n)
		}
	})
}

func TestTheAmountAndPeriodGuardsInTheHandlersSayWhatIsWrong(t *testing.T) {
	eachSite(t, func(t *databasetest.Sub, s *site) {
		root := s.admin()
		soon := time.Now().Add(time.Hour).Format(time.RFC3339)
		for name, c := range map[string]struct {
			method, path string
			body         any
			want         string
		}{
			"a raise of $1e12":     {"POST", "/raises", map[string]any{"scope": "server", "window": "day", "add_usd": 1e12, "expires_at": soon}, "is a mistake"},
			"a budget of $1e12":    {"PUT", "/budgets", map[string]any{"scope": "server", "window": "day", "limit_usd": 1e12}, "is a mistake"},
			"an approval of $1e12": {"POST", "/requests/1/approve", map[string]any{"add_usd": 1e12, "expires_at": soon}, "is a mistake"},
			"days of 9999":         {"GET", "/usage?days=9999", nil, "days must be from 1 to 366"},
			"days of nothing":      {"GET", "/usage?days=x", nil, "days must be from 1 to 366"},
			"a status of nonsense": {"GET", "/requests?status=lost", nil, "pending, approved or denied"},
			"a budget with no sum": {"PUT", "/budgets", map[string]any{"scope": "server", "window": "day"}, "needs a limit_usd"},
		} {
			code, out := root.send(c.method, base+c.path, c.body)
			if code != http.StatusBadRequest || !strings.Contains(out, c.want) {
				t.Errorf("%s: %d %s, want 400 saying %q", name, code, out, c.want)
			}
		}
	})
}

func TestUsageOverHTTPReportsTheLedgerAndAnEmptyOneIsAllZeroes(t *testing.T) {
	eachSite(t, func(t *databasetest.Sub, s *site) {
		root := s.admin()
		code, body := root.send("GET", base+"/usage", nil)
		var empty Report
		if code != 200 || json.Unmarshal([]byte(body), &empty) != nil || empty.Calls != 0 || empty.TotalUSD != 0 || len(empty.People) != 0 {
			t.Fatalf("an empty ledger = %d %s", code, body)
		}
		if !strings.Contains(body, `"by_person":[]`) || !strings.Contains(body, `"by_day":[]`) {
			t.Errorf("empty lists must be [] and not null: %s", body)
		}
		settle(t, s.rig, Hold{}, "ana", 2*usd)
		code, body = root.send("GET", base+"/usage?days=7&subject=ana", nil)
		var rep Report
		if code != 200 || json.Unmarshal([]byte(body), &rep) != nil || rep.TotalUSD != 2 || len(rep.People) != 1 || rep.People[0].Key != "ana" {
			t.Errorf("usage = %d %s", code, body)
		}
	})
}
