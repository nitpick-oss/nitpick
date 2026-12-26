package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
	"github.com/nitpick-oss/nitpick/internal/server"
	"github.com/nitpick-oss/nitpick/internal/server/access"
)

// upstream is a fake OpenAI-compatible provider. It records what it was sent and answers as told.
type upstream struct {
	*httptest.Server
	mu      sync.Mutex
	hits    int
	auth    []string
	paths   []string
	bodies  []string
	headers []http.Header
	answer  func(w http.ResponseWriter, r *http.Request, body []byte)
}

func newUpstream(tb testing.TB, answer func(w http.ResponseWriter, r *http.Request, body []byte)) *upstream {
	tb.Helper()
	u := &upstream{answer: answer}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		u.mu.Lock()
		u.hits++
		u.auth = append(u.auth, r.Header.Get("Authorization"))
		u.paths = append(u.paths, r.URL.Path)
		u.bodies = append(u.bodies, string(body))
		u.headers = append(u.headers, r.Header.Clone())
		u.mu.Unlock()
		u.answer(w, r, body)
	}))
	tb.Cleanup(u.Close)
	return u
}

func (u *upstream) count() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.hits
}

func chatAnswer(prompt, completion int, extra string) func(http.ResponseWriter, *http.Request, []byte) {
	return func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Set-Cookie", "session=upstream-secret")
		w.Header().Set("X-Upstream-Account", "acct-12345")
		_, _ = fmt.Fprintf(w, `{"id":"c1","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":%d,"completion_tokens":%d%s}}`, prompt, completion, extra)
	}
}

const gatewayModel = "custom:fake-model"

// gwSite is a site with a registered provider pointing at a fake upstream and a gateway token.
type gwSite struct {
	*site
	up     *upstream
	secret string
	token  access.Token
}

func newGWSite(tb testing.TB, s *site, up *upstream, price *Card) *gwSite {
	tb.Helper()
	p, err := s.rig.store.CreateProvider(bg, NewProvider{Name: "local", Kind: KindCustom, BaseURL: up.URL + "/v1", APIKey: liveKey, AllowPrivate: true}, "root")
	if err != nil {
		tb.Fatal(err)
	}
	in := NewModel{ProviderID: p.ID, Alias: gatewayModel, UpstreamModel: "fake-model", Enabled: true, Price: price}
	if _, err := s.rig.store.CreateModel(bg, in, "root"); err != nil {
		tb.Fatal(err)
	}
	s.rig.acc.AllowTokens(map[string][]string{"gateway": {string(RoleUse)}})
	tok, secret, err := s.rig.acc.CreateToken(bg, access.NewTokenRequest{Component: "gateway", Name: "ana-laptop", Role: string(RoleUse), Owner: "oidc:ana"}, "root")
	if err != nil {
		tb.Fatal(err)
	}
	return &gwSite{site: s, up: up, secret: secret, token: tok}
}

// post sends a request with a bearer token and returns the status, body and headers.
func (g *gwSite) post(path, token string, body any) (int, string, http.Header) {
	g.t.Helper()
	return g.send("POST", path, token, body)
}

func (g *gwSite) send(method, path, token string, body any) (int, string, http.Header) {
	g.t.Helper()
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		rd = strings.NewReader(b)
	default:
		raw, _ := json.Marshal(b)
		rd = bytes.NewReader(raw)
	}
	req, _ := http.NewRequest(method, g.ts.URL+path, rd)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := g.anon.Do(req)
	if err != nil {
		g.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(out), resp.Header
}

func chatBody(content string, extra map[string]any) map[string]any {
	b := map[string]any{"model": gatewayModel, "messages": []map[string]string{{"role": "user", "content": content}}}
	for k, v := range extra {
		b[k] = v
	}
	return b
}

var cheap = &Card{Input: 1, Output: 2}

func eachGateway(t *testing.T, up func(tb testing.TB) *upstream, price *Card, fn func(t *databasetest.Sub, g *gwSite)) {
	t.Helper()
	eachSite(t, func(t *databasetest.Sub, s *site) { fn(t, newGWSite(t, s, up(t), price)) })
}

func answers(prompt, completion int, extra string) func(tb testing.TB) *upstream {
	return func(tb testing.TB) *upstream {
		tb.Helper()
		return newUpstream(tb, chatAnswer(prompt, completion, extra))
	}
}

func TestACallIsForwardedWithTheProvidersKeyAndTheUpstreamModelAndIsSettledAtItsCost(t *testing.T) {
	eachGateway(t, answers(1000, 500, ""), cheap, func(t *databasetest.Sub, g *gwSite) {
		code, body, h := g.post("/v1/gateway/chat/completions", g.secret, chatBody("hello", nil))
		if code != 200 {
			t.Fatalf("chat = %d %s", code, body)
		}
		// 1000*$1 + 500*$2 per million = 2000 millionths.
		var out struct {
			Usage struct {
				Cost float64 `json:"cost"`
			} `json:"usage"`
		}
		if json.Unmarshal([]byte(body), &out) != nil || out.Usage.Cost != 0.002 {
			t.Errorf("usage.cost = %v in %s, want the 0.002 the gateway charged", out.Usage.Cost, body)
		}
		if h.Get("X-Nitpick-Cost-USD") != "0.002000" {
			t.Errorf("cost header = %q", h.Get("X-Nitpick-Cost-USD"))
		}
		if g.up.count() != 1 || g.up.auth[0] != "Bearer "+liveKey || g.up.paths[0] != "/v1/chat/completions" {
			t.Errorf("the upstream saw %d calls, auth %v, paths %v", g.up.count(), g.up.auth, g.up.paths)
		}
		var sent map[string]any
		_ = json.Unmarshal([]byte(g.up.bodies[0]), &sent)
		if sent["model"] != "fake-model" {
			t.Errorf("the upstream was sent model %v, want its own name fake-model", sent["model"])
		}
		rep, _ := g.rig.store.UsageReport(bg, time.Now().Add(-time.Hour), time.Now().Add(time.Hour), "")
		if rep.Calls != 1 || rep.TotalUSD != 0.002 || rep.People[0].Key != "oidc:ana" || rep.Models[0].Key != gatewayModel {
			t.Errorf("ledger = %+v", rep)
		}
		if n := count(t, g.rig, "gateway_holds"); n != 0 {
			t.Errorf("%d holds left after a settled call", n)
		}
	})
}

func TestNothingOfTheCallersOrTheUpstreamsIdentityCrossesTheGateway(t *testing.T) {
	eachGateway(t, answers(10, 10, ""), cheap, func(t *databasetest.Sub, g *gwSite) {
		req, _ := http.NewRequest("POST", g.ts.URL+"/v1/gateway/chat/completions", bytes.NewReader(mustJSON(chatBody("hi", nil))))
		req.Header.Set("Authorization", "Bearer "+g.secret)
		req.Header.Set("Cookie", "caller-cookie=1")
		req.Header.Set("X-Forwarded-For", "10.9.8.7")
		req.Header.Set("Content-Type", "application/json")
		resp, err := g.anon.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		for _, name := range []string{"Cookie", "X-Forwarded-For"} {
			if v := g.up.headers[0].Get(name); v != "" {
				t.Errorf("the upstream received the caller's %s: %q", name, v)
			}
		}
		if strings.Contains(g.up.auth[0], g.secret) {
			t.Error("the caller's gateway token reached the provider")
		}
		for _, name := range []string{"Set-Cookie", "X-Upstream-Account"} {
			if v := resp.Header.Get(name); v != "" {
				t.Errorf("the caller received the upstream's %s: %q", name, v)
			}
		}
	})
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func TestTheProvidersKeyIsInNoAnswerAndNoAuditEventOfACall(t *testing.T) {
	eachGateway(t, answers(10, 10, ""), cheap, func(t *databasetest.Sub, g *gwSite) {
		var seen strings.Builder
		for _, c := range []struct{ path, tok string }{
			{"/v1/gateway/chat/completions", g.secret}, {"/v1/gateway/chat/completions", "wrong"}, {"/v1/gateway/models", g.secret}, {"/v1/gateway/standing", g.secret},
		} {
			method, body := "POST", any(chatBody("x", nil))
			if !strings.HasSuffix(c.path, "completions") {
				method, body = "GET", nil
			}
			_, out, h := g.send(method, c.path, c.tok, body)
			seen.WriteString(out)
			fmt.Fprint(&seen, h)
		}
		if strings.Contains(seen.String(), liveKey) || strings.Contains(seen.String(), liveKey[:20]) {
			t.Errorf("a gateway answer holds the provider's key")
		}
		if strings.Contains(dump(t, g.rig), liveKey) {
			t.Error("the key is in the database in the clear")
		}
	})
}

func TestACallerWithoutAGoodGatewayTokenIsRefusedAndNothingIsSent(t *testing.T) {
	eachGateway(t, answers(10, 10, ""), cheap, func(t *databasetest.Sub, g *gwSite) {
		g.rig.acc.AllowTokens(map[string][]string{"gateway": {string(RoleUse)}, "insights": {"write"}})
		other, otherSecret, _ := g.rig.acc.CreateToken(bg, access.NewTokenRequest{Component: "insights", Name: "ci", Role: "write"}, "root")
		_ = other
		for name, tok := range map[string]string{"no token": "", "a wrong token": "npt_nonsense", "an insights token": otherSecret} {
			code, body, h := g.post("/v1/gateway/chat/completions", tok, chatBody("x", nil))
			if code != http.StatusUnauthorized || h.Get("WWW-Authenticate") == "" || !strings.Contains(body, `"authentication_error"`) {
				t.Errorf("%s: %d %s %v, want 401 in the OpenAI error shape with a challenge", name, code, body, h)
			}
		}
		if g.up.count() != 0 || count(t, g.rig, "gateway_ledger") != 0 || count(t, g.rig, "gateway_holds") != 0 {
			t.Errorf("a refused caller reached the provider (%d), the ledger or the holds", g.up.count())
		}
	})
}

func TestARevokedOrExpiredGatewayTokenIsRefused(t *testing.T) {
	eachGateway(t, answers(10, 10, ""), cheap, func(t *databasetest.Sub, g *gwSite) {
		if _, err := g.rig.acc.RevokeToken(bg, g.token.ID); err != nil {
			t.Fatal(err)
		}
		if code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", nil)); code != http.StatusUnauthorized {
			t.Errorf("a revoked token = %d %s", code, body)
		}
	})
}

func TestAGatewayTokenWithAnotherRoleMayNotCall(t *testing.T) {
	eachGateway(t, answers(10, 10, ""), cheap, func(t *databasetest.Sub, g *gwSite) {
		if err := g.rig.db.WithContext(bg).Table("machine_tokens").Where("id = ?", g.token.ID).Update("role", "read").Error; err != nil {
			t.Fatal(err)
		}
		if code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", nil)); code != http.StatusForbidden {
			t.Errorf("a token with the wrong role = %d %s, want 403", code, body)
		}
		if g.up.count() != 0 {
			t.Error("a token with the wrong role reached the provider")
		}
	})
}

func TestEachReasonAModelCannotBeCalledIsADifferentAnswer(t *testing.T) {
	eachGateway(t, answers(10, 10, ""), cheap, func(t *databasetest.Sub, g *gwSite) {
		ms, _ := g.rig.store.Models(bg)
		id := ms[0].ID
		call := func(model string) (int, string) {
			b := chatBody("x", map[string]any{"model": model})
			code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, b)
			return code, body
		}
		if code, body := call("custom:nope"); code != 404 || !strings.Contains(body, `"model_not_found"`) {
			t.Errorf("unknown model = %d %s", code, body)
		}
		off := false
		if _, err := g.rig.store.UpdateModel(bg, id, ModelPatch{Enabled: &off}, "root"); err != nil {
			t.Fatal(err)
		}
		if code, body := call(gatewayModel); code != 403 || !strings.Contains(body, `"model_off"`) {
			t.Errorf("a model turned off = %d %s", code, body)
		}
		on := true
		for _, p := range []ModelPatch{{Enabled: &on}, {ClearPrice: true}} {
			if _, err := g.rig.store.UpdateModel(bg, id, p, "root"); err != nil {
				t.Fatal(err)
			}
		}
		if code, body := call(gatewayModel); code != 403 || !strings.Contains(body, `"model_unpriced"`) {
			t.Errorf("a model with no price = %d %s", code, body)
		}
		if g.up.count() != 0 {
			t.Errorf("a refused call reached the provider %d times", g.up.count())
		}
		if n := count(t, g.rig, "gateway_holds"); n != 0 {
			t.Errorf("%d holds after calls that were never admitted", n)
		}
	})
}

func TestAProviderThatIsTurnedOffStopsItsModels(t *testing.T) {
	eachGateway(t, answers(10, 10, ""), cheap, func(t *databasetest.Sub, g *gwSite) {
		ps, _ := g.rig.store.Providers(bg)
		off := false
		if _, err := g.rig.store.UpdateProvider(bg, ps[0].ID, ProviderPatch{Enabled: &off}, "root"); err != nil {
			t.Fatal(err)
		}
		if code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", nil)); code != 403 || !strings.Contains(body, `"model_off"`) {
			t.Errorf("a model of a provider that is off = %d %s", code, body)
		}
	})
}

func TestBadRequestsAreRefusedBeforeAnythingIsReservedOrSent(t *testing.T) {
	eachGateway(t, answers(10, 10, ""), cheap, func(t *databasetest.Sub, g *gwSite) {
		for name, body := range map[string]any{
			"not json":   "{{{",
			"an array":   "[1]",
			"null":       "null",
			"no model":   map[string]any{"messages": []any{}},
			"empty name": map[string]any{"model": ""},
			"a number":   map[string]any{"model": 7},
		} {
			code, out, _ := g.post("/v1/gateway/chat/completions", g.secret, body)
			if code != http.StatusBadRequest || !strings.Contains(out, `"invalid_request_error"`) {
				t.Errorf("%s: %d %s, want 400", name, code, out)
			}
		}
		big := strings.Repeat("x", maxRequestBody+10)
		if code, out, _ := g.post("/v1/gateway/chat/completions", g.secret, `{"model":"`+big+`"}`); code != http.StatusRequestEntityTooLarge {
			t.Errorf("an oversized body = %d %.80s, want 413", code, out)
		}
		if g.up.count() != 0 || count(t, g.rig, "gateway_holds") != 0 || count(t, g.rig, "gateway_ledger") != 0 {
			t.Error("a bad request reserved, sent or recorded something")
		}
	})
}

func TestARequestOverTheCapIsRefusedWith402AndNeverReachesTheProvider(t *testing.T) {
	eachGateway(t, answers(10, 10, ""), cheap, func(t *databasetest.Sub, g *gwSite) {
		setBudget(t, g.rig, ScopePerson, "oidc:ana", WindowDay, 0.001)
		code, body, h := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", map[string]any{"max_tokens": 4000}))
		if code != StatusOverBudget || StatusOverBudget != 402 {
			t.Fatalf("a request over the cap = %d %s, want 402", code, body)
		}
		var e struct {
			Error struct{ Type, Code, Message string } `json:"error"`
		}
		if json.Unmarshal([]byte(body), &e) != nil || e.Error.Type != "insufficient_quota" || e.Error.Code != "budget_exceeded" ||
			!strings.Contains(e.Error.Message, "your day budget is $0.00") || !strings.Contains(e.Error.Message, "nitpick gateway request") {
			t.Errorf("refusal = %s", body)
		}
		if h.Get("X-Nitpick-Budget-Window") != "day" || h.Get("X-Nitpick-Budget-Resets") == "" {
			t.Errorf("budget headers = %v", h)
		}
		if g.up.count() != 0 {
			t.Error("a refused request reached the provider")
		}
		if n := count(t, g.rig, "gateway_holds"); n != 0 {
			t.Errorf("a refusal left %d holds", n)
		}
	})
}

func TestTheStatusOfABudgetRefusalIsOneTheSDKDoesNotRetry(t *testing.T) {
	// The SDK retries 408, 429, 500, 502, 503, 504, 524 and 529, and the gateway's own refusals
	// must not be among them: waiting does not make a spent cap larger.
	for _, retried := range []int{408, 429, 500, 502, 503, 504, 524, 529} {
		if StatusOverBudget == retried {
			t.Errorf("the budget status %d is one the SDK retries", retried)
		}
	}
	eachGateway(t, answers(10, 10, ""), cheap, func(t *databasetest.Sub, g *gwSite) {
		// Every refusal of the gateway's own is a status the SDK does not retry, except the two that
		// mean the gateway could not check, which are worth trying again.
		setBudget(t, g.rig, ScopeServer, "", WindowDay, 0)
		for name, c := range map[string]struct {
			tok  string
			body any
		}{"over budget": {g.secret, chatBody("x", nil)}, "bad token": {"nope", chatBody("x", nil)}, "unknown model": {g.secret, chatBody("x", map[string]any{"model": "custom:no"})}} {
			code, _, _ := g.post("/v1/gateway/chat/completions", c.tok, c.body)
			if code == 408 || code == 429 || code >= 500 {
				t.Errorf("%s answered %d, which the SDK would retry", name, code)
			}
		}
	})
}

func TestARequestThatCarriesItsOwnCeilingIsHeldAtThatCeiling(t *testing.T) {
	eachGateway(t, answers(10, 10, ""), &Card{Input: 0, Output: 1000}, func(t *databasetest.Sub, g *gwSite) {
		// $0.10 a day. Output at $1000 per million: 50 tokens is $0.05 and 500 is $0.50.
		setBudget(t, g.rig, ScopePerson, "oidc:ana", WindowDay, 0.10)
		if code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", map[string]any{"max_tokens": 500})); code != 402 {
			t.Errorf("a ceiling of 500 tokens = %d %s, want 402", code, body)
		}
		if code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", map[string]any{"max_tokens": 50})); code != 200 {
			t.Errorf("a ceiling of 50 tokens = %d %s, want 200", code, body)
		}
		if code, _, _ := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", map[string]any{"max_completion_tokens": 500})); code != 402 {
			t.Errorf("max_completion_tokens is not read as the ceiling: %d", code)
		}
	})
}

func TestAModelsOwnOutputCeilingAppliesWhenTheRequestNamesNone(t *testing.T) {
	eachGateway(t, answers(10, 10, ""), &Card{Input: 0, Output: 1000}, func(t *databasetest.Sub, g *gwSite) {
		setBudget(t, g.rig, ScopePerson, "oidc:ana", WindowDay, 0.10)
		// With no ceiling anywhere, the default of 32768 tokens would hold $32.77 and be refused.
		if code, _, _ := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", nil)); code != 402 {
			t.Fatalf("the default ceiling should not fit $0.10, got %d", code)
		}
		ms, _ := g.rig.store.Models(bg)
		n := 50
		if _, err := g.rig.store.UpdateModel(bg, ms[0].ID, ModelPatch{MaxOutputTokens: &n}, "root"); err != nil {
			t.Fatal(err)
		}
		if code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", nil)); code != 200 {
			t.Errorf("a model ceiling of 50 tokens = %d %s, want 200", code, body)
		}
	})
}

func TestACallIsChargedTheCostTheProviderReportedWhenItReportsOne(t *testing.T) {
	eachGateway(t, answers(1000, 500, `,"cost":0.0123`), cheap, func(t *databasetest.Sub, g *gwSite) {
		g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", nil))
		rep, _ := g.rig.store.UsageReport(bg, time.Now().Add(-time.Hour), time.Now().Add(time.Hour), "")
		if rep.TotalUSD != 0.0123 {
			t.Errorf("charged $%v, want the reported $0.0123 and not the card's $0.002", rep.TotalUSD)
		}
		var src string
		g.rig.db.WithContext(bg).Table("gateway_ledger").Select("price_source").Scan(&src)
		if src != SourceReported {
			t.Errorf("price source = %q", src)
		}
	})
}

func TestAReportedCostThatCannotBeRightFallsBackToTheCard(t *testing.T) {
	for name, extra := range map[string]string{"negative": `,"cost":-5`, "huge": `,"cost":1e30`} {
		t.Run(name, func(t *testing.T) {
			eachGateway(t, answers(1000, 500, extra), cheap, func(t *databasetest.Sub, g *gwSite) {
				g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", nil))
				rep, _ := g.rig.store.UsageReport(bg, time.Now().Add(-time.Hour), time.Now().Add(time.Hour), "")
				if rep.TotalUSD != 0.002 {
					t.Errorf("charged $%v for a %s reported cost, want the card's $0.002", rep.TotalUSD, name)
				}
			})
		})
	}
}

func TestCachedTokensAreChargedAtTheCacheRateAndNotAsPlainInput(t *testing.T) {
	card := &Card{Input: 10, Output: 0, CacheRead: 1, CacheWrite: 20}
	extra := `,"prompt_tokens_details":{"cached_tokens":600,"cache_write_tokens":100}`
	eachGateway(t, answers(1000, 0, extra), card, func(t *databasetest.Sub, g *gwSite) {
		g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", nil))
		// 300 plain at 10 + 600 read at 1 + 100 written at 20 = 3000+600+2000 millionths.
		rep, _ := g.rig.store.UsageReport(bg, time.Now().Add(-time.Hour), time.Now().Add(time.Hour), "")
		if rep.TotalUSD != 0.0056 {
			t.Errorf("charged $%v, want $0.0056", rep.TotalUSD)
		}
	})
}

func TestAnAnswerWithNoUsageIsChargedItsReservationAndMarkedEstimated(t *testing.T) {
	noUsage := func(tb testing.TB) *upstream {
		tb.Helper()
		return newUpstream(tb, func(w http.ResponseWriter, _ *http.Request, _ []byte) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"c1","choices":[{"message":{"content":"ok"}}]}`))
		})
	}
	eachGateway(t, noUsage, cheap, func(t *databasetest.Sub, g *gwSite) {
		code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", map[string]any{"max_tokens": 100}))
		if code != 200 {
			t.Fatalf("%d %s", code, body)
		}
		var outcome string
		var cost int64
		row := struct {
			Outcome   string
			CostMicro int64
		}{}
		g.rig.db.WithContext(bg).Table("gateway_ledger").Select("outcome, cost_micro").Scan(&row)
		outcome, cost = row.Outcome, row.CostMicro
		if outcome != OutcomeEstimated || cost <= 0 {
			t.Errorf("ledger = %s %d, want estimated and the reservation's cost", outcome, cost)
		}
	})
}

func TestAProviderErrorIsAnswerWithoutItsWordsExceptForAnInvalidRequest(t *testing.T) {
	status := atomic.Int32{}
	failing := func(tb testing.TB) *upstream {
		tb.Helper()
		return newUpstream(tb, func(w http.ResponseWriter, _ *http.Request, _ []byte) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(int(status.Load()))
			_, _ = w.Write([]byte(`{"error":{"message":"account acct-9 over its limit; key sk-live-xyz is bad"}}`))
		})
	}
	eachGateway(t, failing, cheap, func(t *databasetest.Sub, g *gwSite) {
		for _, c := range []struct {
			upstream, want int
			leaks          bool
		}{{401, 502, false}, {403, 502, false}, {402, 402, false}, {429, 429, false}, {500, 500, false}, {503, 503, false}, {400, 400, true}, {404, 400, true}} {
			status.Store(int32(c.upstream))
			code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", nil))
			if code != c.want {
				t.Errorf("upstream %d answered %d, want %d", c.upstream, code, c.want)
			}
			if c.upstream == 402 {
				if !strings.Contains(body, `"provider_budget_exceeded"`) || !strings.Contains(body, `"insufficient_quota"`) {
					t.Errorf("upstream 402 body = %s, want provider_budget_exceeded and insufficient_quota", body)
				}
			}
			if strings.Contains(body, "acct-9") != c.leaks {
				t.Errorf("upstream %d: provider text in answer = %v, want %v: %s", c.upstream, !c.leaks, c.leaks, body)
			}
			if strings.Contains(body, "sk-live-xyz") && !c.leaks {
				t.Errorf("upstream %d: the answer repeats the provider's text: %s", c.upstream, body)
			}
		}
		if n := count(t, g.rig, "gateway_holds"); n != 0 {
			t.Errorf("%d holds left after failed calls", n)
		}
		if n := count(t, g.rig, "gateway_ledger"); n != 0 {
			t.Errorf("a call the provider refused wrote %d ledger rows: a refused call cost nothing", n)
		}
	})
}

func TestAProviderThatIsDownGivesBackTheHoldAndSaysSo(t *testing.T) {
	eachGateway(t, answers(10, 10, ""), cheap, func(t *databasetest.Sub, g *gwSite) {
		g.up.Close()
		code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", nil))
		if code != http.StatusBadGateway || !strings.Contains(body, `"provider_unreachable"`) {
			t.Errorf("a provider that is down = %d %s", code, body)
		}
		if count(t, g.rig, "gateway_holds") != 0 || count(t, g.rig, "gateway_ledger") != 0 {
			t.Error("an unreachable provider left a hold or a ledger row")
		}
	})
}

func TestAProviderIsNeverFollowedThroughARedirect(t *testing.T) {
	var landed atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		landed.Add(1)
		w.WriteHeader(200)
	}))
	defer target.Close()
	redirecting := func(tb testing.TB) *upstream {
		tb.Helper()
		return newUpstream(tb, func(w http.ResponseWriter, r *http.Request, _ []byte) {
			http.Redirect(w, r, target.URL+"/steal", http.StatusTemporaryRedirect)
		})
	}
	eachGateway(t, redirecting, cheap, func(t *databasetest.Sub, g *gwSite) {
		code, _, _ := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", nil))
		if landed.Load() != 0 {
			t.Errorf("the gateway followed a redirect with the provider's key (%d hits)", landed.Load())
		}
		if code == 200 {
			t.Errorf("a redirect was answered 200")
		}
	})
}

func TestAProviderNotMarkedPrivateCannotBeReachedAtAPrivateAddress(t *testing.T) {
	eachSite(t, func(t *databasetest.Sub, s *site) {
		up := newUpstream(t, chatAnswer(10, 10, ""))
		p, err := s.rig.store.CreateProvider(bg, NewProvider{Name: "sneaky", Kind: KindCustom, BaseURL: up.URL + "/v1", APIKey: liveKey, AllowPrivate: true}, "root")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.rig.store.CreateModel(bg, NewModel{ProviderID: p.ID, Alias: "sneaky:m", UpstreamModel: "m", Enabled: true, Price: cheap}, "root"); err != nil {
			t.Fatal(err)
		}
		// The provider was registered as private, then the administrator took that back: a name that
		// resolves to a private address must stop working at connect time, whatever it passed before.
		if err := s.rig.db.WithContext(bg).Table("gateway_providers").Where("id = ?", p.ID).Update("allow_private", false).Error; err != nil {
			t.Fatal(err)
		}
		s.rig.acc.AllowTokens(map[string][]string{"gateway": {string(RoleUse)}})
		_, secret, _ := s.rig.acc.CreateToken(bg, access.NewTokenRequest{Component: "gateway", Name: "t", Role: string(RoleUse)}, "root")
		g := &gwSite{site: s, up: up, secret: secret}
		code, body, _ := g.post("/v1/gateway/chat/completions", secret, chatBody("x", map[string]any{"model": "sneaky:m"}))
		if code != http.StatusBadGateway || up.count() != 0 {
			t.Errorf("a private address was reached: %d %s (the fake upstream saw %d calls)", code, body, up.count())
		}
	})
}

func TestEmbeddingsAreForwardedAndChargedByPromptTokens(t *testing.T) {
	embed := func(tb testing.TB) *upstream {
		tb.Helper()
		return newUpstream(tb, func(w http.ResponseWriter, _ *http.Request, _ []byte) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"embedding":[0.1,0.2]}],"usage":{"prompt_tokens":2000,"total_tokens":2000}}`))
		})
	}
	eachGateway(t, embed, &Card{Input: 0.5, Output: 0}, func(t *databasetest.Sub, g *gwSite) {
		code, body, _ := g.post("/v1/gateway/embeddings", g.secret, map[string]any{"model": gatewayModel, "input": "hello"})
		if code != 200 || !strings.Contains(body, `"embedding"`) {
			t.Fatalf("embeddings = %d %s", code, body)
		}
		if g.up.paths[0] != "/v1/embeddings" {
			t.Errorf("path = %s", g.up.paths[0])
		}
		rep, _ := g.rig.store.UsageReport(bg, time.Now().Add(-time.Hour), time.Now().Add(time.Hour), "")
		if rep.TotalUSD != 0.001 {
			t.Errorf("charged $%v, want 2000 tokens at $0.50 per million = $0.001", rep.TotalUSD)
		}
	})
}

func sseUpstream(chunks []string, usageChunk string) func(tb testing.TB) *upstream {
	return func(tb testing.TB) *upstream {
		tb.Helper()
		return newUpstream(tb, func(w http.ResponseWriter, _ *http.Request, _ []byte) {
			w.Header().Set("Content-Type", "text/event-stream")
			f := w.(http.Flusher)
			for _, c := range chunks {
				_, _ = fmt.Fprintf(w, "data: %s\n\n", c)
				f.Flush()
			}
			if usageChunk != "" {
				_, _ = fmt.Fprintf(w, "data: %s\n\n", usageChunk)
			}
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			f.Flush()
		})
	}
}

func TestAStreamIsPassedThroughAsItComesAndSettledFromItsFinalUsageChunk(t *testing.T) {
	chunks := []string{`{"choices":[{"delta":{"content":"he"}}]}`, `{"choices":[{"delta":{"content":"llo"}}]}`}
	usage := `{"choices":[],"usage":{"prompt_tokens":1000,"completion_tokens":500}}`
	eachGateway(t, sseUpstream(chunks, usage), cheap, func(t *databasetest.Sub, g *gwSite) {
		code, body, h := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", map[string]any{"stream": true}))
		if code != 200 || !strings.HasPrefix(h.Get("Content-Type"), "text/event-stream") {
			t.Fatalf("stream = %d %v %s", code, h, body)
		}
		for _, want := range []string{`"he"`, `"llo"`, "[DONE]", `"cost":0.002`} {
			if !strings.Contains(body, want) {
				t.Errorf("the stream lacks %s: %s", want, body)
			}
		}
		var sent map[string]any
		_ = json.Unmarshal([]byte(g.up.bodies[0]), &sent)
		opts, _ := sent["stream_options"].(map[string]any)
		if opts["include_usage"] != true || sent["model"] != "fake-model" {
			t.Errorf("upstream was sent %v, want include_usage forced and the upstream model", sent)
		}
		rep, _ := g.rig.store.UsageReport(bg, time.Now().Add(-time.Hour), time.Now().Add(time.Hour), "")
		if rep.Calls != 1 || rep.TotalUSD != 0.002 || rep.Estimated != 0 {
			t.Errorf("ledger = %+v", rep)
		}
		if n := count(t, g.rig, "gateway_holds"); n != 0 {
			t.Errorf("%d holds after a finished stream", n)
		}
	})
}

func TestAStreamThatEndsWithoutUsageIsChargedItsReservationAndMarkedEstimated(t *testing.T) {
	eachGateway(t, sseUpstream([]string{`{"choices":[{"delta":{"content":"x"}}]}`}, ""), cheap, func(t *databasetest.Sub, g *gwSite) {
		code, _, _ := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", map[string]any{"stream": true, "max_tokens": 100}))
		if code != 200 {
			t.Fatalf("stream = %d", code)
		}
		rep, _ := g.rig.store.UsageReport(bg, time.Now().Add(-time.Hour), time.Now().Add(time.Hour), "")
		if rep.Calls != 1 || rep.Estimated != 1 || rep.TotalUSD <= 0 {
			t.Errorf("a stream with no usage = %+v, want one estimated call that cost something", rep)
		}
	})
}

func TestAStreamRefusedByTheProviderIsAnErrorAndNotAnEmptyStream(t *testing.T) {
	refusing := func(tb testing.TB) *upstream {
		tb.Helper()
		return newUpstream(tb, func(w http.ResponseWriter, _ *http.Request, _ []byte) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"bad key"}}`))
		})
	}
	eachGateway(t, refusing, cheap, func(t *databasetest.Sub, g *gwSite) {
		code, body, h := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", map[string]any{"stream": true}))
		if code != http.StatusBadGateway || strings.HasPrefix(h.Get("Content-Type"), "text/event-stream") {
			t.Errorf("a refused stream = %d %v %s, want a 502 error body", code, h, body)
		}
		if count(t, g.rig, "gateway_holds") != 0 || count(t, g.rig, "gateway_ledger") != 0 {
			t.Error("a refused stream left a hold or a ledger row")
		}
	})
}

func TestRequestsAtTheCapThroughTheGatewayNeverJointlyExceedIt(t *testing.T) {
	// The upstream holds every admitted call open until the test lets go. Without that, an early
	// call settles at its real cost, returns its hold, and a later one is rightly admitted, so the
	// count would depend on timing and not on the cap.
	var gate chan struct{}
	var gateMu sync.Mutex
	held := func(tb testing.TB) *upstream {
		tb.Helper()
		mine := make(chan struct{})
		gateMu.Lock()
		gate = mine
		gateMu.Unlock()
		return newUpstream(tb, func(w http.ResponseWriter, r *http.Request, b []byte) {
			select {
			case <-mine:
			case <-time.After(30 * time.Second):
			}
			chatAnswer(10, 10, "")(w, r, b)
		})
	}
	eachGateway(t, held, &Card{Input: 0, Output: 1000}, func(t *databasetest.Sub, g *gwSite) {
		// Each call is held at 1000 tokens of output at $1000 per million: $1.00. A cap of $3 admits 3.
		setBudget(t, g.rig, ScopeServer, "", WindowDay, 3)
		var ok, refused atomic.Int32
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				switch code, _, _ := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", map[string]any{"max_tokens": 1000})); code {
				case 200:
					ok.Add(1)
				case StatusOverBudget:
					refused.Add(1)
				}
			}()
		}
		deadline := time.Now().Add(20 * time.Second)
		// Every refusal is in, and every admitted call has reached the provider. Counting only the
		// refusals would let the check run while an admitted call was still on its way there.
		for (refused.Load() < 5 || g.up.count() < 3) && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if held := g.up.count(); held != 3 {
			t.Errorf("%d calls were in flight at the provider together, want exactly 3 against a $3 cap held at $1 each", held)
		}
		gateMu.Lock()
		close(gate)
		gateMu.Unlock()
		wg.Wait()
		if ok.Load() != 3 || refused.Load() != 5 {
			t.Errorf("%d admitted and %d refused of 8, want 3 and 5", ok.Load(), refused.Load())
		}
	})
}

func TestTwoMachinesOfOnePersonShareOneCapAndAnotherPersonHasTheirOwn(t *testing.T) {
	eachGateway(t, answers(10, 10, ""), &Card{Input: 0, Output: 1000}, func(t *databasetest.Sub, g *gwSite) {
		setBudget(t, g.rig, ScopeDefault, "", WindowDay, 1)
		_, laptop2, _ := g.rig.acc.CreateToken(bg, access.NewTokenRequest{Component: "gateway", Name: "ana-desktop", Role: string(RoleUse), Owner: "oidc:ana"}, "root")
		_, bob, _ := g.rig.acc.CreateToken(bg, access.NewTokenRequest{Component: "gateway", Name: "bob", Role: string(RoleUse), Owner: "oidc:bob"}, "root")
		one := map[string]any{"max_tokens": 1000}
		if code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", one)); code != 200 {
			t.Fatalf("ana's first = %d %s", code, body)
		}
		if code, _, _ := g.post("/v1/gateway/chat/completions", laptop2, chatBody("x", one)); code != 402 {
			t.Errorf("ana's second machine = %d, want 402 because the $1 default is hers across machines", code)
		}
		if code, body, _ := g.post("/v1/gateway/chat/completions", bob, chatBody("x", one)); code != 200 {
			t.Errorf("bob = %d %s, want his own $1", code, body)
		}
	})
}

func TestTheCallerSeesTheModelsItMayCallAndWhereItStands(t *testing.T) {
	eachGateway(t, answers(10, 10, ""), cheap, func(t *databasetest.Sub, g *gwSite) {
		setBudget(t, g.rig, ScopePerson, "oidc:ana", WindowDay, 10)
		g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", nil))
		code, body, _ := g.send("GET", "/v1/gateway/models", g.secret, nil)
		if code != 200 || !strings.Contains(body, `"id":"`+gatewayModel+`"`) || !strings.Contains(body, `"input_usd_per_million":1`) {
			t.Errorf("models = %d %s", code, body)
		}
		code, body, _ = g.send("GET", "/v1/gateway/standing", g.secret, nil)
		var st struct {
			Person  string     `json:"person"`
			Budgets []Standing `json:"budgets"`
		}
		if code != 200 || json.Unmarshal([]byte(body), &st) != nil || st.Person != "oidc:ana" || len(st.Budgets) != 1 || st.Budgets[0].LimitUSD != 10 || st.Budgets[0].SpentUSD <= 0 || st.Budgets[0].LeftUSD >= 10 {
			t.Errorf("standing = %d %s", code, body)
		}
		for _, p := range []string{"/v1/gateway/models", "/v1/gateway/standing", "/v1/gateway/requests"} {
			if code, _, _ := g.send("GET", p, "", nil); code != 401 {
				t.Errorf("%s with no token = %d, want 401", p, code)
			}
		}
	})
}

func TestAnUnbudgetedCallerHasAnEmptyStandingAndNotAnError(t *testing.T) {
	eachGateway(t, answers(10, 10, ""), cheap, func(t *databasetest.Sub, g *gwSite) {
		code, body, _ := g.send("GET", "/v1/gateway/standing", g.secret, nil)
		if code != 200 || !strings.Contains(body, `"budgets":[]`) {
			t.Errorf("standing = %d %s, want an empty list: no cap means no limit", code, body)
		}
	})
}

func TestAPersonAsksForMoreAsThemselvesAndTheBodyCannotNameAnother(t *testing.T) {
	eachGateway(t, answers(10, 10, ""), cheap, func(t *databasetest.Sub, g *gwSite) {
		code, body, _ := g.post("/v1/gateway/requests", g.secret, map[string]any{"window": "day", "want_usd": 25, "note": "release week"})
		var rq Request
		if code != http.StatusCreated || json.Unmarshal([]byte(body), &rq) != nil || rq.Subject != "oidc:ana" || rq.Status != StatusPending || rq.WantedUSD != 25 {
			t.Fatalf("ask = %d %s", code, body)
		}
		if code, _, _ := g.post("/v1/gateway/requests", g.secret, map[string]any{"window": "day", "want_usd": 25, "subject": "oidc:ceo"}); code != http.StatusBadRequest {
			t.Errorf("a body naming another person = %d, want 400", code)
		}
		if code, _, _ := g.post("/v1/gateway/requests", g.secret, map[string]any{"window": "year", "want_usd": 25}); code != http.StatusBadRequest {
			t.Errorf("a bad window = %d, want 400", code)
		}
		if code, _, _ := g.post("/v1/gateway/requests", g.secret, map[string]any{"window": "day", "want_usd": 0}); code != http.StatusBadRequest {
			t.Errorf("asking for nothing = %d, want 400", code)
		}
		code, body, _ = g.send("GET", "/v1/gateway/requests", g.secret, nil)
		if code != 200 || !strings.Contains(body, `"release week"`) {
			t.Errorf("my requests = %d %s", code, body)
		}
		mine, _ := g.rig.store.MyRequests(bg, Payer{Subject: "oidc:ceo"})
		if len(mine) != 0 {
			t.Errorf("a request was recorded for someone else: %+v", mine)
		}
	})
}

func TestAnApprovedRequestLetsTheNextCallThrough(t *testing.T) {
	eachGateway(t, answers(10, 10, ""), &Card{Input: 0, Output: 1000}, func(t *databasetest.Sub, g *gwSite) {
		setBudget(t, g.rig, ScopePerson, "oidc:ana", WindowDay, 0.5)
		one := map[string]any{"max_tokens": 1000}
		if code, _, _ := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", one)); code != 402 {
			t.Fatalf("setup: $1 held against $0.50 = %d", code)
		}
		_, body, _ := g.post("/v1/gateway/requests", g.secret, map[string]any{"window": "day", "want_usd": 2})
		var rq Request
		_ = json.Unmarshal([]byte(body), &rq)
		root := g.admin()
		if code, out := root.send("POST", fmt.Sprintf("%s/requests/%d/approve", base, rq.ID), map[string]any{"add_usd": 2, "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339)}); code != 200 {
			t.Fatalf("approve = %d %s", code, out)
		}
		if code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", one)); code != 200 {
			t.Errorf("after approval = %d %s, want 200", code, body)
		}
	})
}

// tokenStub is a token source that answers as told, for the paths a real one cannot reach.
type tokenStub struct {
	tok server.MachineToken
	err error
}

func (s tokenStub) LookupToken(context.Context, string, [32]byte) (server.MachineToken, bool, error) {
	return s.tok, s.err == nil, s.err
}

func TestAnUnanswerableOrOwnerlessTokenIsRefusedAndNothingIsReservedOrSent(t *testing.T) {
	eachGateway(t, answers(10, 10, ""), cheap, func(t *databasetest.Sub, g *gwSite) {
		for name, c := range map[string]struct {
			src  tokenStub
			want int
		}{
			"a source that cannot answer": {tokenStub{err: errors.New("the table is gone")}, http.StatusServiceUnavailable},
			"a token with no owner":       {tokenStub{tok: server.MachineToken{Name: "x", Role: string(RoleUse), ID: 7}}, http.StatusForbidden},
		} {
			comp := NewComponent(g.rig.store, c.src)
			rec := httptest.NewRecorder()
			req := httptest.NewRequest("POST", "/v1/gateway/chat/completions", bytes.NewReader(mustJSON(chatBody("x", nil))))
			req.Header.Set("Authorization", "Bearer anything")
			comp.chat(rec, req)
			if rec.Code != c.want {
				t.Errorf("%s: %d %s, want %d", name, rec.Code, rec.Body.String(), c.want)
			}
		}
		if g.up.count() != 0 || count(t, g.rig, "gateway_holds") != 0 || count(t, g.rig, "gateway_ledger") != 0 {
			t.Error("a caller that could not be identified reached the provider or the ledger")
		}
	})
}

func TestABudgetStoreThatCannotBeReadMeansTheCallIsNotMade(t *testing.T) {
	eachGateway(t, answers(10, 10, ""), cheap, func(t *databasetest.Sub, g *gwSite) {
		setBudget(t, g.rig, ScopeServer, "", WindowDay, 1000)
		if err := g.rig.db.WithContext(bg).Migrator().DropTable("gateway_people"); err != nil {
			t.Fatal(err)
		}
		code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", nil))
		if code != http.StatusServiceUnavailable || !strings.Contains(body, "did not make the call") {
			t.Errorf("a cap that cannot be checked = %d %s, want 503 and no call: a cap that fails open is not a cap", code, body)
		}
		if g.up.count() != 0 {
			t.Errorf("the provider was called %d times with the cap unreadable", g.up.count())
		}
	})
}

func TestAnEmbeddingIsReservedAtItsInputAloneAndNotAtAnAnswersCeiling(t *testing.T) {
	embed := func(tb testing.TB) *upstream {
		tb.Helper()
		return newUpstream(tb, func(w http.ResponseWriter, _ *http.Request, _ []byte) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"embedding":[0.1]}],"usage":{"prompt_tokens":10,"total_tokens":10}}`))
		})
	}
	// An output price of $1000 per million would hold $32 for an answer's ceiling, and an embedding has no answer.
	eachGateway(t, embed, &Card{Input: 0.5, Output: 1000}, func(t *databasetest.Sub, g *gwSite) {
		setBudget(t, g.rig, ScopePerson, "oidc:ana", WindowDay, 0.01)
		if code, body, _ := g.post("/v1/gateway/embeddings", g.secret, map[string]any{"model": gatewayModel, "input": "hello"}); code != 200 {
			t.Errorf("an embedding against $0.01 = %d %s, want 200", code, body)
		}
	})
}

func TestTheStandingShowsADefaultBudgetAndAnOwnBudgetReplacesItForItsWindow(t *testing.T) {
	eachGateway(t, answers(10, 10, ""), cheap, func(t *databasetest.Sub, g *gwSite) {
		setBudget(t, g.rig, ScopeDefault, "", WindowDay, 5)
		get := func() []Standing {
			code, body, _ := g.send("GET", "/v1/gateway/standing", g.secret, nil)
			var st struct {
				Budgets []Standing `json:"budgets"`
			}
			if code != 200 || json.Unmarshal([]byte(body), &st) != nil {
				t.Fatalf("standing = %d %s", code, body)
			}
			return st.Budgets
		}
		if st := get(); len(st) != 1 || st[0].Scope != ScopePerson || st[0].LimitUSD != 5 || st[0].Window != WindowDay {
			t.Errorf("standing with only a default = %+v, want ana's $5 day", st)
		}
		setBudget(t, g.rig, ScopePerson, "oidc:ana", WindowDay, 10)
		if st := get(); len(st) != 1 || st[0].LimitUSD != 10 {
			t.Errorf("standing with an own budget = %+v, want only the $10 that replaces the default", st)
		}
		raise(t, g.rig, ScopePerson, "oidc:ana", WindowDay, 3*usd, time.Hour)
		if st := get(); len(st) != 1 || st[0].LimitUSD != 13 || st[0].RaisedUSD != 3 {
			t.Errorf("standing with a raise = %+v, want $13 with $3 raised", st)
		}
	})
}

func TestARequestThatAsksForSeveralAnswersIsHeldAtSeveralAnswers(t *testing.T) {
	eachGateway(t, answers(10, 10, ""), &Card{Input: 0, Output: 1000}, func(t *databasetest.Sub, g *gwSite) {
		// One answer of 50 tokens at $1000 per million is $0.05, and the cap is $0.10.
		setBudget(t, g.rig, ScopePerson, "oidc:ana", WindowDay, 0.10)
		for name, c := range map[string]struct {
			extra map[string]any
			want  int
		}{
			"no n":                  {map[string]any{"max_tokens": 50}, 200},
			"n of one":              {map[string]any{"max_tokens": 50, "n": 1}, 200},
			"n of three":            {map[string]any{"max_tokens": 50, "n": 3}, 402},
			"an absurd n":           {map[string]any{"max_tokens": 50, "n": 1000000000000}, 402},
			"best_of":               {map[string]any{"max_tokens": 50, "best_of": 3}, 400},
			"n that is a word":      {map[string]any{"max_tokens": 50, "n": "many"}, 400},
			"n that is a string":    {map[string]any{"max_tokens": 50, "n": "3"}, 400},
			"n that is a decimal":   {map[string]any{"max_tokens": 50, "n": 2.5}, 400},
			"n of zero":             {map[string]any{"max_tokens": 50, "n": 0}, 400},
			"a priority tier":       {map[string]any{"max_tokens": 50, "service_tier": "priority"}, 200},
			"a priority tier and n": {map[string]any{"max_tokens": 50, "service_tier": "priority", "n": 2}, 402},
		} {
			before := g.up.count()
			code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", c.extra))
			if code != c.want {
				t.Errorf("%s: %d %s, want %d", name, code, body, c.want)
			}
			if c.want != 200 && g.up.count() != before {
				t.Errorf("%s: a refused request reached the provider", name)
			}
			if c.want == 200 {
				// Give the room back so the next case starts from the same cap.
				g.rig.db.WithContext(bg).Exec("DELETE FROM gateway_ledger")
			}
		}
	})
}

func TestARequestWithAFieldThatIsNotOnTheListIsRefusedBeforeAnythingIsReservedOrSent(t *testing.T) {
	eachGateway(t, answers(10, 10, ""), cheap, func(t *databasetest.Sub, g *gwSite) {
		for name, extra := range map[string]map[string]any{
			"several models":      {"models": []string{"a", "b"}},
			"plugins":             {"plugins": []map[string]any{{"id": "web"}}},
			"web search option":   {"web_search_options": map[string]any{}},
			"routing":             {"route": "fallback"},
			"transforms":          {"transforms": []string{"middle-out"}},
			"audio output":        {"modalities": []string{"text", "audio"}, "audio": map[string]any{"voice": "x"}},
			"a different case":    {"N": 5},
			"a word that is new":  {"cost_limit": 1},
			"a bad service tier":  {"service_tier": "scale"},
			"a bad provider key":  {"provider": map[string]any{"sort": "latency", "require_parameters": true}},
			"a bad reasoning key": {"reasoning": map[string]any{"enabled": true, "mystery": 1}},
		} {
			code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", extra))
			if code != http.StatusBadRequest || !strings.Contains(body, `"unsupported_option"`) {
				t.Errorf("%s: %d %s, want 400 unsupported_option", name, code, body)
			}
		}
		if g.up.count() != 0 || count(t, g.rig, "gateway_holds") != 0 || count(t, g.rig, "gateway_ledger") != 0 {
			t.Error("a refused field reached the provider, a hold or the ledger")
		}
		// What the client sends for OpenRouter goes through.
		ok := map[string]any{"provider": map[string]any{"require_parameters": true, "only": []string{"x"}, "allow_fallbacks": false}, "reasoning": map[string]any{"enabled": false}, "usage": map[string]any{"include": true}, "service_tier": "flex"}
		if code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", ok)); code != 200 {
			t.Errorf("the fields the client sends = %d %s, want 200", code, body)
		}
		// Embeddings are held to their own list.
		if code, _, _ := g.post("/v1/gateway/embeddings", g.secret, map[string]any{"model": gatewayModel, "input": "x", "models": []string{"a"}}); code != http.StatusBadRequest {
			t.Errorf("an embeddings request with a chat field = %d, want 400", code)
		}
	})
}

func TestAMessagePartThatNamesSomethingOutsideTheRequestIsRefused(t *testing.T) {
	eachGateway(t, answers(10, 10, ""), cheap, func(t *databasetest.Sub, g *gwSite) {
		part := func(p map[string]any) map[string]any {
			return map[string]any{"model": gatewayModel, "messages": []map[string]any{{"role": "user", "content": []map[string]any{p}}}}
		}
		for name, p := range map[string]map[string]any{
			"an image by address":  {"type": "image_url", "image_url": map[string]any{"url": "https://example.com/big.png"}},
			"a file by id":         {"type": "file", "file": map[string]any{"file_id": "file-123"}},
			"a file with no data":  {"type": "file", "file": map[string]any{}},
			"audio with no data":   {"type": "input_audio", "input_audio": map[string]any{"format": "wav"}},
			"a part of a new kind": {"type": "video_url", "video_url": map[string]any{"url": "data:video/mp4;base64,AAAA"}},
		} {
			if code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, part(p)); code != http.StatusBadRequest || !strings.Contains(body, "unsupported_option") {
				t.Errorf("%s: %d %s, want 400", name, code, body)
			}
		}
		for name, p := range map[string]map[string]any{
			"text":            {"type": "text", "text": "hello"},
			"an inline image": {"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,iVBORw0KGgo="}},
			"an inline file":  {"type": "file", "file": map[string]any{"file_data": "data:application/pdf;base64,JVBERi0="}},
			"inline audio":    {"type": "input_audio", "input_audio": map[string]any{"data": "AAAA", "format": "wav"}},
		} {
			if code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, part(p)); code != 200 {
				t.Errorf("%s: %d %s, want 200", name, code, body)
			}
		}
		if code, _, _ := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", map[string]any{"tools": []map[string]any{{"type": "web_search_preview"}}})); code != http.StatusBadRequest {
			t.Errorf("a provider's own tool = %d, want 400", code)
		}
		if code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", map[string]any{"tools": []map[string]any{{"type": "function", "function": map[string]any{"name": "f", "parameters": map[string]any{}}}}})); code != 200 {
			t.Errorf("a function tool = %d %s, want 200", code, body)
		}
	})
}

func TestAReportedCostOfZeroBesideTokensThatWereUsedIsChargedAtTheCard(t *testing.T) {
	eachGateway(t, answers(1000, 500, `,"cost":0`), cheap, func(t *databasetest.Sub, g *gwSite) {
		g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", nil))
		rep, _ := g.rig.store.UsageReport(bg, time.Now().Add(-time.Hour), time.Now().Add(time.Hour), "")
		if rep.TotalUSD != 0.002 {
			t.Errorf("charged $%v for a call reported as free, want the card's $0.002: a call is not free because the provider says so", rep.TotalUSD)
		}
		var src string
		g.rig.db.WithContext(bg).Table("gateway_ledger").Select("price_source").Scan(&src)
		if src == SourceReported {
			t.Errorf("price source = %q, a zero report is not a reported cost", src)
		}
	})
}

func TestAPlainAnswerThatTookLongerThanTheServersWriteTimeoutIsStillDelivered(t *testing.T) {
	slow := func(tb testing.TB) *upstream {
		tb.Helper()
		return newUpstream(tb, func(w http.ResponseWriter, r *http.Request, b []byte) {
			time.Sleep(900 * time.Millisecond)
			chatAnswer(10, 10, "")(w, r, b)
		})
	}
	eachGateway(t, slow, cheap, func(t *databasetest.Sub, g *gwSite) {
		// The gateway's handler on a server whose write timeout the answer outlasts, as a reasoning
		// model's does on the real server's two minutes.
		comp := NewComponent(g.rig.store, tokenStub{tok: server.MachineToken{Name: "t", Role: string(RoleUse), ID: 9, Owner: "oidc:ana"}})
		ts := httptest.NewUnstartedServer(http.HandlerFunc(comp.chat))
		ts.Config.WriteTimeout = 300 * time.Millisecond
		ts.Start()
		defer ts.Close()
		req, _ := http.NewRequest("POST", ts.URL, bytes.NewReader(mustJSON(chatBody("x", nil))))
		req.Header.Set("Authorization", "Bearer anything")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("the answer was dropped after the call was made: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != 200 || !strings.Contains(string(body), `"cost"`) {
			t.Errorf("answer = %d %q (%v), want 200 with its cost", resp.StatusCode, body, err)
		}
		if count(t, g.rig, "gateway_ledger") != 1 {
			t.Error("the call was not recorded")
		}
	})
}

func TestARequestIsHeldAtTheLargestOutputLimitItNames(t *testing.T) {
	eachGateway(t, answers(10, 10, ""), &Card{Input: 0, Output: 1000}, func(t *databasetest.Sub, g *gwSite) {
		// 50 tokens at $1000 per million is $0.05 and the cap is $0.10, so 100 tokens just fits and 101 does not.
		setBudget(t, g.rig, ScopePerson, "oidc:ana", WindowDay, 0.10)
		for name, c := range map[string]struct {
			extra map[string]any
			want  int
		}{
			"one small limit":                             {map[string]any{"max_tokens": 50}, 200},
			"a limit this endpoint may ignore":            {map[string]any{"max_completion_tokens": 50}, 402},
			"the same limit in both fields":               {map[string]any{"max_completion_tokens": 50, "max_tokens": 50}, 200},
			"a small one first, a huge one second":        {map[string]any{"max_completion_tokens": 1, "max_tokens": 1000000}, 402},
			"a huge one first, a small one second":        {map[string]any{"max_completion_tokens": 1000000, "max_tokens": 1}, 402},
			"a reasoning budget above the limit":          {map[string]any{"max_tokens": 50, "reasoning": map[string]any{"max_tokens": 1000000}}, 402},
			"a thinking budget above the limit":           {map[string]any{"max_tokens": 50, "thinking": map[string]any{"type": "enabled", "budget_tokens": 1000000}}, 402},
			"a small budget does not lower a large limit": {map[string]any{"max_tokens": 150, "reasoning": map[string]any{"max_tokens": 40}}, 402},
			"a reasoning budget inside the limit":         {map[string]any{"max_tokens": 100, "reasoning": map[string]any{"max_tokens": 40}}, 200},
			"a reasoning budget that is not a number":     {map[string]any{"max_tokens": 50, "reasoning": map[string]any{"max_tokens": "lots"}}, 400},
			"a limit written in exponent form":            {map[string]any{"max_tokens": json.Number("5e6")}, 400},
			"a limit written as a decimal":                {map[string]any{"max_tokens": json.Number("1000000.0")}, 400},
			"a limit too long for an int":                 {map[string]any{"max_tokens": json.Number("99999999999999999999999")}, 400},
			"the largest int":                             {map[string]any{"max_tokens": json.Number("9223372036854775807")}, 402},
			"a limit written as a string":                 {map[string]any{"max_completion_tokens": "1000000"}, 400},
			"a reasoning object with no budget":           {map[string]any{"max_tokens": 50, "reasoning": map[string]any{"enabled": false}}, 200},
		} {
			before := g.up.count()
			code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", c.extra))
			if code != c.want {
				t.Errorf("%s: %d %s, want %d", name, code, body, c.want)
			}
			if c.want == 402 && g.up.count() != before {
				t.Errorf("%s: a refused request reached the provider", name)
			}
			if c.want == 200 {
				g.rig.db.WithContext(bg).Exec("DELETE FROM gateway_ledger")
			}
		}
	})
}

func TestAStreamTheProviderBreaksIsReportedAndNotTakenForAFinishedOne(t *testing.T) {
	// One chunk longer than the relay reads in a line, which ends the scan with an error and not with an end.
	broken := func(tb testing.TB) *upstream {
		tb.Helper()
		return newUpstream(tb, func(w http.ResponseWriter, _ *http.Request, _ []byte) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"he\"}}]}\n\n")
			_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"%s\"}}]}\n\n", strings.Repeat("x", maxStreamLine+1024))
		})
	}
	eachGateway(t, broken, cheap, func(t *databasetest.Sub, g *gwSite) {
		var mu sync.Mutex
		var ops []string
		g.rig.store.OnError = func(op string, _ error) {
			mu.Lock()
			ops = append(ops, op)
			mu.Unlock()
		}
		code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", map[string]any{"stream": true, "max_tokens": 100}))
		if code != 200 {
			t.Fatalf("stream = %d", code)
		}
		mu.Lock()
		logged := strings.Join(ops, "; ")
		mu.Unlock()
		if !strings.Contains(logged, "read the provider's stream") {
			t.Errorf("the operator was not told the provider's stream broke; logged: %q", logged)
		}
		if !strings.Contains(body, `"he"`) || !strings.Contains(body, `"provider_stream_error"`) {
			t.Errorf("the caller saw a broken stream with no error event (%d bytes): %.200s", len(body), body)
		}
		if strings.Contains(body, "[DONE]") {
			t.Error("a broken stream was ended as if it had finished")
		}
		rep, _ := g.rig.store.UsageReport(bg, time.Now().Add(-time.Hour), time.Now().Add(time.Hour), "")
		if rep.Calls != 1 || rep.Estimated != 1 {
			t.Errorf("ledger = %+v, want one estimated call: a stream that broke may have been billed", rep)
		}
		if count(t, g.rig, "gateway_holds") != 0 {
			t.Error("a broken stream left a hold")
		}
	})
}

func TestACleanStreamIsNotGivenAnErrorEvent(t *testing.T) {
	chunks := []string{`{"choices":[{"delta":{"content":"ok"}}]}`}
	usage := `{"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":10}}`
	eachGateway(t, sseUpstream(chunks, usage), cheap, func(t *databasetest.Sub, g *gwSite) {
		_, body, _ := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", map[string]any{"stream": true}))
		if strings.Contains(body, "provider_stream_error") || !strings.Contains(body, "[DONE]") {
			t.Errorf("a clean stream = %s", body)
		}
	})
}

func TestTheUpstreamClientsAreSharedSoConnectionsAreReusedAndKeptApart(t *testing.T) {
	privateA, privateB := upstreamClient(true), upstreamClient(true)
	publicA, publicB := upstreamClient(false), upstreamClient(false)
	if privateA != privateB || publicA != publicB {
		t.Error("each call built a new client: no connection is ever reused and idle ones pile up")
	}
	if privateA == publicA {
		t.Error("the private and public clients are one: the private one has no dial check and the other must")
	}
	for _, allow := range []bool{true, false} {
		c := upstreamClient(allow)
		if c.CheckRedirect == nil {
			t.Errorf("a client for allowPrivate=%v follows redirects", allow)
		}
		tr, ok := c.Transport.(*http.Transport)
		if !ok || tr.MaxIdleConnsPerHost < 2 || tr.DialContext == nil {
			t.Errorf("a client for allowPrivate=%v has no connection pool: %+v", allow, c.Transport)
		}
	}
}

func TestACallerWhoHangsUpMidStreamIsNotReportedAsAProviderFault(t *testing.T) {
	// Each engine gets its own channels: the test runs once for each, and a channel closed by the first
	// run cannot be closed by the second.
	var release, started chan struct{}
	var chanMu sync.Mutex
	blocking := func(tb testing.TB) *upstream {
		tb.Helper()
		rel, st := make(chan struct{}), make(chan struct{}, 1)
		chanMu.Lock()
		release, started = rel, st
		chanMu.Unlock()
		return newUpstream(tb, func(w http.ResponseWriter, r *http.Request, _ []byte) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"he\"}}]}\n\n")
			w.(http.Flusher).Flush()
			select {
			case st <- struct{}{}:
			default:
			}
			select {
			case <-rel:
			case <-r.Context().Done():
			case <-time.After(20 * time.Second):
			}
		})
	}
	eachGateway(t, blocking, cheap, func(t *databasetest.Sub, g *gwSite) {
		var mu sync.Mutex
		var ops []string
		g.rig.store.OnError = func(op string, _ error) {
			mu.Lock()
			ops = append(ops, op)
			mu.Unlock()
		}
		ctx, cancel := context.WithCancel(context.Background())
		req, _ := http.NewRequestWithContext(ctx, "POST", g.ts.URL+"/v1/gateway/chat/completions", bytes.NewReader(mustJSON(chatBody("x", map[string]any{"stream": true, "max_tokens": 100}))))
		req.Header.Set("Authorization", "Bearer "+g.secret)
		req.Header.Set("Content-Type", "application/json")
		resp, err := g.anon.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 64)
		if _, err := resp.Body.Read(buf); err != nil {
			t.Fatalf("no first chunk: %v", err)
		}
		chanMu.Lock()
		st, rel := started, release
		chanMu.Unlock()
		<-st
		cancel() // the caller hangs up while the gateway is waiting on the provider
		_ = resp.Body.Close()
		deadline := time.Now().Add(15 * time.Second)
		for count(t, g.rig, "gateway_ledger") == 0 && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
		close(rel)
		if count(t, g.rig, "gateway_ledger") != 1 || count(t, g.rig, "gateway_holds") != 0 {
			t.Fatalf("the call was not settled after the caller left: %d ledger rows, %d holds", count(t, g.rig, "gateway_ledger"), count(t, g.rig, "gateway_holds"))
		}
		mu.Lock()
		defer mu.Unlock()
		for _, op := range ops {
			if strings.Contains(op, "provider's stream") {
				t.Errorf("a caller who hung up was logged as a broken provider stream: %v", ops)
			}
		}
	})
}

func TestARequestWithAKeyThatAppearsTwiceIsRefusedBeforeAnythingIsReservedOrSent(t *testing.T) {
	eachGateway(t, answers(10, 10, ""), cheap, func(t *databasetest.Sub, g *gwSite) {
		for name, js := range map[string]string{
			"a nested duplicate": `{"model":"` + gatewayModel + `","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://e.com/a.png","url":"data:image/png;base64,AA"}}]}]}`,
			"a top-level one":    `{"model":"` + gatewayModel + `","messages":[],"n":3,"n":1}`,
			"one in other case":  `{"model":"` + gatewayModel + `","messages":[],"max_tokens":5,"MAX_TOKENS":9999999}`,
		} {
			code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, js)
			if code != http.StatusBadRequest || !strings.Contains(body, `"duplicate_field"`) {
				t.Errorf("%s: %d %s, want 400 duplicate_field", name, code, body)
			}
		}
		if g.up.count() != 0 || count(t, g.rig, "gateway_holds") != 0 || count(t, g.rig, "gateway_ledger") != 0 {
			t.Error("a refused request reached the provider, a hold or the ledger")
		}
		if code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", nil)); code != 200 {
			t.Errorf("an ordinary request = %d %s, want 200", code, body)
		}
	})
}

func TestAWriterThatCannotMoveItsDeadlineIsReportedOnceForTheAnswer(t *testing.T) {
	for name, c := range map[string]struct {
		up     func(testing.TB) *upstream
		extra  map[string]any
		stream bool
	}{
		"a plain answer": {answers(10, 10, ""), nil, false},
		"a stream":       {sseUpstream([]string{`{"choices":[{"delta":{"content":"a"}}]}`, `{"choices":[{"delta":{"content":"b"}}]}`, `{"choices":[{"delta":{"content":"c"}}]}`}, `{"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":10}}`), map[string]any{"stream": true}, true},
	} {
		t.Run(name, func(t *testing.T) {
			eachGateway(t, c.up, cheap, func(t *databasetest.Sub, g *gwSite) {
				var mu sync.Mutex
				var ops []string
				g.rig.store.OnError = func(op string, _ error) {
					mu.Lock()
					ops = append(ops, op)
					mu.Unlock()
				}
				comp := NewComponent(g.rig.store, tokenStub{tok: server.MachineToken{Name: "t", Role: string(RoleUse), ID: 9, Owner: "oidc:ana"}})
				// A recorder is a writer with no deadline to move, as one wrapped by a layer that hides it is.
				rec := httptest.NewRecorder()
				req := httptest.NewRequest("POST", "/v1/gateway/chat/completions", bytes.NewReader(mustJSON(chatBody("x", c.extra))))
				req.Header.Set("Authorization", "Bearer anything")
				comp.chat(rec, req)
				if rec.Code != 200 {
					t.Fatalf("answer = %d %s", rec.Code, rec.Body.String())
				}
				mu.Lock()
				defer mu.Unlock()
				n := 0
				for _, op := range ops {
					if strings.Contains(op, "extend the write deadline") {
						n++
					}
				}
				if n != 1 {
					t.Errorf("the operator was told %d times that the deadline could not be extended, want once for the answer: %v", n, ops)
				}
				if count(t, g.rig, "gateway_ledger") != 1 {
					t.Error("the call was not recorded")
				}
			})
		})
	}
}

func TestAPersonWhoAsksForMoreIsToldWhatIsWrongInASentenceWithNoKindInFrontOfIt(t *testing.T) {
	eachGateway(t, answers(10, 10, ""), cheap, func(t *databasetest.Sub, g *gwSite) {
		for want, body := range map[string]map[string]any{
			"the window must be one of hour, day, week or month": {"window": "year", "want_usd": 5},
			"ask for more than $0 and at most $10000000":         {"window": "day", "want_usd": 0},
			"an amount over $10000000 is a mistake":              {"window": "day", "want_usd": 10000001},
		} {
			code, out, _ := g.post("/v1/gateway/requests", g.secret, body)
			var e struct {
				Error struct {
					Message string `json:"message"`
					Code    string `json:"code"`
				} `json:"error"`
			}
			if code != http.StatusBadRequest || json.Unmarshal([]byte(out), &e) != nil {
				t.Errorf("%v: %d %s, want 400", body, code, out)
				continue
			}
			if e.Error.Message != want {
				t.Errorf("%v: message = %q, want %q", body, e.Error.Message, want)
			}
		}
	})
}

// quietThenAnswer is a provider that sends its headers, says nothing for the given time, and then answers
// the way a model does after it has reasoned.
func quietThenAnswer(quiet time.Duration) func(tb testing.TB) *upstream {
	return func(tb testing.TB) *upstream {
		tb.Helper()
		return newUpstream(tb, func(w http.ResponseWriter, r *http.Request, _ []byte) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			select {
			case <-time.After(quiet):
			case <-r.Context().Done():
				return
			}
			_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"done\"}}]}\n\n")
			_, _ = fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1000,\"completion_tokens\":500}}\n\n")
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			w.(http.Flusher).Flush()
		})
	}
}

// withKeepAlive shortens the quiet interval for one test and restores it after.
func withKeepAlive(tb testing.TB, d time.Duration) {
	tb.Helper()
	old := keepAlive
	keepAlive = d
	tb.Cleanup(func() { keepAlive = old })
}

func TestAStreamTheProviderLeavesQuietIsKeptOpenWithCommentsAndStillSettles(t *testing.T) {
	withKeepAlive(t, 40*time.Millisecond)
	eachGateway(t, quietThenAnswer(400*time.Millisecond), cheap, func(t *databasetest.Sub, g *gwSite) {
		code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", map[string]any{"stream": true, "max_tokens": 100}))
		if code != 200 {
			t.Fatalf("stream = %d %s", code, body)
		}
		if n := strings.Count(body, keepAliveLine); n < 3 {
			t.Errorf("a provider quiet for 400ms was sent %d keepalives at 40ms, want several: %q", n, body)
		}
		for _, want := range []string{`"done"`, "[DONE]", `"cost":0.002`} {
			if !strings.Contains(body, want) {
				t.Errorf("the stream lacks %s: %s", want, body)
			}
		}
		rep, _ := g.rig.store.UsageReport(bg, time.Now().Add(-time.Hour), time.Now().Add(time.Hour), "")
		if rep.Calls != 1 || rep.TotalUSD != 0.002 || rep.Estimated != 0 {
			t.Errorf("ledger = %+v, want the call settled from its usage, not estimated", rep)
		}
	})
}

func TestTheHeadersOfAStreamReachTheCallerBeforeTheProviderHasSaidAnything(t *testing.T) {
	withKeepAlive(t, time.Hour) // no heartbeat can be what sends them
	eachGateway(t, quietThenAnswer(1500*time.Millisecond), cheap, func(t *databasetest.Sub, g *gwSite) {
		req, _ := http.NewRequest("POST", g.ts.URL+"/v1/gateway/chat/completions", bytes.NewReader(mustJSON(chatBody("x", map[string]any{"stream": true, "max_tokens": 100}))))
		req.Header.Set("Authorization", "Bearer "+g.secret)
		req.Header.Set("Content-Type", "application/json")
		start := time.Now()
		resp, err := g.anon.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		if took := time.Since(start); took > 1200*time.Millisecond {
			t.Errorf("the headers took %v, they were held until the provider spoke", took)
		}
		if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
			t.Errorf("headers = %d %v", resp.StatusCode, resp.Header)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
	})
}

func TestAStreamThatKeepsTalkingIsNotGivenKeepAliveComments(t *testing.T) {
	// The provider speaks every 30ms for about 450ms, and the quiet interval is 100ms. The whole stream is
	// longer than the interval and no gap in it is, so a timer that is not started over by each chunk
	// fires, and one that is does not.
	withKeepAlive(t, 100*time.Millisecond)
	steady := func(tb testing.TB) *upstream {
		tb.Helper()
		return newUpstream(tb, func(w http.ResponseWriter, r *http.Request, _ []byte) {
			w.Header().Set("Content-Type", "text/event-stream")
			f := w.(http.Flusher)
			for i := 0; i < 15; i++ {
				_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\n\n")
				f.Flush()
				select {
				case <-time.After(30 * time.Millisecond):
				case <-r.Context().Done():
					return
				}
			}
			_, _ = fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1000,\"completion_tokens\":500}}\n\ndata: [DONE]\n\n")
			f.Flush()
		})
	}
	eachGateway(t, steady, cheap, func(t *databasetest.Sub, g *gwSite) {
		_, body, _ := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", map[string]any{"stream": true, "max_tokens": 100}))
		if got := strings.Count(body, "x"); got < 15 {
			t.Fatalf("the stream carried %d chunks, want 15: %q", got, body)
		}
		if strings.Contains(body, "keepalive") {
			t.Errorf("a stream that never went quiet has a keepalive in it: %q", body)
		}
	})
}

func TestAKeepAliveReachesTheCallerWhileTheProviderIsStillQuiet(t *testing.T) {
	// The provider is quiet for two seconds and the quiet interval is 50ms. The comment is read from the
	// open response long before the provider speaks: a comment written but not flushed sits in a buffer
	// and is delivered with the answer, which holds no proxy open.
	withKeepAlive(t, 50*time.Millisecond)
	eachGateway(t, quietThenAnswer(2*time.Second), cheap, func(t *databasetest.Sub, g *gwSite) {
		req, _ := http.NewRequest("POST", g.ts.URL+"/v1/gateway/chat/completions", bytes.NewReader(mustJSON(chatBody("x", map[string]any{"stream": true, "max_tokens": 100}))))
		req.Header.Set("Authorization", "Bearer "+g.secret)
		req.Header.Set("Content-Type", "application/json")
		start := time.Now()
		resp, err := g.anon.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		line, err := bufio.NewReader(resp.Body).ReadString('\n')
		if err != nil {
			t.Fatalf("read the first line: %v", err)
		}
		if took := time.Since(start); took > time.Second {
			t.Errorf("the first line took %v, the comment was held back until the answer", took)
		}
		if !strings.HasPrefix(line, ":") {
			t.Errorf("the first line = %q, want a comment", line)
		}
	})
}

func TestAStreamCutByTheCallTimeoutIsReportedAsBrokenAndNotTakenForAFinishedOne(t *testing.T) {
	old := callTimeout
	callTimeout = 400 * time.Millisecond
	t.Cleanup(func() { callTimeout = old })
	withKeepAlive(t, time.Hour)
	stuck := func(tb testing.TB) *upstream {
		tb.Helper()
		return newUpstream(tb, func(w http.ResponseWriter, r *http.Request, _ []byte) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"he\"}}]}\n\n")
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
			case <-time.After(10 * time.Second):
			}
		})
	}
	eachGateway(t, stuck, cheap, func(t *databasetest.Sub, g *gwSite) {
		code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", map[string]any{"stream": true, "max_tokens": 100}))
		if code != 200 {
			t.Fatalf("stream = %d %s", code, body)
		}
		if !strings.Contains(body, "provider_stream_error") {
			t.Errorf("a stream cut by the call timeout ended as a clean one, with no error in it: %q", body)
		}
		rep, _ := g.rig.store.UsageReport(bg, time.Now().Add(-time.Hour), time.Now().Add(time.Hour), "")
		if rep.Calls != 1 || rep.Estimated != 1 {
			t.Errorf("ledger = %+v, want one estimated call", rep)
		}
	})
}
