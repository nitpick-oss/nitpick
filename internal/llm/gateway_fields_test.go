package llm

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"sync"
	"testing"

	llms "github.com/nocturnium/llm-go-sdk/v6"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/server/gateway"
)

// A request body the client sends is held by the gateway to a list of fields, and a field the client
// sends that is not on it fails the review it belongs to, with a refusal the person cannot act on. This
// test drives the client through every option it has and holds each body it produces against the
// gateway's own check, so a new option cannot be added without the list learning it.

type recorder struct {
	*httptest.Server
	mu     sync.Mutex
	bodies []map[string]json.RawMessage
	// unreadable holds a body the recorder could not parse. A body held to the check as an empty map
	// would pass it, so the tests read this and fail on any.
	unreadable []string
}

func newRecorder(t *testing.T) *recorder {
	t.Helper()
	r := &recorder{}
	r.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		raw, _ := io.ReadAll(req.Body)
		var body map[string]json.RawMessage
		parseErr := json.Unmarshal(raw, &body)
		r.mu.Lock()
		if parseErr != nil || body == nil {
			r.unreadable = append(r.unreadable, fmt.Sprintf("%.80s", raw))
		}
		r.bodies = append(r.bodies, body)
		r.mu.Unlock()
		stream := string(body["stream"]) == "true"
		if stream {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"{}\"}}]}\n\ndata: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":1}}\n\ndata: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"id":"x","object":"chat.completion","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"{}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	}))
	t.Cleanup(r.Close)
	return r
}

// unparsed returns the bodies the recorder could not read, which a test must find to be none.
func (r *recorder) unparsed() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.unreadable...)
}

func (r *recorder) take() []map[string]json.RawMessage {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.bodies
	r.bodies = nil
	return out
}

func f(v float64) *float64 { return &v }

// clientCall is one way of driving the client: a model spec and any options a stage adds to a call.
type clientCall struct {
	name  string
	spec  config.ModelSpec
	extra []llms.CallOption
}

func TestEverythingTheClientSendsIsOnTheGatewaysList(t *testing.T) {
	rec := newRecorder(t)
	ctx := WithGateway(t.Context(), GatewayRoute{Server: rec.URL, Token: "npt_x"})
	msgs := []llms.Message{{Role: llms.RoleUser, Content: "hi"}}
	tool := llms.Tool{Type: llms.ToolTypeFunction, Function: &llms.FunctionDefinition{Name: "submit", Description: "d", Parameters: json.RawMessage(`{"type":"object","properties":{}}`)}}

	// Every way the client's own options reach the body. The first part is the cross product of the
	// spec's settings, and the second the options a stage adds to a call.
	var calls []clientCall
	for _, provider := range []string{"openai", "openrouter", ProviderNitpick} {
		for _, reasoning := range []config.ReasoningLevel{"", config.ReasoningOff, "low", "medium", "high"} {
			for _, tier := range []string{"", "default", "flex", "priority"} {
				for _, pins := range [][]string{nil, {"acme"}} {
					for _, max := range []int{0, 100} {
						for _, temp := range []*float64{nil, f(0.2)} {
							spec := config.ModelSpec{Provider: provider, Model: "m", Reasoning: reasoning, ServiceTier: tier, Providers: pins, MaxTokens: max, Temperature: temp}
							calls = append(calls, clientCall{fmt.Sprintf("%s reasoning=%q tier=%q pins=%v max=%d temp=%v", provider, reasoning, tier, pins, max, temp != nil), spec, nil})
						}
					}
				}
			}
		}
	}
	// A user's own Extra is configuration for the provider, and the transport the gateway uses does not
	// put it in the body. It is driven here so that stays true.
	for _, provider := range []string{"openai", "openrouter", ProviderNitpick} {
		calls = append(calls, clientCall{provider + " with Extra", config.ModelSpec{Provider: provider, Model: "m", Extra: map[string]string{"anything": "at all", "api_version": "2025-01-01"}}, nil})
	}
	base := config.ModelSpec{Provider: "openrouter", Model: "m"}
	for name, extra := range map[string][]llms.CallOption{
		"tools, automatic choice": {llms.WithTools([]llms.Tool{tool}), llms.WithToolChoiceAuto()},
		"tools, a named tool":     {llms.WithTools([]llms.Tool{tool}), llms.WithToolChoiceTool("submit")},
		"tools, a required one":   {llms.WithTools([]llms.Tool{tool}), llms.WithToolChoiceRequired()},
		"a JSON schema":           {llms.WithJSONSchema("findings", json.RawMessage(`{"type":"object","properties":{}}`), true)},
		"JSON mode":               {llms.WithJSONMode()},
		"reasoning effort low":    {llms.WithReasoningEffort(llms.ReasoningEffortLow)},
		"an extra reasoning body": {llms.WithExtraBodyParam("reasoning", map[string]any{"effort": "low"})},
		"usage accounting":        {llms.WithExtraBodyParam("usage", map[string]any{"include": true})},
		"a price bound":           {llms.WithExtraBodyParam("provider", map[string]any{"require_parameters": true, "max_price": map[string]any{"prompt": 1, "completion": 2}})},
	} {
		calls = append(calls, clientCall{name, base, extra})
	}

	seen := map[string]bool{}
	for _, c := range calls {
		client, err := BuildContext(ctx, c.spec)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		opts := append(client.CallOptions(), c.extra...)
		if _, err := client.LLM.GenerateContent(ctx, msgs, opts...); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		for _, body := range rec.take() {
			for k := range body {
				seen[k] = true
			}
			if _, problem := gateway.CheckBody("chat", body); problem != nil {
				raw, _ := json.Marshal(body)
				t.Errorf("%s: the gateway would refuse what the client sent: %v\nbody: %s", c.name, problem, raw)
			}
		}
	}

	// A stream, as the client asks for one.
	client, err := BuildContext(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	ch, err := client.LLM.Stream(ctx, msgs, client.CallOptions()...)
	if err != nil {
		t.Fatal(err)
	}
	for range ch {
	}
	for _, body := range rec.take() {
		for k := range body {
			seen[k] = true
		}
		if _, problem := gateway.CheckBody("chat", body); problem != nil {
			t.Errorf("a stream: the gateway would refuse what the client sent: %v", problem)
		}
	}

	if bad := rec.unparsed(); len(bad) != 0 {
		t.Errorf("the recorder could not read %d bodies the client sent, and an unread body passes the check: %q", len(bad), bad)
	}
	// Rule 10: a test that sent nothing would pass. It must have seen the fields the options produce.
	var names []string
	for k := range seen {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, want := range []string{"model", "messages", "temperature", "max_tokens", "provider", "tools", "tool_choice", "response_format", "service_tier", "stream", "stream_options", "usage"} {
		if !seen[want] {
			t.Errorf("no body the test drove carried %q, so it did not test what it says; it saw %v", want, names)
		}
	}
	if len(calls) < 300 {
		t.Errorf("the test drove %d calls, want the whole cross product", len(calls))
	}
}

// The check is not so loose that anything passes: a field the client does not send is refused, and the
// refusal is the same one the gateway gives.
func TestAFieldTheClientDoesNotSendIsRefusedByTheSameCheck(t *testing.T) {
	_, problem := gateway.CheckBody("chat", map[string]json.RawMessage{"model": json.RawMessage(`"m"`), "plugins": json.RawMessage(`[]`)})
	if problem == nil {
		t.Fatal("plugins was accepted")
	}
}

// The purchase ledger adds its own routing bound and usage accounting to an OpenRouter request. It runs
// inside the response cache, so it is driven with both on.
func TestThePurchaseLedgersOptionsAreOnTheGatewaysList(t *testing.T) {
	rec := newRecorder(t)
	dir := t.TempDir()
	budget := PurchaseBudget{Version: 1, Limit: 1_000_000_000, Tariffs: map[string]PurchaseTariff{"openrouter/m": {Input: 1_000_000, Output: 1_000_000}}, Entries: map[string]PurchaseEntry{}}
	data, err := json.Marshal(budget)
	if err != nil {
		t.Fatal(err)
	}
	path := dir + "/budget.json"
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvPurchaseBudget, path)
	t.Setenv(EnvResponseCache, dir+"/cache")

	ctx := WithGateway(t.Context(), GatewayRoute{Server: rec.URL, Token: "npt_x"})
	client, err := BuildContext(ctx, config.ModelSpec{Provider: "openrouter", Model: "m", MaxTokens: 100})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.LLM.GenerateContent(ctx, []llms.Message{{Role: llms.RoleUser, Content: "bounded"}}, client.CallOptions()...); err != nil {
		t.Fatalf("a bounded request through the gateway: %v", err)
	}
	if bad := rec.unparsed(); len(bad) != 0 {
		t.Errorf("the recorder could not read a body: %q", bad)
	}
	bodies := rec.take()
	if len(bodies) != 1 {
		t.Fatalf("the gateway saw %d requests, want 1", len(bodies))
	}
	if _, problem := gateway.CheckBody("chat", bodies[0]); problem != nil {
		raw, _ := json.Marshal(bodies[0])
		t.Errorf("the gateway would refuse the purchase ledger's request: %v\nbody: %s", problem, raw)
	}
	// Rule 10: it must have carried what the ledger adds, or this tested a plain request.
	var provider map[string]json.RawMessage
	if err := json.Unmarshal(bodies[0]["provider"], &provider); err != nil || provider["max_price"] == nil {
		t.Errorf("the request carried no max_price: %s", bodies[0]["provider"])
	}
	if string(bodies[0]["usage"]) == "" {
		t.Error("the request carried no usage accounting")
	}
}
