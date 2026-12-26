package llm

import (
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

	"github.com/nitpick-oss/nitpick/internal/config"
	llms "github.com/nocturnium/llm-go-sdk/v6"
)

// fakeGateway records what a model call sent and answers as told.
type fakeGateway struct {
	*httptest.Server
	mu     sync.Mutex
	hits   atomic.Int32
	auth   []string
	paths  []string
	bodies []map[string]any
}

func newFakeGateway(t *testing.T, answer func(w http.ResponseWriter, r *http.Request)) *fakeGateway {
	t.Helper()
	g := &fakeGateway{}
	g.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		g.hits.Add(1)
		g.mu.Lock()
		g.auth = append(g.auth, r.Header.Get("Authorization"))
		g.paths = append(g.paths, r.URL.Path)
		g.bodies = append(g.bodies, body)
		g.mu.Unlock()
		r.Body = io.NopCloser(strings.NewReader(string(raw)))
		answer(w, r)
	}))
	t.Cleanup(g.Close)
	return g
}

// okAnswer answers a stream when it is asked for one, as the gateway does, and a plain body when not. The
// final usage chunk carries the cost the gateway charged.
func okAnswer(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	if strings.Contains(string(raw), `"stream":true`) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"id\":\"c1\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"hel\"}}]}\n\n" +
			"data: {\"id\":\"c1\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"lo\"},\"finish_reason\":\"stop\"}]}\n\n" +
			"data: {\"id\":\"c1\",\"model\":\"m\",\"choices\":[],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":3,\"total_tokens\":8,\"cost\":0.0042}}\n\n" +
			"data: [DONE]\n\n"))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"id":"c1","object":"chat.completion","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":3,"total_tokens":8,"cost":0.0042}}`))
}

func generate(ctx context.Context, t *testing.T, spec config.ModelSpec) (*llms.Response, error) {
	t.Helper()
	c, err := BuildContext(ctx, spec)
	if err != nil {
		return nil, err
	}
	return c.LLM.GenerateContent(ctx, []llms.Message{{Role: llms.RoleUser, Content: "hi"}})
}

func routeTo(g *fakeGateway, token string) GatewayRoute {
	return GatewayRoute{Server: g.URL, Token: token}
}

func TestARoutedModelCallsTheGatewayWithTheSignInTokenAndTheAlias(t *testing.T) {
	g := newFakeGateway(t, okAnswer)
	t.Setenv("OPENROUTER_API_KEY", "sk-or-the-persons-own-key")
	t.Setenv("OPENAI_API_KEY", "sk-the-persons-openai-key")
	t.Setenv("LLM_API_KEY", "sk-generic")
	ctx := WithGateway(t.Context(), routeTo(g, "npt_signin_token"))

	resp, err := generate(ctx, t, config.ModelSpec{Provider: "openrouter", Model: "anthropic/claude-sonnet-4"})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Content != "hello" || g.hits.Load() != 1 {
		t.Fatalf("response %q after %d calls", resp.Content, g.hits.Load())
	}
	if g.paths[0] != "/v1/gateway/chat/completions" {
		t.Errorf("path = %s, want the gateway's", g.paths[0])
	}
	if g.auth[0] != "Bearer npt_signin_token" {
		t.Errorf("authorization = %q, want only the sign-in token: a vendor key must never reach the server", g.auth[0])
	}
	if g.bodies[0]["model"] != "openrouter:anthropic/claude-sonnet-4" {
		t.Errorf("model = %v, want the gateway alias provider:model", g.bodies[0]["model"])
	}
}

func TestARoutedClientKeepsTheSpecTheOptionsAndTheCostReportKeyOn(t *testing.T) {
	g := newFakeGateway(t, okAnswer)
	ctx := WithGateway(t.Context(), routeTo(g, "npt_x"))
	c, err := BuildContext(ctx, config.ModelSpec{Provider: "openrouter", Model: "vendor/model"})
	if err != nil {
		t.Fatal(err)
	}
	if c.Spec.Provider != "openrouter" || c.Spec.Model != "vendor/model" {
		t.Errorf("spec = %+v: the three branches keyed on the provider name would stop seeing an OpenRouter model", c.Spec)
	}
}

func TestASpecWithItsOwnCredentialOrAddressIsNotTakenOverByTheGateway(t *testing.T) {
	gate := newFakeGateway(t, okAnswer)
	own := newFakeGateway(t, okAnswer)
	t.Setenv("MY_KEY", "sk-mine")
	ctx := WithGateway(t.Context(), routeTo(gate, "npt_x"))
	for name, spec := range map[string]config.ModelSpec{
		"an api_key_env":       {Provider: "openai", Model: "m", BaseURL: own.URL, APIKeyEnv: "MY_KEY", AllowPrivateEndpoint: true},
		"a credential_command": {Provider: "openai", Model: "m", BaseURL: own.URL, CredentialCommand: []string{"printf", "sk-cmd"}, AllowPrivateEndpoint: true},
		"only a base_url":      {Provider: "openai", Model: "m", BaseURL: own.URL, APIKeyEnv: "MY_KEY", AllowPrivateEndpoint: true},
	} {
		own.hits.Store(0)
		if _, err := generate(ctx, t, spec); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if own.hits.Load() != 1 {
			t.Errorf("%s: the person's own endpoint saw %d calls, want 1", name, own.hits.Load())
		}
	}
	if gate.hits.Load() != 0 {
		t.Errorf("the gateway took over %d calls of specs that name their own credential", gate.hits.Load())
	}
}

func TestACredentialOnlySpecIsStillRoutedBecauseItNamesNoAddress(t *testing.T) {
	// A spec with no credential field and no address is the common case, and the one the
	// administrator means to bring under the caps.
	if carriesOwnCredential(config.ModelSpec{Provider: "openai", Model: "m"}) {
		t.Error("a plain spec was taken for one with its own credential")
	}
	for _, spec := range []config.ModelSpec{{APIKeyEnv: "X"}, {APIKeyKeyring: "a/b"}, {CredentialCommand: []string{"x"}}, {BaseURL: "https://x"}} {
		if !carriesOwnCredential(spec) {
			t.Errorf("%+v was not taken for one with its own credential", spec)
		}
	}
}

func TestTheNitpickProviderWithNoSignInFailsWithWhatToDoAndSendsNothing(t *testing.T) {
	g := newFakeGateway(t, okAnswer)
	_, err := BuildContext(t.Context(), config.ModelSpec{Provider: "nitpick", Model: "openai:gpt-4o"})
	if !errors.Is(err, ErrNoGateway) {
		t.Fatalf("err = %v, want ErrNoGateway", err)
	}
	if g.hits.Load() != 0 {
		t.Error("something was sent")
	}
	ctx := WithGateway(t.Context(), routeTo(g, "npt_x"))
	if _, err := generate(ctx, t, config.ModelSpec{Provider: "nitpick", Model: "openai:gpt-4o"}); err != nil {
		t.Fatal(err)
	}
	if g.bodies[0]["model"] != "openai:gpt-4o" {
		t.Errorf("model = %v: the nitpick provider's model is already an alias", g.bodies[0]["model"])
	}
}

func TestAnIncompleteRouteIsNotARoute(t *testing.T) {
	for name, r := range map[string]GatewayRoute{"no token": {Server: "https://s"}, "no server": {Token: "npt_x"}, "neither": {}} {
		if _, ok := gatewayFrom(WithGateway(t.Context(), r)); ok {
			t.Errorf("%s was taken for a route", name)
		}
	}
	if _, ok := gatewayFrom(t.Context()); ok {
		t.Error("an empty context carries a route")
	}
}

func TestTheAliasOfAModelIsProviderColonModelLowerCased(t *testing.T) {
	for _, c := range []struct{ provider, model, want string }{
		{"openrouter", "anthropic/claude-sonnet-4", "openrouter:anthropic/claude-sonnet-4"},
		{"OpenAI", "gpt-4o", "openai:gpt-4o"},
		{" groq ", " llama-3 ", "groq:llama-3"},
		{"nitpick", "openai:gpt-4o", "openai:gpt-4o"},
	} {
		if got := GatewayAlias(c.provider, c.model); got != c.want {
			t.Errorf("GatewayAlias(%q, %q) = %q, want %q", c.provider, c.model, got, c.want)
		}
	}
}

func TestABudgetRefusalIsNotRetriedAndIsClassifiedWithTheServersOwnWords(t *testing.T) {
	const words = "your day budget is $10.00, $9.50 is spent or reserved and $0.50 is left; this request may cost up to $1.00. It resets at 2026-12-10 00:00 UTC. Ask an administrator for more with `nitpick gateway request`"
	g := newFakeGateway(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusPaymentRequired)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": words, "type": "insufficient_quota", "code": "budget_exceeded"}})
	})
	ctx := WithGateway(t.Context(), routeTo(g, "npt_x"))
	_, err := generate(ctx, t, config.ModelSpec{Provider: "openai", Model: "gpt-4o"})
	if err == nil {
		t.Fatal("a refused request succeeded")
	}
	if g.hits.Load() != 1 {
		t.Errorf("the SDK made %d requests for a budget refusal, want 1: retrying a spent cap only repeats the refusal", g.hits.Load())
	}
	var api *llms.APIError
	if !errors.As(err, &api) || api.IsRetryable() {
		t.Errorf("err = %v, want an APIError the SDK does not call retryable", err)
	}
	refusal, ok := AsBudgetRefusal(err)
	if !ok || refusal.Message != words {
		t.Fatalf("AsBudgetRefusal = %+v %v, want the server's words", refusal, ok)
	}
	if !strings.Contains(refusal.Error(), words) {
		t.Errorf("the refusal's text %q does not carry the server's words", refusal.Error())
	}
}

func TestOnlyABudgetRefusalIsTakenForOne(t *testing.T) {
	for name, status := range map[string]struct {
		code, kind string
		status     int
	}{
		"a rate limit":        {"rate_limit_exceeded", "rate_limit_error", 429},
		"a provider quota":    {"insufficient_quota", "insufficient_quota", 402},
		"a bad token":         {"invalid_token", "authentication_error", 401},
		"a budget at 400":     {"budget_exceeded", "insufficient_quota", 400},
		"a model that is off": {"model_off", "invalid_request_error", 403},
	} {
		g := newFakeGateway(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status.status)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": "x", "type": status.kind, "code": status.code}})
		})
		ctx := WithGateway(t.Context(), routeTo(g, "npt_x"))
		spec := config.ModelSpec{Provider: "openai", Model: "gpt-4o", MaxRetries: ptr(0)}
		if _, err := generate(ctx, t, spec); err == nil {
			t.Errorf("%s: no error", name)
		} else if _, ok := AsBudgetRefusal(err); ok {
			t.Errorf("%s was taken for a budget refusal", name)
		}
	}
	if _, ok := AsBudgetRefusal(errors.New("402")); ok {
		t.Error("a plain error was taken for a budget refusal")
	}
	if _, ok := AsBudgetRefusal(nil); ok {
		t.Error("nil was taken for a budget refusal")
	}
}

func ptr[T any](v T) *T { return &v }

func TestTheCacheOfARoutedModelIsKeyedOnTheServerAndNotOnTheToken(t *testing.T) {
	spec := config.ModelSpec{Provider: "openrouter", Model: "m"}
	a := GatewayRoute{Server: "https://np.example.com", Token: "npt_first_signin"}
	b := GatewayRoute{Server: "https://np.example.com", Token: "npt_second_signin"}
	other := GatewayRoute{Server: "https://other.example.com", Token: "npt_first_signin"}
	ns := func(r GatewayRoute) string {
		n, err := replayNamespace(spec, gatewayCacheConfig(spec, r))
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if ns(a) != ns(b) {
		t.Error("a new sign-in emptied the response cache")
	}
	if ns(a) == ns(other) {
		t.Error("two servers share a response cache")
	}
	direct, _ := replayNamespace(spec, llms.Config{BaseURL: openRouterBaseURL, APIKey: "sk-or-x"})
	if ns(a) == direct {
		t.Error("a routed call and a direct one share a cache: the answers are not the same thing")
	}
}

func TestAHTTPServerIsReachedOnlyWhenTheAddressIsPlainHTTP(t *testing.T) {
	if !gatewayConfig(config.ModelSpec{Provider: "openai", Model: "m"}, GatewayRoute{Server: "http://127.0.0.1:8080", Token: "t"}).AllowHTTP {
		t.Error("a loopback http server was refused")
	}
	if gatewayConfig(config.ModelSpec{Provider: "openai", Model: "m"}, GatewayRoute{Server: "https://np.example.com", Token: "t"}).AllowHTTP {
		t.Error("https server allowed plain http")
	}
}

func TestTheNitpickProviderRefusesToBuildWithoutAServerOrAToken(t *testing.T) {
	for name, cfg := range map[string]llms.Config{
		"nothing":   {},
		"no token":  {BaseURL: "https://np.example.com/v1/gateway"},
		"no server": {APIKey: "npt_x"},
	} {
		if _, err := llms.New(ProviderNitpick, cfg); !errors.Is(err, ErrNoGateway) {
			t.Errorf("%s: err = %v, want ErrNoGateway", name, err)
		}
	}
}

func TestARefusalAlreadyClassifiedIsStillOneAndWrappingDoesNotHideIt(t *testing.T) {
	r := &BudgetRefusal{Message: "x"}
	got, ok := AsBudgetRefusal(r)
	if !ok || got != r {
		t.Fatalf("AsBudgetRefusal(%v) = %v %v, want the same refusal", r, got, ok)
	}
	if got, ok := AsBudgetRefusal(fmt.Errorf("batch 1: %w", r)); !ok || got != r {
		t.Errorf("a wrapped refusal = %v %v, want it found", got, ok)
	}
	// A typed nil is no refusal, and a caller reads the message of whatever it is given.
	if got, ok := AsBudgetRefusal((*BudgetRefusal)(nil)); ok || got != nil {
		t.Errorf("a typed nil was taken for a refusal: %v %v", got, ok)
	}
}

func TestAsProviderBudgetErrorClassifiesUpstreamAndDirect402WithoutMatchingSpendCap(t *testing.T) {
	upstream := &llms.APIError{StatusCode: 402, Type: "insufficient_quota", Code: "provider_budget_exceeded", Message: "upstream out of credits"}
	got, ok := AsProviderBudgetError(upstream)
	if !ok || !got.Upstream || !strings.Contains(got.Error(), "out of budget") || !strings.Contains(got.Error(), "nitpick doctor -probe") {
		t.Fatalf("upstream 402 = %+v %v, want upstream ProviderBudgetError", got, ok)
	}
	if _, isCap := AsBudgetRefusal(upstream); isCap {
		t.Error("upstream 402 was mistaken for a personal spend cap")
	}

	direct := &llms.APIError{StatusCode: 402, Type: "insufficient_quota", Code: "insufficient_quota", Message: "insufficient credits"}
	got, ok = AsProviderBudgetError(direct)
	if !ok || got.Upstream || !strings.Contains(got.Error(), "insufficient credits") {
		t.Fatalf("direct 402 = %+v %v, want direct ProviderBudgetError", got, ok)
	}

	spendCap := &llms.APIError{StatusCode: 402, Type: "insufficient_quota", Code: "budget_exceeded", Message: "over your day cap"}
	if got, ok := AsProviderBudgetError(spendCap); ok || got != nil {
		t.Errorf("spend cap 402 matched AsProviderBudgetError: %+v", got)
	}

	for name, err := range map[string]error{
		"nil":       nil,
		"typed nil": (*ProviderBudgetError)(nil),
		"401":       &llms.APIError{StatusCode: 401, Code: "invalid_token"},
		"502":       &llms.APIError{StatusCode: 502, Code: "provider_refused"},
	} {
		if got, ok := AsProviderBudgetError(err); ok || got != nil {
			t.Errorf("%s matched AsProviderBudgetError: %+v", name, got)
		}
	}

	wrapped := fmt.Errorf("batch 1: %w", &ProviderBudgetError{Upstream: true, Message: "out"})
	if got, ok := AsProviderBudgetError(wrapped); !ok || !got.Upstream {
		t.Errorf("wrapped ProviderBudgetError = %+v %v, want match", got, ok)
	}
}

func TestAModelOfALocalProviderIsNotTakenOverByTheGateway(t *testing.T) {
	g := newFakeGateway(t, okAnswer)
	ctx := WithGateway(t.Context(), routeTo(g, "npt_x"))
	for _, provider := range []string{"ollama", "llamacpp", "Ollama", " llamacpp "} {
		spec := config.ModelSpec{Provider: provider, Model: "llama3"}
		if !carriesOwnCredential(spec) {
			t.Errorf("%q was not taken for the person's own arrangement", provider)
		}
		if _, routed, err := routeFor(ctx, spec); routed || err != nil {
			t.Errorf("%q was routed through the gateway (routed=%v err=%v): the server cannot reach this machine", provider, routed, err)
		}
	}
	// A hosted provider is, and so is the nitpick provider naming an alias for a local model.
	if _, routed, _ := routeFor(ctx, config.ModelSpec{Provider: "openai", Model: "m"}); !routed {
		t.Error("a hosted provider was not routed")
	}
	if _, routed, _ := routeFor(ctx, config.ModelSpec{Provider: "nitpick", Model: "ollama:llama3"}); !routed {
		t.Error("the nitpick provider was not routed")
	}
}

func TestPlainHTTPIsAllowedOnlyToThisMachine(t *testing.T) {
	for server, want := range map[string]bool{
		"http://127.0.0.1:8484":        true,
		"http://localhost:8484":        true,
		"http://LOCALHOST":             true,
		"http://[::1]:8484":            true,
		"http://np.example.com":        false,
		"http://10.0.0.5":              false,
		"http://127.0.0.1.example.com": false,
		"http://localhost.example.com": false,
		"https://127.0.0.1:8484":       false,
		"https://np.example.com":       false,
		"":                             false,
		"not a url":                    false,
		"ftp://127.0.0.1":              false,
	} {
		if got := plainHTTPToLoopback(server); got != want {
			t.Errorf("plainHTTPToLoopback(%q) = %v, want %v", server, got, want)
		}
		cfg := gatewayConfig(config.ModelSpec{Provider: "openai", Model: "m"}, GatewayRoute{Server: server, Token: "t"})
		if cfg.AllowHTTP != want {
			t.Errorf("AllowHTTP for %q = %v, want %v", server, cfg.AllowHTTP, want)
		}
	}
}

func TestGatewayRefusesCrossOriginCredentialRedirect(t *testing.T) {
	for _, dynamic := range []bool{false, true} {
		t.Run(fmt.Sprintf("dynamic=%t", dynamic), func(t *testing.T) {
			target := newFakeGateway(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "" {
					t.Error("off-origin gateway request carried Authorization")
				}
				okAnswer(w, r)
			})
			api := newFakeGateway(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer fixture" {
					t.Error("gateway API did not receive its credential")
				}
				http.Redirect(w, r, target.URL, http.StatusFound)
			})
			route := routeTo(api, "fixture")
			var minted atomic.Int32
			if dynamic {
				route.Token = ""
				route.TokenSource = func(context.Context) (string, error) {
					minted.Add(1)
					return "fixture", nil
				}
			}
			_, err := generate(WithGateway(t.Context(), route), t, config.ModelSpec{Provider: "openai", Model: "fixture"})
			if err == nil || !strings.Contains(err.Error(), "cross-origin gateway") {
				t.Fatalf("expected cross-origin gateway refusal, got %v", err)
			}
			if got := target.hits.Load(); got != 0 {
				t.Errorf("requests to other origin = %d, want 0", got)
			}
			if got := api.hits.Load(); got == 0 || (dynamic && minted.Load() != got) {
				t.Errorf("gateway requests = %d, mints = %d", got, minted.Load())
			}
		})
	}
}
