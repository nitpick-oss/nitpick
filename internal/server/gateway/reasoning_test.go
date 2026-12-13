package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
)

func TestAdaptUpstreamBodyTranslatesReasoningByKind(t *testing.T) {
	marshal := func(t *testing.T, v map[string]any) map[string]json.RawMessage {
		t.Helper()
		out := make(map[string]json.RawMessage, len(v))
		for k, val := range v {
			raw, err := json.Marshal(val)
			if err != nil {
				t.Fatal(err)
			}
			out[k] = raw
		}
		return out
	}
	decode := func(t *testing.T, m map[string]json.RawMessage) map[string]any {
		t.Helper()
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]any
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	t.Run("openrouter thinking disabled becomes reasoning enabled false with require_parameters", func(t *testing.T) {
		body := marshal(t, map[string]any{
			"model":    "deepseek/deepseek-v4.1-flash",
			"thinking": map[string]any{"type": "disabled"},
		})
		adaptUpstreamBody(KindOpenRouter, body)
		got := decode(t, body)
		if _, hasThinking := got["thinking"]; hasThinking {
			t.Errorf("thinking was not removed: %v", got)
		}
		r, _ := got["reasoning"].(map[string]any)
		if r["enabled"] != false {
			t.Errorf("reasoning = %v, want {enabled:false}", got["reasoning"])
		}
		p, _ := got["provider"].(map[string]any)
		if p["require_parameters"] != true {
			t.Errorf("provider = %v, want {require_parameters:true}", got["provider"])
		}
	})

	t.Run("openrouter thinking enabled with budget maps to reasoning max_tokens and keeps pins", func(t *testing.T) {
		body := marshal(t, map[string]any{
			"thinking": map[string]any{"type": "enabled", "budget_tokens": 2048},
			"provider": map[string]any{"only": []string{"deepseek"}, "allow_fallbacks": false},
		})
		adaptUpstreamBody(KindOpenRouter, body)
		got := decode(t, body)
		r, _ := got["reasoning"].(map[string]any)
		if r["enabled"] != true || r["max_tokens"] != float64(2048) {
			t.Errorf("reasoning = %v, want {enabled:true max_tokens:2048}", got["reasoning"])
		}
		p, _ := got["provider"].(map[string]any)
		if p["require_parameters"] != true || p["allow_fallbacks"] != false {
			t.Errorf("provider = %v, want pins preserved with require_parameters:true", p)
		}
	})

	t.Run("openrouter reasoning_effort maps to reasoning.effort and respects explicit require_parameters false", func(t *testing.T) {
		body := marshal(t, map[string]any{
			"reasoning_effort": "low",
			"provider":         map[string]any{"require_parameters": false},
		})
		adaptUpstreamBody(KindOpenRouter, body)
		got := decode(t, body)
		if _, hasEffort := got["reasoning_effort"]; hasEffort {
			t.Errorf("reasoning_effort remained: %v", got)
		}
		r, _ := got["reasoning"].(map[string]any)
		if r["effort"] != "low" {
			t.Errorf("reasoning = %v, want {effort:low}", got["reasoning"])
		}
		p, _ := got["provider"].(map[string]any)
		if p["require_parameters"] != false {
			t.Errorf("provider = %v, want require_parameters=false preserved", p)
		}
	})

	t.Run("openrouter plain request does not gain provider routing", func(t *testing.T) {
		body := marshal(t, map[string]any{"model": "m", "messages": []any{}})
		adaptUpstreamBody(KindOpenRouter, body)
		got := decode(t, body)
		if _, hasProvider := got["provider"]; hasProvider {
			t.Errorf("plain request gained provider: %v", got["provider"])
		}
	})

	t.Run("openai strips thinking reasoning provider and promotes reasoning.effort", func(t *testing.T) {
		body := marshal(t, map[string]any{
			"thinking":  map[string]any{"type": "disabled"},
			"reasoning": map[string]any{"effort": "low"},
			"provider":  map[string]any{"require_parameters": true},
		})
		adaptUpstreamBody(KindOpenAI, body)
		got := decode(t, body)
		for _, forbidden := range []string{"thinking", "reasoning", "provider"} {
			if _, ok := got[forbidden]; ok {
				t.Errorf("%q remained for OpenAI: %v", forbidden, got)
			}
		}
		if got["reasoning_effort"] != "low" {
			t.Errorf("reasoning_effort = %v, want low", got["reasoning_effort"])
		}
	})

	t.Run("deepseek and zai translate reasoning toggle to thinking and drop provider", func(t *testing.T) {
		for _, kind := range []Kind{KindDeepSeek, KindZAI} {
			body := marshal(t, map[string]any{
				"reasoning": map[string]any{"enabled": false},
				"provider":  map[string]any{"require_parameters": true},
			})
			adaptUpstreamBody(kind, body)
			got := decode(t, body)
			th, _ := got["thinking"].(map[string]any)
			if th["type"] != "disabled" {
				t.Errorf("%s: thinking = %v, want {type:disabled}", kind, got["thinking"])
			}
			if _, ok := got["reasoning"]; ok {
				t.Errorf("%s: reasoning remained: %v", kind, got)
			}
			if _, ok := got["provider"]; ok {
				t.Errorf("%s: provider remained: %v", kind, got)
			}
		}
	})

	t.Run("custom upstream leaves fields untouched", func(t *testing.T) {
		body := marshal(t, map[string]any{"thinking": map[string]any{"type": "disabled"}})
		adaptUpstreamBody(KindCustom, body)
		got := decode(t, body)
		th, _ := got["thinking"].(map[string]any)
		if th["type"] != "disabled" {
			t.Errorf("thinking = %v, want preserved", got["thinking"])
		}
		if _, ok := got["reasoning"]; ok {
			t.Errorf("custom gained reasoning: %v", got)
		}
	})
}

func TestUpstreamRequestAppliesReasoningTranslationToChatNotEmbeddings(t *testing.T) {
	c := &Component{}
	cl := &call{
		kind:   "chat",
		stream: true,
		route:  Route{Kind: KindOpenRouter, BaseURL: "https://openrouter.ai/api/v1", UpstreamModel: "deepseek/deepseek-v4.1-flash"},
		body: map[string]json.RawMessage{
			"model":    json.RawMessage(`"deepseek-flash-latest"`),
			"stream":   json.RawMessage(`true`),
			"thinking": json.RawMessage(`{"type":"disabled"}`),
		},
	}
	req, err := c.upstreamRequest(context.Background(), cl, "k")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got["model"] != "deepseek/deepseek-v4.1-flash" {
		t.Errorf("model = %v, want deepseek/deepseek-v4.1-flash", got["model"])
	}
	if _, hasThinking := got["thinking"]; hasThinking {
		t.Errorf("thinking reached OpenRouter: %v", got)
	}
	r, _ := got["reasoning"].(map[string]any)
	if r["enabled"] != false {
		t.Errorf("reasoning = %v, want {enabled:false}", got["reasoning"])
	}
	p, _ := got["provider"].(map[string]any)
	if p["require_parameters"] != true {
		t.Errorf("provider = %v, want {require_parameters:true}", got["provider"])
	}
	// Verify cl.body was not mutated by upstreamRequest.
	if _, stillHasThinking := cl.body["thinking"]; !stillHasThinking {
		t.Error("upstreamRequest mutated caller body map")
	}

	emb := &call{
		kind:  "embeddings",
		route: Route{Kind: KindOpenRouter, BaseURL: "https://openrouter.ai/api/v1", UpstreamModel: "openai/text-embedding-3-small"},
		body: map[string]json.RawMessage{
			"model": json.RawMessage(`"emb"`),
			"input": json.RawMessage(`"hello"`),
		},
	}
	embReq, err := c.upstreamRequest(context.Background(), emb, "k")
	if err != nil {
		t.Fatal(err)
	}
	embRaw, err := io.ReadAll(embReq.Body)
	if err != nil {
		t.Fatal(err)
	}
	var embGot map[string]any
	if err := json.Unmarshal(embRaw, &embGot); err != nil {
		t.Fatal(err)
	}
	if _, hasProvider := embGot["provider"]; hasProvider {
		t.Errorf("embeddings request gained provider routing: %v", embGot)
	}
}

func registerKindModel(t *databasetest.Sub, g *gwSite, name string, kind Kind, alias string) {
	t.Helper()
	p, err := g.rig.store.CreateProvider(bg, NewProvider{
		Name: name, Kind: kind, BaseURL: g.up.URL + "/v1", APIKey: liveKey, AllowPrivate: true,
	}, "root")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.rig.store.CreateModel(bg, NewModel{
		ProviderID: p.ID, Alias: alias, UpstreamModel: "vendor/model", Enabled: true, Price: &Card{Input: 1, Output: 2},
	}, "root"); err != nil {
		t.Fatal(err)
	}
}

func lastUpstreamBody(t *databasetest.Sub, up *upstream) map[string]any {
	t.Helper()
	up.mu.Lock()
	defer up.mu.Unlock()
	if len(up.bodies) == 0 {
		t.Fatal("upstream received no request")
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(up.bodies[len(up.bodies)-1]), &got); err != nil {
		t.Fatalf("unmarshal upstream body: %v", err)
	}
	return got
}

func TestGatewayTranslatesReasoningOffForOpenRouterUpstreams(t *testing.T) {
	eachGateway(t, answers(10, 5, ""), cheap, func(t *databasetest.Sub, g *gwSite) {
		registerKindModel(t, g, "or", KindOpenRouter, "deepseek-flash")

		// A client calling a gateway alias sends the neutral thinking toggle
		// without knowing OpenRouter backs it.
		req := map[string]any{
			"model":    "deepseek-flash",
			"messages": []map[string]any{{"role": "user", "content": "hi"}},
			"thinking": map[string]any{"type": "disabled"},
		}
		code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, req)
		if code != http.StatusOK {
			t.Fatalf("status = %d %s", code, body)
		}
		sent := lastUpstreamBody(t, g.up)
		if _, hasThinking := sent["thinking"]; hasThinking {
			t.Errorf("thinking was forwarded to OpenRouter: %v", sent)
		}
		reasoning, ok := sent["reasoning"].(map[string]any)
		if !ok || reasoning["enabled"] != false {
			t.Errorf("reasoning = %v, want {enabled:false}", sent["reasoning"])
		}
		provider, ok := sent["provider"].(map[string]any)
		if !ok || provider["require_parameters"] != true {
			t.Errorf("provider = %v, want {require_parameters:true}", sent["provider"])
		}
	})
}

func TestGatewayTranslatesThinkingBudgetAndEffortForOpenRouter(t *testing.T) {
	eachGateway(t, answers(10, 5, ""), cheap, func(t *databasetest.Sub, g *gwSite) {
		registerKindModel(t, g, "or", KindOpenRouter, "or-model")

		// Enabled thinking with budget_tokens maps to reasoning.enabled + max_tokens.
		req := map[string]any{
			"model":    "or-model",
			"messages": []map[string]any{{"role": "user", "content": "hi"}},
			"thinking": map[string]any{"type": "enabled", "budget_tokens": 2048},
			"provider": map[string]any{"only": []string{"deepseek"}, "allow_fallbacks": false},
		}
		if code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, req); code != http.StatusOK {
			t.Fatalf("thinking enabled: %d %s", code, body)
		}
		sent := lastUpstreamBody(t, g.up)
		reasoning, _ := sent["reasoning"].(map[string]any)
		if reasoning["enabled"] != true || reasoning["max_tokens"] != float64(2048) {
			t.Errorf("reasoning = %v, want {enabled:true max_tokens:2048}", reasoning)
		}
		provider, _ := sent["provider"].(map[string]any)
		if provider["require_parameters"] != true || provider["allow_fallbacks"] != false {
			t.Errorf("provider = %v, want pins preserved with require_parameters:true", provider)
		}

		// reasoning_effort maps to reasoning.effort and honours explicit require_parameters:false.
		req2 := map[string]any{
			"model":            "or-model",
			"messages":         []map[string]any{{"role": "user", "content": "hi"}},
			"reasoning_effort": "low",
			"provider":         map[string]any{"require_parameters": false},
		}
		if code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, req2); code != http.StatusOK {
			t.Fatalf("reasoning_effort: %d %s", code, body)
		}
		sent2 := lastUpstreamBody(t, g.up)
		if _, hasEffort := sent2["reasoning_effort"]; hasEffort {
			t.Errorf("reasoning_effort was left beside reasoning: %v", sent2)
		}
		r2, _ := sent2["reasoning"].(map[string]any)
		if r2["effort"] != "low" {
			t.Errorf("reasoning = %v, want {effort:low}", r2)
		}
		p2, _ := sent2["provider"].(map[string]any)
		if p2["require_parameters"] != false {
			t.Errorf("explicit require_parameters=false was overwritten: %v", p2)
		}

		// A plain call without reasoning controls does not gain provider.require_parameters.
		req3 := map[string]any{
			"model":    "or-model",
			"messages": []map[string]any{{"role": "user", "content": "hi"}},
		}
		if code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, req3); code != http.StatusOK {
			t.Fatalf("plain: %d %s", code, body)
		}
		sent3 := lastUpstreamBody(t, g.up)
		if _, hasProvider := sent3["provider"]; hasProvider {
			t.Errorf("plain request gained provider routing: %v", sent3["provider"])
		}
	})
}

func TestGatewayStripsNonOpenAIReasoningFieldsForOpenAIUpstreams(t *testing.T) {
	eachGateway(t, answers(10, 5, ""), cheap, func(t *databasetest.Sub, g *gwSite) {
		registerKindModel(t, g, "oa", KindOpenAI, "oa-model")

		req := map[string]any{
			"model":     "oa-model",
			"messages":  []map[string]any{{"role": "user", "content": "hi"}},
			"thinking":  map[string]any{"type": "disabled"},
			"reasoning": map[string]any{"effort": "low"},
			"provider":  map[string]any{"require_parameters": true},
		}
		if code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, req); code != http.StatusOK {
			t.Fatalf("status = %d %s", code, body)
		}
		sent := lastUpstreamBody(t, g.up)
		for _, forbidden := range []string{"thinking", "reasoning", "provider"} {
			if _, ok := sent[forbidden]; ok {
				t.Errorf("%q reached OpenAI upstream: %v", forbidden, sent)
			}
		}
		if sent["reasoning_effort"] != "low" {
			t.Errorf("reasoning_effort = %v, want low", sent["reasoning_effort"])
		}
	})
}

func TestGatewayTranslatesReasoningToggleForDeepSeekAndZAIUpstreams(t *testing.T) {
	eachGateway(t, answers(10, 5, ""), cheap, func(t *databasetest.Sub, g *gwSite) {
		registerKindModel(t, g, "ds", KindDeepSeek, "ds-model")
		registerKindModel(t, g, "za", KindZAI, "za-model")

		for _, alias := range []string{"ds-model", "za-model"} {
			req := map[string]any{
				"model":     alias,
				"messages":  []map[string]any{{"role": "user", "content": "hi"}},
				"reasoning": map[string]any{"enabled": false},
				"provider":  map[string]any{"require_parameters": true},
			}
			if code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, req); code != http.StatusOK {
				t.Fatalf("%s: %d %s", alias, code, body)
			}
			sent := lastUpstreamBody(t, g.up)
			thinking, _ := sent["thinking"].(map[string]any)
			if thinking["type"] != "disabled" {
				t.Errorf("%s: thinking = %v, want {type:disabled}", alias, sent["thinking"])
			}
			if _, ok := sent["reasoning"]; ok {
				t.Errorf("%s: reasoning was forwarded: %v", alias, sent)
			}
			if _, ok := sent["provider"]; ok {
				t.Errorf("%s: provider was forwarded: %v", alias, sent)
			}
		}
	})
}

func TestGatewayLeavesCustomUpstreamReasoningFieldsUntouched(t *testing.T) {
	eachGateway(t, answers(10, 5, ""), cheap, func(t *databasetest.Sub, g *gwSite) {
		req := map[string]any{
			"model":    gatewayModel,
			"messages": []map[string]any{{"role": "user", "content": "hi"}},
			"thinking": map[string]any{"type": "disabled"},
		}
		if code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, req); code != http.StatusOK {
			t.Fatalf("status = %d %s", code, body)
		}
		sent := lastUpstreamBody(t, g.up)
		thinking, _ := sent["thinking"].(map[string]any)
		if thinking["type"] != "disabled" {
			t.Errorf("custom upstream thinking = %v, want preserved", sent["thinking"])
		}
		if _, ok := sent["reasoning"]; ok {
			t.Errorf("custom upstream gained reasoning: %v", sent["reasoning"])
		}
	})
}

func TestGatewayTranslatesReasoningOffForStreamingOpenRouterCalls(t *testing.T) {
	chunks := []string{`{"choices":[{"delta":{"content":"ok"}}]}`}
	usage := `{"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5}}`
	eachGateway(t, sseUpstream(chunks, usage), cheap, func(t *databasetest.Sub, g *gwSite) {
		registerKindModel(t, g, "or-stream", KindOpenRouter, "deepseek-stream")

		req := map[string]any{
			"model":    "deepseek-stream",
			"messages": []map[string]any{{"role": "user", "content": "hi"}},
			"stream":   true,
			"thinking": map[string]any{"type": "disabled"},
		}
		if code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, req); code != http.StatusOK {
			t.Fatalf("stream status = %d %s", code, body)
		}
		sent := lastUpstreamBody(t, g.up)
		if _, hasThinking := sent["thinking"]; hasThinking {
			t.Errorf("thinking reached streaming OpenRouter upstream: %v", sent)
		}
		reasoning, _ := sent["reasoning"].(map[string]any)
		if reasoning["enabled"] != false {
			t.Errorf("stream reasoning = %v, want {enabled:false}", sent["reasoning"])
		}
		provider, _ := sent["provider"].(map[string]any)
		if provider["require_parameters"] != true {
			t.Errorf("stream provider = %v, want {require_parameters:true}", sent["provider"])
		}
	})
}
