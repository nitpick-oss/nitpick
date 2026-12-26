package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/nitpick-oss/nitpick/internal/server"
)

// RoleUse is the only role a gateway token has. It allows model calls, a look at the person's own
// standing, and requests for more room.
const RoleUse server.Role = "use"

// Limits on what the gateway reads. A review of a large change is a large prompt, so the request
// bound is generous. The gateway holds a whole answer to read its usage, so that is bounded too.
const (
	maxRequestBody  = 16 << 20
	maxResponseBody = 32 << 20
	// DefaultOutputCeiling is the answer length a reservation assumes when neither the request nor
	// the model's record names one. It is never sent upstream. A longer answer settles above its
	// reservation, and the next request counts the difference.
	DefaultOutputCeiling = 32768
)

// callTimeout is how long one call to a provider may take. It is a variable so a test can shorten it.
var callTimeout = 10 * time.Minute

// SourceReported marks a cost the provider itself reported, as opposed to one worked out from a card.
const SourceReported = "reported"

// caller is who made a request: the token, and the person it speaks for.
type caller struct {
	TokenID uint
	Subject string
	// Shared is set for a workload identity. See Payer.
	Shared string
}

func (c caller) payer() Payer { return Payer{Subject: c.Subject, Shared: c.Shared} }

// maxGatewaySubjectLen matches the Subject column width on gateway budget and
// ledger tables so long OIDC subject claims never fail database inserts.
const maxGatewaySubjectLen = 200

// oidcSubject maps a verified OIDC sub claim, or the pattern of the rule that let it in, to a
// deterministic gateway subject bounded to maxGatewaySubjectLen bytes of valid UTF-8.
func oidcSubject(sub string) string {
	const prefix = "oidc:"
	full := prefix + sub
	if len(full) <= maxGatewaySubjectLen {
		return full
	}
	sum := sha256.Sum256([]byte(sub))
	digest := hex.EncodeToString(sum[:16])
	keep := maxGatewaySubjectLen - len(prefix) - 1 - len(digest)
	head := sub[:keep]
	// Step back across any partial trailing UTF-8 sequence so the truncated
	// prefix stays valid UTF-8 for strict MySQL/Postgres text columns.
	for len(head) > 0 && !utf8.ValidString(head) {
		head = head[:len(head)-1]
	}
	return prefix + head + "#" + digest
}

// authenticate reads the bearer token. When the token source cannot answer, the request is
// refused: a token that might be good is not let in. The source looks a token up by its hash.
func (c *Component) authenticate(r *http.Request) (caller, int, string) {
	secret, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || secret == "" || (c.tokens == nil && c.oidc == nil) {
		return caller{}, http.StatusUnauthorized, "send the token you signed in with, as a Bearer token"
	}
	if c.tokens != nil {
		sum := sha256.Sum256([]byte(secret))
		tok, found, err := c.tokens.LookupToken(r.Context(), "gateway", sum)
		if err != nil {
			c.store.fail("look up a gateway token", err)
			return caller{}, http.StatusServiceUnavailable, "the gateway could not check your token"
		}
		if found {
			if subtle.ConstantTimeCompare([]byte(tok.Role), []byte(RoleUse)) != 1 {
				return caller{}, http.StatusForbidden, "that token may not use the gateway"
			}
			if tok.Owner == "" {
				return caller{}, http.StatusForbidden, "that token has no owner to count its spend against"
			}
			return caller{TokenID: tok.ID, Subject: tok.Owner}, 0, ""
		}
	}
	if c.oidc != nil {
		if m, valid := c.oidc.AuthenticateRule(r.Context(), "gateway", secret); valid &&
			subtle.ConstantTimeCompare([]byte(m.Role), []byte(RoleUse)) == 1 {
			return caller{Subject: oidcSubject(m.Subject), Shared: oidcSubject(m.RulePattern)}, 0, ""
		}
	}
	return caller{}, http.StatusUnauthorized, "that token is not known here, or it has expired"
}

// openAIError writes an error in the shape an OpenAI-compatible client reads. The SDK classifies
// the gateway's refusals from it.
func openAIError(w http.ResponseWriter, status int, kind, code, msg string) {
	writeJSON(w, status, map[string]any{"error": map[string]any{"message": msg, "type": kind, "code": code}})
}

// StatusOverBudget is the status of a request refused for a cap. The SDK retries 429, which would
// repeat a refusal that waiting does not change. It does not retry 402.
const StatusOverBudget = http.StatusPaymentRequired

// usageBody is the part of an OpenAI-compatible usage object the gateway reads.
type usageBody struct {
	PromptTokens         int      `json:"prompt_tokens"`
	CompletionTokens     int      `json:"completion_tokens"`
	PromptCacheHitTokens int      `json:"prompt_cache_hit_tokens"`
	Cost                 *float64 `json:"cost"`
	PromptDetails        *struct {
		Cached     int `json:"cached_tokens"`
		CacheWrite int `json:"cache_write_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionDetails *struct {
		Reasoning int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
}

func clampNonNegative(n int) int {
	if n < 0 {
		return 0
	}
	return n
}

// usageOf maps a usage object to the counts a price and trace apply to. Prompt tokens include the
// cached ones, so those come out of the plain input. Negative counts are clamped to zero so a
// malformed upstream response cannot invert spend.
func usageOf(u usageBody) Usage {
	out := Usage{
		Input:  clampNonNegative(u.PromptTokens),
		Output: clampNonNegative(u.CompletionTokens),
	}
	if d := u.PromptDetails; d != nil {
		out.CacheRead = clampNonNegative(d.Cached)
		out.CacheWrite = clampNonNegative(d.CacheWrite)
	}
	if out.CacheRead == 0 && u.PromptCacheHitTokens > 0 {
		out.CacheRead = u.PromptCacheHitTokens
	}
	out.Input = clampNonNegative(out.Input - out.CacheRead - out.CacheWrite)
	if d := u.CompletionDetails; d != nil {
		out.Reasoning = clampNonNegative(d.Reasoning)
	}
	return out
}

// reportedCost is what the upstream says it billed, and false when it said nothing. It is trusted
// over the card, because the provider will charge that figure. A negative or enormous figure is not
// believed.
func reportedCost(u usageBody) (Money, bool) {
	if u.Cost == nil || !finite(*u.Cost) || *u.Cost < 0 || *u.Cost > MaxMoney.Dollars() {
		return 0, false
	}
	return Money(math.Ceil(*u.Cost * 1e6)), true
}

// call is one request in flight.
type call struct {
	who    caller
	route  Route
	body   map[string]json.RawMessage
	raw    []byte
	hold   Hold
	kind   string
	stream bool
	// tier is how many times the standard price the request may bill, from its service tier.
	tier int
	// sp is the call's trace span, nil when the gateway is not tracing, and output the answer text
	// kept for it when content capture is on.
	sp           *callSpan
	output       string
	respModel    string
	finishReason string
}

func (c *Component) chat(w http.ResponseWriter, r *http.Request) { c.forward(w, r, "chat") }
func (c *Component) embeddings(w http.ResponseWriter, r *http.Request) {
	c.forward(w, r, "embeddings")
}

// forward admits, makes and settles one model call. The order matters. The caller is identified,
// the model is priced and room is reserved. Only then is the provider's key opened and the request
// sent. Every path after the reservation ends in a settle or a release.
func (c *Component) forward(w http.ResponseWriter, r *http.Request, kind string) {
	who, status, msg := c.authenticate(r)
	if status != 0 {
		if status == http.StatusUnauthorized {
			w.Header().Set("WWW-Authenticate", `Bearer realm="nitpick gateway"`)
		}
		openAIError(w, status, "authentication_error", "invalid_token", msg)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBody+1))
	if err != nil || len(body) > maxRequestBody {
		openAIError(w, http.StatusRequestEntityTooLarge, "invalid_request_error", "body_too_large", "the request body is over the limit")
		return
	}
	if key, twice := DuplicateKey(body); twice {
		openAIError(w, http.StatusBadRequest, "invalid_request_error", "duplicate_field",
			"the field "+quote(key)+" appears twice in one object, and a provider may read the other one")
		return
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil || fields == nil {
		openAIError(w, http.StatusBadRequest, "invalid_request_error", "bad_json", "the body is not a JSON object")
		return
	}
	var alias string
	if json.Unmarshal(fields["model"], &alias) != nil || alias == "" {
		openAIError(w, http.StatusBadRequest, "invalid_request_error", "no_model", "the request names no model")
		return
	}
	tier, problem := CheckBody(kind, fields)
	if problem != nil {
		openAIError(w, http.StatusBadRequest, "invalid_request_error", "unsupported_option", problem.Message)
		return
	}
	route, err := c.store.Resolve(r.Context(), alias)
	switch {
	case errors.Is(err, ErrNoSuchModel):
		openAIError(w, http.StatusNotFound, "invalid_request_error", "model_not_found", "there is no model called "+quote(alias)+"; GET /v1/gateway/models lists them")
		return
	case errors.Is(err, ErrModelOff):
		openAIError(w, http.StatusForbidden, "invalid_request_error", "model_off", "an administrator has turned that model off")
		return
	case errors.Is(err, ErrModelName):
		openAIError(w, http.StatusBadRequest, "invalid_request_error", "model_name_refused", err.Error())
		return
	case errors.Is(err, ErrUnpriced):
		openAIError(w, http.StatusForbidden, "invalid_request_error", "model_unpriced", err.Error())
		return
	case err != nil:
		c.store.fail("resolve a model", err)
		openAIError(w, http.StatusInternalServerError, "server_error", "gateway_error", "the gateway could not look up that model")
		return
	}
	cl := &call{who: who, route: route, body: fields, raw: body, kind: kind, tier: tier}
	var stream bool
	_ = json.Unmarshal(fields["stream"], &stream)
	cl.stream = stream && kind == "chat"
	cl.sp = c.startSpan(r.Context(), cl)

	want := c.estimate(cl)
	hold, refused, err := c.store.ReserveFor(r.Context(), who.payer(), want, 0)
	if err != nil {
		c.store.fail("reserve room for a call", err)
		openAIError(w, http.StatusServiceUnavailable, "server_error", "gateway_error", "the gateway could not check your budget, so it did not make the call")
		c.endSpan(cl, http.StatusServiceUnavailable, "gateway_error", nil, err)
		return
	}
	if len(refused) > 0 {
		c.refuseBudget(w, refused)
		c.endSpan(cl, StatusOverBudget, "budget_exceeded", nil, nil)
		return
	}
	cl.hold = hold

	key, err := c.store.openKey(route.Provider, route.sealedKey)
	if err != nil {
		c.store.fail("open a provider key", err)
		c.giveBack(cl)
		openAIError(w, http.StatusBadGateway, "server_error", "provider_unavailable", "the gateway could not use the provider's key; tell an administrator")
		c.endSpan(cl, http.StatusBadGateway, "provider_unavailable", nil, err)
		return
	}
	if cl.stream {
		c.streamCall(w, r, cl, key)
		return
	}
	c.plainCall(w, r, cl, key)
}

func quote(s string) string {
	if len(s) > 80 {
		s = s[:80]
	}
	return fmt.Sprintf("%q", s)
}

// estimate is the most the call can cost, for the reservation.
func (c *Component) estimate(cl *call) Money {
	if cl.kind == "embeddings" {
		return scaled(cl.route.Price.Estimate(len(cl.raw), 0, 1), cl.tier)
	}
	// n answers are billed as n answers. The input is counted once, and the output once for each.
	return scaled(cl.route.Price.Estimate(len(cl.raw)+mediaTokens(cl.body["messages"]), outputCeiling(cl), completions(cl.body)), cl.tier)
}

// partTokens is how many input tokens a message part of each kind may bill beyond its bytes. A
// provider bills an image by its size in pixels and a document by its pages, and a few hundred
// bytes can hold a large blank one. An image is held at about what the dearest scale bills for
// one, a file at a hundred pages, the most a provider commonly takes, of 1,600 tokens each, and
// audio at about eight minutes of ten tokens a second.
var partTokens = map[string]int{"image_url": 5_000, "input_audio": 5_000, "file": 160_000}

// mediaTokens is what the media in a request's messages is reserved at, on top of its bytes.
func mediaTokens(messages json.RawMessage) int {
	var list []map[string]json.RawMessage
	if json.Unmarshal(messages, &list) != nil {
		return 0
	}
	total := 0
	for _, m := range list {
		parts, _ := contentParts(m["content"])
		for _, p := range parts {
			var kind string
			if json.Unmarshal(p["type"], &kind) == nil {
				total += partTokens[kind]
			}
		}
	}
	return total
}

const (
	maxTokensField     = "max_tokens"
	maxCompletionField = "max_completion_tokens"
)

// outputLimitField is the one output limit a kind of provider is known to obey, and "" for a kind that
// obeys either. A provider that does not know a field commonly ignores it, and then answers at any
// length whatever the caller was held at. An endpoint nothing is known about is taken to obey
// max_tokens, which every OpenAI-compatible server started from.
func outputLimitField(kind Kind) string {
	switch kind {
	case KindOpenAI, KindOpenRouter, KindGroq:
		return ""
	case KindCerebras:
		return maxCompletionField
	default:
		return maxTokensField
	}
}

// adaptOutputLimit renames an output limit the provider would ignore to the one it obeys. A custom
// endpoint is sent what the caller wrote: it may be one that refuses max_tokens.
func adaptOutputLimit(kind Kind, out map[string]json.RawMessage) {
	obeyed := outputLimitField(kind)
	if obeyed == "" || kind == KindCustom {
		return
	}
	other := maxCompletionField
	if obeyed == maxCompletionField {
		other = maxTokensField
	}
	if absentOrNull(out[obeyed]) && !absentOrNull(out[other]) {
		out[obeyed] = out[other]
		delete(out, other)
	}
}

// outputCeiling is how many output tokens one answer is reserved for. A request that names a limit is
// held to it, and one that names two (max_tokens and max_completion_tokens) to the larger, because which
// of them a provider honours is the provider's affair. A limit sent to an endpoint that may ignore it
// only ever raises the figure. A reasoning budget that is larger still is used, since a provider spends
// it from the same output. With none of them, the model's own ceiling applies.
func outputCeiling(cl *call) int {
	ceiling := DefaultOutputCeiling
	if cl.route.MaxOutputTokens > 0 {
		ceiling = cl.route.MaxOutputTokens
	}
	out := ceiling
	asked := 0
	for _, k := range []string{maxCompletionField, maxTokensField} {
		if raw, ok := cl.body[k]; ok {
			if n, ok := wholeNumber(raw); ok && n > asked {
				asked = n
			}
		}
	}
	if asked > 0 {
		out = asked
		if cl.route.Kind == KindCustom && absentOrNull(cl.body[maxTokensField]) {
			out = max(asked, ceiling)
		}
	}
	for _, f := range [][2]string{{"reasoning", "max_tokens"}, {"thinking", "budget_tokens"}} {
		if n := nestedInt(cl.body[f[0]], f[1]); n > out {
			out = n
		}
	}
	return out
}

// nestedInt reads a whole number from a field of an object, and 0 when it is not there or not one.
func nestedInt(raw json.RawMessage, key string) int {
	v, ok := nestedRaw(raw, key)
	if !ok {
		return 0
	}
	n, _ := wholeNumber(v)
	return n
}

// completions is how many answers a request asks the provider for: its n, and at least one. CheckBody
// has already refused an n that is not a whole number of 1 or more.
func completions(body map[string]json.RawMessage) int {
	if raw, ok := body["n"]; ok {
		if n, ok := wholeNumber(raw); ok && n > 1 {
			return n
		}
	}
	return 1
}

// refuseBudget answers a request that did not fit. The status is not one the SDK retries.
func (c *Component) refuseBudget(w http.ResponseWriter, refused []Refusal) {
	first := refused[0]
	w.Header().Set("X-Nitpick-Budget-Window", string(first.Window))
	w.Header().Set("X-Nitpick-Budget-Resets", first.ResetsAt.UTC().Format(time.RFC3339))
	msg := first.Error() + ". Ask an administrator for more with `nitpick gateway request`, or wait for the window to reset"
	if len(refused) > 1 {
		msg += fmt.Sprintf(" (%d budgets are over)", len(refused))
	}
	openAIError(w, StatusOverBudget, "insufficient_quota", "budget_exceeded", msg)
}

// giveBack releases the hold of a call that spent nothing.
func (c *Component) giveBack(cl *call) {
	if err := c.store.Release(context.WithoutCancel(context.Background()), cl.hold); err != nil {
		c.store.fail("give back a hold", err)
	}
}

// settle writes the call to the ledger whatever happened to the caller. A caller that hung up has
// cancelled the request's context, so settle does not use it. Spend that happened is recorded.
func (c *Component) settle(cl *call, u Usage, cost Money, source, outcome string) *settled {
	err := c.store.Settle(context.WithoutCancel(context.Background()), cl.hold, Call{Subject: cl.who.Subject, TokenID: cl.who.TokenID,
		Provider: cl.route.Provider, Model: cl.route.Alias, Usage: u, Cost: cost, PriceSource: source, Outcome: outcome})
	if err != nil {
		c.store.fail("write the ledger", err)
	}
	var card *Card
	if outcome == OutcomeOK && source != SourceReported {
		p := cl.route.Price
		card = &p
	}
	return &settled{usage: u, cost: cost, card: card, tier: cl.tier, source: source, outcome: outcome}
}

// endSpan closes the call's span. It is safe on a call with no span.
func (c *Component) endSpan(cl *call, status int, code string, paid *settled, err error) {
	cl.sp.finish(status, code, paid, err, string(cl.raw), cl.output, cl.respModel, cl.finishReason)
}

// upstreamRequest builds the request to the provider. The JSON is the caller's with the model
// renamed to the provider's own name and provider-dialect reasoning fields adapted for the upstream
// kind. None of the caller's headers are forwarded.
func (c *Component) upstreamRequest(ctx context.Context, cl *call, key string) (*http.Request, error) {
	out := make(map[string]json.RawMessage, len(cl.body)+2)
	for k, v := range cl.body {
		out[k] = v
	}
	name, _ := json.Marshal(cl.route.UpstreamModel)
	out["model"] = name
	if cl.kind == "chat" {
		adaptUpstreamBody(cl.route.Kind, out)
		adaptOutputLimit(cl.route.Kind, out)
	}
	if cl.stream {
		opts, _ := json.Marshal(map[string]any{"include_usage": true})
		out["stream_options"] = opts
	}
	payload, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("encode the request: %w", err)
	}
	path := "/chat/completions"
	if cl.kind == "embeddings" {
		path = "/embeddings"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cl.route.BaseURL+path, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("build the request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if cl.stream {
		req.Header.Set("Accept", "text/event-stream")
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	req.Header.Set("User-Agent", "nitpick-gateway")
	return req, nil
}

// adaptUpstreamBody translates reasoning fields to the dialect the upstream
// kind honours, because callers naming a gateway alias do not know which
// provider backs it.
func adaptUpstreamBody(kind Kind, out map[string]json.RawMessage) {
	switch kind {
	case KindOpenRouter:
		adaptOpenRouterBody(out)
	case KindOpenAI:
		adaptOpenAIBody(out)
	case KindDeepSeek, KindZAI:
		adaptThinkingBody(out)
	}
}

// adaptOpenRouterBody rewrites thinking and reasoning_effort into OpenRouter's
// reasoning object and requires parameter support so OpenRouter does not route
// a reasoning-off call to an endpoint that ignores it.
func adaptOpenRouterBody(out map[string]json.RawMessage) {
	if raw, ok := out["thinking"]; ok {
		if absentOrNull(out["reasoning"]) {
			var t struct {
				Type         string `json:"type"`
				BudgetTokens int    `json:"budget_tokens"`
			}
			if json.Unmarshal(raw, &t) == nil {
				switch t.Type {
				case "disabled":
					out["reasoning"] = json.RawMessage(`{"enabled":false}`)
				case "enabled":
					r := map[string]any{"enabled": true}
					if t.BudgetTokens > 0 {
						r["max_tokens"] = t.BudgetTokens
					}
					if encoded, err := json.Marshal(r); err == nil {
						out["reasoning"] = encoded
					}
				}
			}
		}
		delete(out, "thinking")
	}
	if raw, ok := out["reasoning_effort"]; ok {
		if !absentOrNull(raw) && absentOrNull(out["reasoning"]) {
			var effort string
			if json.Unmarshal(raw, &effort) == nil && effort != "" {
				if encoded, err := json.Marshal(map[string]any{"effort": effort}); err == nil {
					out["reasoning"] = encoded
				}
			}
		}
		delete(out, "reasoning_effort")
	}
	if !absentOrNull(out["reasoning"]) {
		ensureRequireParameters(out)
	}
}

func ensureRequireParameters(out map[string]json.RawMessage) {
	if absentOrNull(out["provider"]) {
		out["provider"] = json.RawMessage(`{"require_parameters":true}`)
		return
	}
	var p map[string]json.RawMessage
	if json.Unmarshal(out["provider"], &p) != nil || p == nil {
		return
	}
	if _, set := p["require_parameters"]; set {
		return
	}
	p["require_parameters"] = json.RawMessage("true")
	if encoded, err := json.Marshal(p); err == nil {
		out["provider"] = encoded
	}
}

// adaptOpenAIBody promotes reasoning.effort to reasoning_effort and strips
// non-OpenAI fields that OpenAI's Chat Completions API rejects with HTTP 400.
func adaptOpenAIBody(out map[string]json.RawMessage) {
	if raw, ok := out["reasoning"]; ok && !absentOrNull(raw) && absentOrNull(out["reasoning_effort"]) {
		var r struct {
			Effort string `json:"effort"`
		}
		if json.Unmarshal(raw, &r) == nil && r.Effort != "" {
			if encoded, err := json.Marshal(r.Effort); err == nil {
				out["reasoning_effort"] = encoded
			}
		}
	}
	delete(out, "thinking")
	delete(out, "reasoning")
	delete(out, "provider")
}

// adaptThinkingBody translates OpenRouter's reasoning toggle into the thinking
// object that DeepSeek and Z.AI read, and drops OpenRouter's routing object.
func adaptThinkingBody(out map[string]json.RawMessage) {
	if raw, ok := out["reasoning"]; ok {
		if !absentOrNull(raw) && absentOrNull(out["thinking"]) {
			var r struct {
				Enabled   *bool `json:"enabled"`
				MaxTokens int   `json:"max_tokens"`
			}
			if json.Unmarshal(raw, &r) == nil && r.Enabled != nil {
				if !*r.Enabled {
					out["thinking"] = json.RawMessage(`{"type":"disabled"}`)
				} else {
					t := map[string]any{"type": "enabled"}
					if r.MaxTokens > 0 {
						t["budget_tokens"] = r.MaxTokens
					}
					if encoded, err := json.Marshal(t); err == nil {
						out["thinking"] = encoded
					}
				}
			}
		}
		delete(out, "reasoning")
	}
	delete(out, "provider")
}

func absentOrNull(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))
}

// callProvider sends a request and reports whether the provider may have received any of it, which
// decides whether a call that failed is free.
func callProvider(req *http.Request, allowPrivate bool) (resp *http.Response, sent bool, err error) {
	var wrote atomic.Bool
	trace := &httptrace.ClientTrace{
		// The transport asks for a connection again only after one that took nothing of the request,
		// such as an idle one the provider had closed.
		GetConn:      func(string) { wrote.Store(false) },
		WroteHeaders: func() { wrote.Store(true) },
	}
	resp, err = upstreamClient(allowPrivate).Do(req.WithContext(httptrace.WithClientTrace(req.Context(), trace)))
	return resp, wrote.Load(), err
}

// noAnswer ends a call the provider gave no answer to. One that never left is free. One that did is
// charged its reservation: the provider works on it, and bills for it, whether or not anyone waits,
// so a caller who hangs up early would otherwise have every answer for nothing.
func (c *Component) noAnswer(w http.ResponseWriter, cl *call, sent bool, err error) {
	c.store.fail("call the provider", err)
	if !sent {
		c.giveBack(cl)
		openAIError(w, http.StatusBadGateway, "server_error", "provider_unreachable", "the gateway could not reach the provider")
		c.endSpan(cl, http.StatusBadGateway, "provider_unreachable", nil, err)
		return
	}
	paid := c.settle(cl, Usage{}, cl.hold.Amount, SourceNone, OutcomeEstimated)
	openAIError(w, http.StatusBadGateway, "server_error", "provider_no_answer", "the provider took the request and did not answer it; the call is charged at its estimate")
	c.endSpan(cl, http.StatusBadGateway, "provider_no_answer", paid, err)
}

// plainCall makes a call that is answered in one piece.
func (c *Component) plainCall(w http.ResponseWriter, r *http.Request, cl *call, key string) {
	ctx, cancel := context.WithTimeout(r.Context(), callTimeout)
	defer cancel()
	req, err := c.upstreamRequest(ctx, cl, key)
	if err != nil {
		c.store.fail("build an upstream request", err)
		c.giveBack(cl)
		openAIError(w, http.StatusInternalServerError, "server_error", "gateway_error", "the gateway could not build the request")
		c.endSpan(cl, http.StatusInternalServerError, "gateway_error", nil, err)
		return
	}
	resp, sent, err := callProvider(req, cl.route.AllowPrivate)
	if err != nil {
		c.noAnswer(w, cl, sent, err)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBody+1))
	if err != nil || len(answer) > maxResponseBody {
		// The provider may have done the work and billed it. The call is charged at its reservation,
		// because the real figure is not known and a free call is the wrong guess.
		paid := c.settle(cl, Usage{}, cl.hold.Amount, SourceNone, OutcomeEstimated)
		openAIError(w, http.StatusBadGateway, "server_error", "provider_response", "the provider's answer could not be read")
		c.endSpan(cl, http.StatusBadGateway, "provider_response", paid, errUnreadable)
		return
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		c.giveBack(cl)
		status, code := c.passUpstreamError(w, resp.StatusCode, resp.Header.Get("Retry-After"), answer)
		c.endSpan(cl, status, code, nil, errUpstream)
		return
	}
	var parsed struct {
		Model   string     `json:"model"`
		Usage   *usageBody `json:"usage"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	_ = json.Unmarshal(answer, &parsed)
	cl.respModel = parsed.Model
	if len(parsed.Choices) > 0 {
		cl.finishReason = parsed.Choices[0].FinishReason
	}
	u, cost, source, outcome := c.priced(cl, parsed.Usage)
	paid := c.settle(cl, u, cost, source, outcome)
	if c.tracer != nil && c.tracer.CapturesContent() && cl.kind == "chat" {
		cl.output = outputOf(answer)
	}

	answer = withCost(answer, cost)
	// The server's write timeout runs from when the request was read, and a slow answer has used it
	// up. The call was made and charged, so the answer is written under a fresh one: dropping it
	// would charge the person and make the SDK send the request again.
	c.extendWriteDeadline(http.NewResponseController(w), new(bool))
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Nitpick-Cost-USD", fmt.Sprintf("%.6f", cost.Dollars()))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(answer)
	c.endSpan(cl, http.StatusOK, "", paid, nil)
}

// extendWriteDeadline gives an answer a fresh deadline to be written in. The server's own runs from the
// moment the request was read, and a slow call has used it up. A writer that cannot move its deadline is
// reported once for the answer, through warned, since the answer may then be cut after the call was charged.
func (c *Component) extendWriteDeadline(rc *http.ResponseController, warned *bool) {
	if err := rc.SetWriteDeadline(time.Now().Add(streamIdle)); err != nil && !*warned {
		*warned = true
		c.store.fail("extend the write deadline of an answer", err)
	}
}

// priced turns a usage object into what the ledger records. A reported cost is used first, then
// the card applied to the tokens. A provider that reports neither is charged the reservation, and
// the row says so.
func (c *Component) priced(cl *call, ub *usageBody) (Usage, Money, string, string) {
	if ub == nil {
		return Usage{}, cl.hold.Amount, SourceNone, OutcomeEstimated
	}
	u := usageOf(*ub)
	if cl.kind == "embeddings" {
		u = Usage{Input: ub.PromptTokens}
	}
	// A reported cost of zero beside tokens that were used is a provider that does not bill the
	// gateway's account for them (a free tier, a key of the caller's own) or one that is wrong. The
	// caps count what a call is worth, so it falls to the card.
	if m, ok := reportedCost(*ub); ok && m > 0 {
		return u, m, SourceReported, OutcomeOK
	}
	if ub.PromptTokens <= 0 && ub.CompletionTokens <= 0 {
		return Usage{}, cl.hold.Amount, SourceNone, OutcomeEstimated
	}
	return u, scaled(cl.route.Price.Cost(u), cl.tier), cl.route.PriceSource, OutcomeOK
}

// withCost sets usage.cost in an answer to the figure the cap used. An answer that is not a JSON
// object with a usage object is returned as it came.
func withCost(answer []byte, cost Money) []byte {
	var top map[string]json.RawMessage
	if json.Unmarshal(answer, &top) != nil || top == nil {
		return answer
	}
	var usage map[string]json.RawMessage
	if raw, ok := top["usage"]; !ok || json.Unmarshal(raw, &usage) != nil || usage == nil {
		return answer
	}
	usage["cost"], _ = json.Marshal(cost.Dollars())
	top["usage"], _ = json.Marshal(usage)
	out, err := json.Marshal(top)
	if err != nil {
		return answer
	}
	return out
}

// passUpstreamError tells the caller the provider refused. The provider's own words may name an
// account, so they are left out. A rate limit or a server fault keeps its status, and the SDK
// retries it. An upstream 402 keeps 402 with a distinct code so callers and proxies do not
// mistake an exhausted provider account for a transient 502 or a personal spend cap. A refusal
// of the gateway's key becomes 502, which the caller cannot mistake for a fault in its own token.
func (c *Component) passUpstreamError(w http.ResponseWriter, status int, retryAfter string, body []byte) (int, string) {
	switch {
	case status == http.StatusTooManyRequests || status >= 500:
		if retryAfter != "" && len(retryAfter) < 16 {
			w.Header().Set("Retry-After", retryAfter)
		}
		openAIError(w, status, "server_error", "provider_busy", "the provider could not take the request now")
		return status, "provider_busy"
	case status == http.StatusPaymentRequired:
		openAIError(w, StatusOverBudget, "insufficient_quota", "provider_budget_exceeded",
			"the gateway's upstream provider is out of credits or budget; an administrator needs to top up the provider account")
		return StatusOverBudget, "provider_budget_exceeded"
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		openAIError(w, http.StatusBadGateway, "server_error", "provider_refused", "the provider refused the gateway's key or account; tell an administrator")
		return http.StatusBadGateway, "provider_refused"
	default:
		// A refusal of the request itself, such as a prompt over the model's limit, says something the
		// person can act on and names no account, so its message is passed on, shortened.
		msg := "the provider rejected the request"
		if said := upstreamMessage(body); said != "" {
			msg += ": " + said
		}
		openAIError(w, http.StatusBadRequest, "invalid_request_error", "provider_rejected", msg)
		return http.StatusBadRequest, "provider_rejected"
	}
}

// upstreamMessage is the message of an OpenAI-style error body, cut to 300 characters, and "" when
// the body is not one.
func upstreamMessage(body []byte) string {
	var e struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &e) != nil {
		return ""
	}
	msg := strings.Map(func(r rune) rune {
		if r < ' ' {
			return ' '
		}
		return r
	}, e.Error.Message)
	if len(msg) > 300 {
		msg = strings.ToValidUTF8(msg[:300], "") + "..."
	}
	return msg
}
