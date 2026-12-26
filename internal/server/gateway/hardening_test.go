package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/nitpick-oss/nitpick/internal/database"
	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
	"github.com/nitpick-oss/nitpick/internal/server"
)

// onceAfterRead runs fn the first time a statement has read table, while whoever read it is still
// at work. It is how a test puts one change between two steps of another.
func onceAfterRead(t *testing.T, db *database.DB, table string, fn func()) {
	t.Helper()
	// Not a sync.Once: fn reads the table too, and would wait on itself.
	var ran atomic.Bool
	hook := func(tx *gorm.DB) {
		if tx.Statement.Table == table && ran.CompareAndSwap(false, true) {
			fn()
		}
	}
	if err := db.Callback().Query().After("gorm:query").Register("test:after_read", hook); err != nil {
		t.Fatal(err)
	}
	if err := db.Callback().Row().After("gorm:row").Register("test:after_read", hook); err != nil {
		t.Fatal(err)
	}
}

// beside starts fn and gives it time to finish. fn is still running when it returns only if
// something, such as a lock, holds it back.
func beside(fn func()) (wait func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
	}
	return func() { <-done }
}

func TestACallerWhoHangsUpBeforeTheProviderAnswersIsChargedTheReservation(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			arrived := make(chan struct{}, 8)
			silent := func(tb testing.TB) *upstream {
				tb.Helper()
				return newUpstream(tb, func(_ http.ResponseWriter, r *http.Request, _ []byte) {
					arrived <- struct{}{}
					select {
					case <-r.Context().Done():
					case <-time.After(20 * time.Second):
					}
				})
			}
			eachGateway(t, silent, cheap, func(t *databasetest.Sub, g *gwSite) {
				ctx, cancel := context.WithCancel(bg)
				defer cancel()
				req, _ := http.NewRequestWithContext(ctx, "POST", g.ts.URL+"/v1/gateway/chat/completions",
					bytes.NewReader(mustJSON(chatBody("x", map[string]any{"stream": stream, "max_tokens": 1000}))))
				req.Header.Set("Authorization", "Bearer "+g.secret)
				go func() {
					<-arrived
					cancel()
				}()
				if resp, err := g.anon.Do(req); err == nil {
					_ = resp.Body.Close()
					t.Fatalf("the caller did not hang up: %d", resp.StatusCode)
				}
				deadline := time.Now().Add(10 * time.Second)
				for count(t, g.rig, "gateway_holds") != 0 && time.Now().Before(deadline) {
					time.Sleep(20 * time.Millisecond)
				}
				rep, err := g.rig.store.UsageReport(bg, time.Now().Add(-time.Hour), time.Now().Add(time.Hour), "")
				if err != nil {
					t.Fatal(err)
				}
				// 1000 output tokens at $2 a million are $0.002, before the input.
				if rep.Calls != 1 || rep.Estimated != 1 || rep.TotalUSD < 0.002 {
					t.Errorf("ledger = %+v, want one call charged at its reservation", rep)
				}
				if n := count(t, g.rig, "gateway_holds"); n != 0 {
					t.Errorf("%d holds left", n)
				}
			})
		})
	}
}

func TestMovingAProviderToAnotherHostWithoutItsKeyIsRefused(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		p := mustProvider(t, r, "main", KindOpenAI)
		on, empty := true, ""
		for name, patch := range map[string]ProviderPatch{
			"another host":                    {BaseURL: strPtr("https://evil.example.com/v1")},
			"another port":                    {BaseURL: strPtr("https://api.openai.com:8443/v1")},
			"another scheme":                  {BaseURL: strPtr("http://api.openai.com/v1"), AllowPrivate: &on},
			"made private in the same change": {BaseURL: strPtr("http://10.0.0.9/v1"), AllowPrivate: &on},
			"an empty key":                    {BaseURL: strPtr("https://evil.example.com/v1"), APIKey: &empty},
		} {
			if _, err := r.store.UpdateProvider(bg, p.ID, patch, "root"); !errors.Is(err, ErrInvalid) {
				t.Errorf("%s: err = %v, want ErrInvalid", name, err)
			}
		}
		if ps, _ := r.store.Providers(bg); ps[0].BaseURL != p.BaseURL || ps[0].AllowPrivate {
			t.Errorf("a refused move changed the provider: %+v", ps[0])
		}
		// The same server under another path, or with its port written out, is not a move.
		for _, same := range []string{"https://api.openai.com/v2", "https://API.openai.com:443/v1"} {
			if _, err := r.store.UpdateProvider(bg, p.ID, ProviderPatch{BaseURL: strPtr(same)}, "root"); err != nil {
				t.Errorf("%s: %v", same, err)
			}
		}
		if k, err := r.store.OpenKey(bg, p.ID); err != nil || k != liveKey {
			t.Errorf("the key after a change of path = %q, %v", k, err)
		}
		// A private provider may move and drop its key, which then goes nowhere.
		got, err := r.store.UpdateProvider(bg, p.ID, ProviderPatch{BaseURL: strPtr("http://10.0.0.9/v1"), AllowPrivate: &on, APIKey: &empty}, "root")
		if err != nil || got.KeySet || got.KeyHint != "" {
			t.Fatalf("move and clear = %+v, %v", got, err)
		}
	})
}

func TestAKeyReplacedDuringARotationIsNotPutBack(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		p := mustProvider(t, r, "main", KindOpenAI)
		next, _ := newSealer(t.T, r.key)
		rotating, err := NewStore(r.db, next, r.acc)
		if err != nil {
			t.Fatal(err)
		}
		const replacement = "sk-live-REPLACEMENT-0000-1111-2222"
		wait := func() {}
		var updateErr error
		onceAfterRead(t.T, r.db, "gateway_providers", func() {
			wait = beside(func() {
				_, updateErr = rotating.UpdateProvider(bg, p.ID, ProviderPatch{APIKey: strPtr(replacement)}, "root")
			})
		})
		if _, err := rotating.RotateKeys(bg, "cli"); err != nil {
			t.Fatal(err)
		}
		wait()
		if updateErr != nil {
			t.Fatal(updateErr)
		}
		if k, err := rotating.OpenKey(bg, p.ID); err != nil || k != replacement {
			t.Errorf("after the rotation the key is %q (%v), want the replacement", k, err)
		}
	})
}

func TestAProviderTurnedOffDuringAnotherChangeStaysOff(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		p := mustProvider(t, r, "main", KindOpenAI)
		off := false
		wait := func() {}
		var offErr error
		onceAfterRead(t.T, r.db, "gateway_providers", func() {
			wait = beside(func() { _, offErr = r.store.UpdateProvider(bg, p.ID, ProviderPatch{Enabled: &off}, "root") })
		})
		if _, err := r.store.UpdateProvider(bg, p.ID, ProviderPatch{DefaultPrice: defaultCard}, "root"); err != nil {
			t.Fatal(err)
		}
		wait()
		if offErr != nil {
			t.Fatal(offErr)
		}
		if ps, _ := r.store.Providers(bg); ps[0].Enabled || ps[0].DefaultPrice == nil {
			t.Errorf("one of two changes made at once was lost: %+v", ps[0])
		}
	})
}

func TestAKeyIsNeverSentToAnAddressItWasNotStoredWith(t *testing.T) {
	eachGateway(t, answers(10, 10, ""), cheap, func(t *databasetest.Sub, g *gwSite) {
		const replacement = "sk-live-FOR-THE-NEW-HOST-ONLY-9999"
		elsewhere := newUpstream(t, chatAnswer(1, 1, ""))
		// The administrator moves the provider after the call has found its route and before its key is used.
		var moveErr error
		onceAfterRead(t.T, g.rig.db, "gateway_people", func() {
			_, moveErr = g.rig.store.UpdateProvider(bg, 1, ProviderPatch{BaseURL: strPtr(elsewhere.URL + "/v1"), APIKey: strPtr(replacement)}, "root")
		})
		if code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", nil)); code != 200 {
			t.Fatalf("chat = %d %s", code, body)
		}
		if moveErr != nil {
			t.Fatal(moveErr)
		}
		if g.up.count() != 1 || g.up.auth[0] != "Bearer "+liveKey {
			t.Errorf("the old address was sent %q, want only the key it was stored with", g.up.auth)
		}
		if code, _, _ := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", nil)); code != 200 || elsewhere.count() != 1 || elsewhere.auth[0] != "Bearer "+replacement {
			t.Errorf("the next call: %d, the new address saw %q", code, elsewhere.auth)
		}
	})
}

func TestAPassThroughAliasTooLongForTheLedgerIsRefusedBeforeTheProviderIsCalled(t *testing.T) {
	eachGateway(t, answers(10, 10, ""), cheap, func(t *databasetest.Sub, g *gwSite) {
		if _, err := g.rig.store.CreateProvider(bg, NewProvider{Name: "gw", Kind: KindCustom, BaseURL: g.up.URL + "/v1", APIKey: liveKey, AllowPrivate: true,
			AllowAllModels: true, DefaultPrice: defaultCard}, "root"); err != nil {
			t.Fatal(err)
		}
		// The upstream name alone fits in 200 characters. With "gw/" before it, it does not.
		code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", map[string]any{"model": "gw/" + strings.Repeat("m", 198)}))
		if code != http.StatusBadRequest || !strings.Contains(body, "model_name_refused") {
			t.Errorf("an alias of 201 characters = %d %s", code, body)
		}
		if g.up.count() != 0 || count(t, g.rig, "gateway_holds") != 0 {
			t.Errorf("the provider was called %d times for a call the ledger cannot record", g.up.count())
		}
		if code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", map[string]any{"model": "gw/" + strings.Repeat("m", 197)})); code != 200 {
			t.Errorf("an alias of 200 characters = %d %s", code, body)
		}
		if n := count(t, g.rig, "gateway_ledger"); n != 1 {
			t.Errorf("%d ledger rows, want the call that fits", n)
		}
	})
}

func TestAPassThroughModelNameMayNotTurnOnAPaidPlugin(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		openProvider(t, r, "or", KindOpenRouter, defaultCard, nil)
		for _, name := range []string{"openai/gpt-4o:online", "openai/gpt-4o:ONLINE", "openai/gpt-4o:free:online", "openai/gpt-4o:online:free", "openai/gpt-4o:nitro",
			"openai/gpt-4o:floor", "openai/gpt-4o:exacto", "openai/gpt-4o:", "openai/gpt-4o: online", "@preset/research", "openai/gpt-4o@Preset/research"} {
			if _, err := r.store.Resolve(bg, "or/"+name); !errors.Is(err, ErrModelName) {
				t.Errorf("%s: err = %v, want ErrModelName", name, err)
			}
		}
		for _, name := range []string{"openai/gpt-4o", "qwen/qwen3.8-27b:free", "acme/model:extended"} {
			if _, err := r.store.Resolve(bg, "or/"+name); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
	})
}

func TestInlineMediaReservesItsCeilingAndNotItsByteCount(t *testing.T) {
	c := &Component{}
	price := Card{Input: 1}
	estimate := func(content string) Money {
		raw := `{"model":"m","messages":[{"role":"user","content":` + content + `}]}`
		return c.estimate(&call{kind: "chat", route: Route{Kind: KindOpenAI, Price: price}, body: body(t, raw), raw: []byte(raw)})
	}
	plain := estimate(`"hello"`)
	for kind, part := range map[string]string{
		"image_url":   `{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBORw0KGgo="}}`,
		"input_audio": `{"type":"input_audio","input_audio":{"data":"UklGRg==","format":"wav"}}`,
		"file":        `{"type":"file","file":{"filename":"a.pdf","file_data":"data:application/pdf;base64,JVBERi0="}}`,
	} {
		one, two := estimate(`[`+part+`]`), estimate(`[`+part+`,`+part+`]`)
		if got := one - plain; got < 1600 {
			t.Errorf("a tiny %s reserves %d tokens more than text, want at least 1600", kind, got)
		}
		if two-one < Money(partTokens[kind]) {
			t.Errorf("a second %s adds %d, want its own ceiling of %d", kind, two-one, partTokens[kind])
		}
	}
	for kind := range partKeys {
		if kind != "text" && partTokens[kind] == 0 {
			t.Errorf("a %s part is let through and reserves nothing beyond its bytes", kind)
		}
	}
}

func TestAnEmbeddingsInputThatIsNotTextOrTokensIsRefused(t *testing.T) {
	check := func(input string) *ErrBody {
		_, err := CheckBody("embeddings", body(t, `{"model":"m","input":`+input+`}`))
		return err
	}
	for _, ok := range []string{`"a"`, `["a","b"]`, `[1,2,0]`, `[[1,2],[3]]`, `[]`} {
		if err := check(ok); err != nil {
			t.Errorf("%s was refused: %v", ok, err)
		}
	}
	for _, bad := range []string{`{"image":"https://x.example/a.png"}`, `[{"image_url":{"url":"https://x.example/a.png"}}]`, `[{"type":"text","text":"a"}]`,
		`["a",{"image":"x"}]`, `["a",1]`, `[1.5]`, `[-1]`, `[null]`, `[[1,"a"]]`, `[["a"]]`, `[[[1]]]`, `null`, `7`, `true`} {
		if err := check(bad); err == nil {
			t.Errorf("%s was let through", bad)
		}
	}
	if _, err := CheckBody("embeddings", body(t, `{"model":"m"}`)); err == nil {
		t.Error("a request with no input was let through")
	}
}

func TestAnOutputLimitTheProviderKindDoesNotHonourIsNotTrustedForTheReservation(t *testing.T) {
	ceiling := func(kind Kind, js string) int {
		return outputCeiling(&call{route: Route{Kind: kind, MaxOutputTokens: 4096}, body: body(t, js)})
	}
	for _, tc := range []struct {
		kind Kind
		js   string
		want int
	}{
		{KindCustom, `{"max_completion_tokens":10}`, 4096},
		{KindCustom, `{"max_completion_tokens":10,"max_tokens":null}`, 4096},
		{KindCustom, `{"max_completion_tokens":9000}`, 9000},
		{KindCustom, `{"max_tokens":10}`, 10},
		{KindOpenAI, `{"max_completion_tokens":10}`, 10},
		{KindDeepSeek, `{"max_completion_tokens":10}`, 10}, // renamed on the way out, below
	} {
		if got := ceiling(tc.kind, tc.js); got != tc.want {
			t.Errorf("%s %s is held at %d tokens, want %d", tc.kind, tc.js, got, tc.want)
		}
	}
	// Every kind whose limit is trusted under either name is sent the one it obeys.
	for _, kind := range Kinds() {
		obeyed := outputLimitField(kind)
		if obeyed == "" || kind == KindCustom {
			continue
		}
		for _, asked := range []string{maxTokensField, maxCompletionField} {
			c := &Component{}
			req, err := c.upstreamRequest(bg, &call{kind: "chat", route: Route{Kind: kind, BaseURL: "https://x.example"}, body: body(t, `{"`+asked+`":10}`)}, "")
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := io.ReadAll(req.Body)
			var sent map[string]json.RawMessage
			if err := json.Unmarshal(raw, &sent); err != nil || string(sent[obeyed]) != "10" {
				t.Errorf("%s asked with %s was sent %s, want its limit in %s", kind, asked, raw, obeyed)
			}
		}
	}
}

func TestACallThatSettlesWhileTheBudgetIsSummedIsNeverMissed(t *testing.T) {
	for name, sum := range map[string]func(db *gorm.DB, start, now time.Time) (Money, Money, error){
		"one person": func(db *gorm.DB, start, now time.Time) (Money, Money, error) {
			return sumSpend(db, ScopePerson, "ana", start, now)
		},
		"the most one has used": mostByOnePerson,
	} {
		t.Run(name, func(t *testing.T) {
			eachRig(t, func(t *databasetest.Sub, r *rig) {
				hold, _ := reserve(t, r, "ana", 500)
				settled := false
				between := func(tx *gorm.DB) {
					if settled {
						return
					}
					settled = true
					if err := r.store.Settle(bg, hold, Call{Subject: "ana", Provider: "p", Model: "m", Cost: 500, PriceSource: SourceAdmin}); err != nil {
						t.Error(err)
					}
				}
				if err := r.db.Callback().Row().After("gorm:row").Register("test:settle", between); err != nil {
					t.Fatal(err)
				}
				now := time.Now().UTC()
				spent, held, err := sum(r.db.WithContext(bg), now.Add(-time.Hour), now)
				if err != nil || !settled {
					t.Fatalf("settled = %t, err = %v", settled, err)
				}
				if spent+held < 500 {
					t.Errorf("spent %d and held %d: a call of 500 that settled between the two reads is in neither", spent, held)
				}
			})
		})
	}
}

// workloadSite is a gateway that lets any ref of one repository in by one rule, and a repository of
// its own in by another.
func workloadSite(t *databasetest.Sub, r *rig, up *upstream) func(sub, method, path, body string) (int, string) {
	t.Helper()
	idp := newTestGatewayIDP(t.T)
	auth := server.NewOIDCAuthorizer(server.NewOIDCVerifier("https://issuer.test", "np.example.com", idp.srv.URL, nil), []server.OIDCRule{
		mustGatewayOIDCRule(t.T, "gateway:use:repo:acme/app:*"),
		mustGatewayOIDCRule(t.T, "gateway:use:repo:acme/other:*"),
	})
	srv, err := server.New(server.Config{DB: r.db, Components: []server.Component{NewComponent(r.store, r.acc).WithOIDC(auth)}, Rules: r.acc, Audit: r.acc})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	p, err := r.store.CreateProvider(bg, NewProvider{Name: "local", Kind: KindCustom, BaseURL: up.URL + "/v1", APIKey: liveKey, AllowPrivate: true}, "root")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.CreateModel(bg, NewModel{ProviderID: p.ID, Alias: gatewayModel, UpstreamModel: "fake", Enabled: true, Price: &Card{Output: 1000}}, "root"); err != nil {
		t.Fatal(err)
	}
	return func(sub, method, path, body string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+idp.sign(t.T, sub, "np.example.com"))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		out, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(out)
	}
}

func TestTwoBranchesOfOneRepositoryShareOneDefaultBudget(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		send := workloadSite(t, r, newUpstream(t, chatAnswer(0, 40, "")))
		setBudget(t, r, ScopeDefault, "", WindowDay, 0.10)
		// 40 tokens at $1000 a million are $0.04, so two calls fit in $0.10 and three do not.
		call := `{"model":"` + gatewayModel + `","messages":[{"role":"user","content":"x"}],"max_tokens":40}`
		const chat = "/v1/gateway/chat/completions"
		for _, branch := range []string{"one", "two"} {
			if code, body := send("repo:acme/app:ref:refs/heads/"+branch, "POST", chat, call); code != 200 {
				t.Fatalf("branch %s = %d %s", branch, code, body)
			}
		}
		if code, body := send("repo:acme/app:ref:refs/heads/three", "POST", chat, call); code != StatusOverBudget {
			t.Errorf("a third branch = %d %s, want it to find the budget spent", code, body)
		}
		if code, body := send("repo:acme/other:ref:refs/heads/one", "POST", chat, call); code != 200 {
			t.Errorf("a repository let in by another rule = %d %s, want its own budget", code, body)
		}
		// The ledger still says which branch it was.
		rep, err := r.store.UsageReport(bg, time.Now().Add(-time.Hour), time.Now().Add(time.Hour), "oidc:repo:acme/app:ref:refs/heads/one")
		if err != nil || rep.Calls != 1 {
			t.Errorf("usage of the first branch = %+v, %v", rep, err)
		}
		bs, err := r.store.Budgets(bg)
		if err != nil || bs[0].SpentUSD != 0.08 {
			t.Errorf("the default budget shows %+v (%v), want the $0.08 the two branches spent between them", bs, err)
		}

		// A budget that names one branch is that branch's own.
		setBudget(t, r, ScopePerson, "oidc:repo:acme/app:ref:refs/heads/main", WindowDay, 1)
		if code, body := send("repo:acme/app:ref:refs/heads/main", "POST", chat, call); code != 200 {
			t.Errorf("a branch with a budget of its own = %d %s", code, body)
		}
	})
}

func TestBranchesOfOneRepositoryShareTheirOpenRequestsAndTheRaiseTheyGet(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		send := workloadSite(t, r, newUpstream(t, chatAnswer(0, 60, "")))
		setBudget(t, r, ScopeDefault, "", WindowDay, 0.01)
		ask := func(branch string) (int, string) {
			return send("repo:acme/app:ref:refs/heads/"+branch, "POST", "/v1/gateway/requests", `{"window":"day","want_usd":1,"note":"n"}`)
		}
		for i := range MaxOpenRequests {
			if code, body := ask(fmt.Sprintf("b%d", i)); code != http.StatusCreated {
				t.Fatalf("request %d = %d %s", i, code, body)
			}
		}
		if code, body := ask("one-more"); code != http.StatusConflict {
			t.Errorf("a new branch past the limit = %d %s, want 409", code, body)
		}
		if _, body := send("repo:acme/app:ref:refs/heads/new", "GET", "/v1/gateway/requests", ""); strings.Count(body, `"wanted_usd"`) != MaxOpenRequests {
			t.Errorf("a branch is not shown the requests it is limited by: %s", body)
		}
		rs, err := r.store.Requests(bg, StatusPending)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.store.Decide(bg, rs[0].ID, Decision{Approve: true, Add: 1_000_000, ExpiresAt: time.Now().Add(time.Hour)}, "root"); err != nil {
			t.Fatal(err)
		}
		call := `{"model":"` + gatewayModel + `","messages":[{"role":"user","content":"x"}],"max_tokens":60}`
		if code, body := send("repo:acme/app:ref:refs/heads/new", "POST", "/v1/gateway/chat/completions", call); code != 200 {
			t.Errorf("after the raise = %d %s, want the budget the branch is held to lifted", code, body)
		}
		var by []string
		for _, e := range events(t, r) {
			if e.Action == "gateway.request.create" {
				by = append(by, e.Actor)
			}
		}
		if len(by) != MaxOpenRequests || !strings.Contains(strings.Join(by, " "), "refs/heads/b0") {
			t.Errorf("the audit trail names %v, want the branch that asked", by)
		}
	})
}
