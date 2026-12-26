package llm

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/nitpick-oss/nitpick/internal/config"
	llms "github.com/nocturnium/llm-go-sdk/v6"
)

// ProviderNitpick is the provider that sends a request to a nitpick server's gateway. It is
// the OpenAI-compatible transport pointed at that server, and it is never chosen by a name
// alone: the address and the token come from the sign-in, so a repository's file cannot aim
// it anywhere.
const ProviderNitpick = "nitpick"

// GatewayRoute is where model requests go when the server's gateway carries them: the address
// the person signed in to and either a static token or a dynamic token source (such as GitHub
// Actions OIDC). It rides in the context, because that is the one thing every model builder is
// already given.
type GatewayRoute struct {
	// Server is the normalized address of the server, such as https://np.example.com.
	Server string
	// Token is the static gateway token the sign-in made.
	Token string
	// TokenSource mints a bearer token for each request when Token is empty.
	TokenSource func(context.Context) (string, error)
}

type gatewayKey struct{}

// WithGateway returns a context under which models are built to call the gateway.
func WithGateway(ctx context.Context, r GatewayRoute) context.Context {
	return context.WithValue(ctx, gatewayKey{}, r)
}

func gatewayFrom(ctx context.Context) (GatewayRoute, bool) {
	r, ok := ctx.Value(gatewayKey{}).(GatewayRoute)
	return r, ok && r.Server != "" && (r.Token != "" || r.TokenSource != nil)
}

// Endpoint is the gateway's base address on the server.
func (r GatewayRoute) Endpoint() string { return r.Server + "/v1/gateway" }

// GatewayAlias is the name the gateway knows a model by. A model written as it always was,
// provider and model, becomes provider:model, which is how the administrator named it. A model
// of the nitpick provider is already an alias.
func GatewayAlias(provider, model string) string {
	provider, model = strings.ToLower(strings.TrimSpace(provider)), strings.TrimSpace(model)
	if provider == ProviderNitpick || provider == "" {
		return model
	}
	return provider + ":" + model
}

// localProviders reach a model server on the person's own machine by design, with no credential and no
// address written down. The gateway's server cannot reach that machine, and the model costs nothing a
// call, so a spec naming one is the person's own arrangement as much as one that names a key.
var localProviders = map[string]bool{"ollama": true, "llamacpp": true}

// carriesOwnCredential reports whether a spec names where its key comes from or where its
// requests go. Such a spec is the person's own arrangement, and the gateway does not take it over.
func carriesOwnCredential(spec config.ModelSpec) bool {
	return strings.TrimSpace(spec.APIKeyEnv) != "" || strings.TrimSpace(spec.APIKeyKeyring) != "" ||
		len(spec.CredentialCommand) > 0 || strings.TrimSpace(spec.BaseURL) != "" ||
		localProviders[strings.ToLower(strings.TrimSpace(spec.Provider))]
}

// ErrNoGateway is returned for the nitpick provider when no sign-in carries the gateway.
var ErrNoGateway = errors.New("the nitpick provider needs a signed-in server with the gateway on: run nitpick login -url <server>")

// routeFor decides whether a spec goes through the gateway. A spec of the nitpick provider
// must, and fails when it cannot. Any other spec goes when the context carries a route and the
// spec has no credential or address of its own.
func routeFor(ctx context.Context, spec config.ModelSpec) (GatewayRoute, bool, error) {
	route, have := gatewayFrom(ctx)
	if strings.EqualFold(strings.TrimSpace(spec.Provider), ProviderNitpick) {
		// With no route this is an empty one, and newNitpick refuses that with ErrNoGateway.
		return route, true, nil
	}
	if !have || carriesOwnCredential(spec) {
		return GatewayRoute{}, false, nil
	}
	return route, true, nil
}

// gatewayTokenSourceSentinel satisfies the SDK's non-empty APIKey requirement
// when a dynamic TokenSource supplies the real Authorization header per request.
const gatewayTokenSourceSentinel = "oidc-token-source"

type bearerRoundTripper struct {
	origin *url.URL
	base   http.RoundTripper
	source func(context.Context) (string, error)
}

func (t *bearerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	// The SDK installs its own redirect hook, so enforce the origin here too.
	if !sameGatewayOrigin(req.URL, t.origin) {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, errors.New("nitpick: cross-origin gateway request refused")
	}
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	if t.source == nil {
		return base.RoundTrip(req)
	}
	tok, err := t.source(req.Context())
	if err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	clone := req.Clone(req.Context())
	clone.Header.Set("Authorization", "Bearer "+tok)
	return base.RoundTrip(clone)
}

func sameGatewayOrigin(a, b *url.URL) bool {
	return b != nil && b.Host != "" && strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Host, b.Host)
}

// gatewayConfig is the SDK configuration for a routed spec. The credential is the sign-in's
// token or OIDC token source and nothing else: the keystore and the environment are not
// consulted, so a key made for one vendor is never sent to the server.
func gatewayConfig(spec config.ModelSpec, r GatewayRoute) llms.Config {
	cfg := llms.Config{
		Model:   GatewayAlias(spec.Provider, spec.Model),
		BaseURL: r.Endpoint(),
		APIKey:  r.Token,
		Timeout: spec.Timeout,
		Extra:   spec.Extra,
		// The address is the one the person signed in to, set in their own configuration and
		// pruned from a repository's. A server on a private network is a normal place for it.
		AllowPrivateIPs: true,
		AllowHTTP:       plainHTTPToLoopback(r.Server),
	}
	origin, _ := url.Parse(r.Server) // Invalid origins are refused by the transport.
	transport := &bearerRoundTripper{origin: origin}
	if cfg.APIKey == "" && r.TokenSource != nil {
		cfg.APIKey = gatewayTokenSourceSentinel
		transport.source = r.TokenSource
	}
	cfg.HTTPClient = &http.Client{
		Timeout:   spec.Timeout,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			if !sameGatewayOrigin(req.URL, origin) {
				return errors.New("nitpick: cross-origin gateway redirect refused")
			}
			return nil
		},
	}
	return cfg
}

func init() { llms.RegisterProvider(ProviderNitpick, newNitpick) }

func newNitpick(cfg llms.Config) (llms.LLM, error) {
	if strings.TrimSpace(cfg.BaseURL) == "" || strings.TrimSpace(cfg.APIKey) == "" {
		return nil, ErrNoGateway
	}
	if _, err := url.Parse(cfg.BaseURL); err != nil {
		return nil, fmt.Errorf("nitpick: the gateway address is not a URL: %w", err)
	}
	inner, err := llms.New("openai", cfg)
	if err != nil {
		return nil, err
	}
	return streamed{inner}, nil
}

// gatewayCacheConfig is what the response cache is keyed on for a routed spec. The server's
// address stands in for the credential: a device sign-in makes a new token every time, and a
// cache keyed on it would be emptied by each login.
func gatewayCacheConfig(spec config.ModelSpec, r GatewayRoute) llms.Config {
	return llms.Config{BaseURL: r.Endpoint(), APIKey: "gateway:" + r.Server, Extra: spec.Extra}
}

// BudgetRefusal is a spend cap's refusal, as the gateway worded it. Its text names the cap, what
// is spent and left, when the window resets, and how to ask for more, so it is shown as it is.
type BudgetRefusal struct{ Message string }

// Error implements error.
func (b *BudgetRefusal) Error() string {
	return "the server's spend cap refused this request: " + b.Message
}

// AsBudgetRefusal reports whether err is the gateway refusing a request for a spend cap, and
// returns the refusal. A caller that sees one stops: the same request is refused again until a
// window resets or an administrator raises the cap, and the SDK does not retry it.
func AsBudgetRefusal(err error) (*BudgetRefusal, bool) {
	// One already classified, such as the review engine's error for a run every batch of which
	// was refused, is the refusal and is returned as it is.
	var already *BudgetRefusal
	if errors.As(err, &already) && already != nil {
		return already, true
	}
	var api *llms.APIError
	if !errors.As(err, &api) || api.StatusCode != http.StatusPaymentRequired || api.Code != "budget_exceeded" {
		return nil, false
	}
	return &BudgetRefusal{Message: api.Message}, true
}

// ProviderBudgetError is an HTTP 402 refusal from an upstream provider account
// (either relayed by the gateway as provider_budget_exceeded or returned
// directly by a provider). It is distinct from BudgetRefusal, which names a
// personal or server spend cap that `nitpick gateway request` can raise.
type ProviderBudgetError struct {
	// Upstream is true when the nitpick gateway reported that its upstream
	// provider account is out of credits or budget.
	Upstream bool
	// Message is the sanitized error detail returned with the 402 response.
	Message string
}

// Error implements error.
func (p *ProviderBudgetError) Error() string {
	if p.Upstream {
		if msg := strings.TrimSpace(p.Message); msg != "" {
			return "out of budget: " + msg + " (run `nitpick doctor -probe` to check)"
		}
		return "out of budget: the gateway's upstream provider is out of credits or budget; an administrator needs to top up the provider account (run `nitpick doctor -probe` to check)"
	}
	if msg := strings.TrimSpace(p.Message); msg != "" {
		return "out of budget: the provider rejected the request (HTTP 402): " + msg + " (check your provider account credits or run `nitpick doctor -probe`)"
	}
	return "out of budget: the provider rejected the request (HTTP 402); check your provider account credits or run `nitpick doctor -probe`"
}

// AsProviderBudgetError reports whether err is a provider-level out-of-budget
// refusal (HTTP 402 other than the gateway's own budget_exceeded spend cap).
func AsProviderBudgetError(err error) (*ProviderBudgetError, bool) {
	var already *ProviderBudgetError
	if errors.As(err, &already) && already != nil {
		return already, true
	}
	var api *llms.APIError
	if !errors.As(err, &api) || api.StatusCode != http.StatusPaymentRequired || api.Code == "budget_exceeded" {
		return nil, false
	}
	return &ProviderBudgetError{
		Upstream: api.Code == "provider_budget_exceeded",
		Message:  api.Message,
	}, true
}

// plainHTTPToLoopback is true only for an http address on this machine. A sign-in token travels with every
// request, so plain http is allowed no further than the configuration allows it: server.url refuses it for
// any host that is not loopback, and this holds the same line if a value reaches here some other way.
func plainHTTPToLoopback(server string) bool {
	u, err := url.Parse(server)
	if err != nil || u.Scheme != "http" {
		return false
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// streamed makes every call the gateway carries a stream, and puts the stream back together into the one
// response the rest of the program expects.
//
// A call that is answered in one piece sends nothing back until the model has finished, and a model that
// reasons first can take minutes. A proxy in front of the server closes a connection that has been silent
// for its own limit, so the call is cut however long the server would have waited. A stream has bytes on
// it all the while: the gateway sends the headers at once and a comment whenever the model is quiet.
type streamed struct{ llms.LLM }

// Unwrap implements llms.Wrapper.
func (s streamed) Unwrap() llms.LLM { return s.LLM }

// GenerateContent implements llms.LLM. A stream that ends without its final chunk is an error and not a
// short answer: a connection that dropped part way would otherwise be read as a model that had nothing
// more to say, and a review would take it for a finished one with no findings.
func (s streamed) GenerateContent(ctx context.Context, msgs []llms.Message, opts ...llms.CallOption) (*llms.Response, error) {
	chunks, err := s.Stream(ctx, msgs, opts...)
	if err != nil {
		return nil, err
	}
	var content strings.Builder
	var reasoning *llms.ReasoningContent
	var reasoningText strings.Builder
	var done bool
	resp := &llms.Response{}
	for chunk := range chunks {
		if chunk.Error != nil {
			return nil, chunk.Error
		}
		content.WriteString(chunk.Content)
		if r := chunk.Reasoning; r != nil {
			if reasoning == nil {
				reasoning = &llms.ReasoningContent{}
			}
			reasoningText.WriteString(r.Content)
			if r.Signature != "" {
				reasoning.Signature = r.Signature
			}
			if r.Metadata != nil {
				reasoning.Metadata = r.Metadata
			}
			if r.Tokens != 0 {
				reasoning.Tokens = r.Tokens
			}
			if r.Provider != "" {
				reasoning.Provider, reasoning.Model = r.Provider, r.Model
			}
		}
		if chunk.Done {
			done = true
			resp.FinishReason = chunk.FinishReason
			resp.ToolCalls = chunk.ToolCalls
			resp.ServiceTier = chunk.ServiceTier
			resp.Provider, resp.Model, resp.ModelVersion = chunk.Provider, chunk.Model, chunk.ModelVersion
			resp.Adjustments = chunk.Adjustments
			if chunk.Usage != nil {
				resp.Usage = *chunk.Usage
			}
		}
	}
	if !done {
		// A caller that gave up closes the stream the same way a dropped connection does. It is told it
		// cancelled, so an interrupt is handled as one and not retried as a fault.
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("the gateway's stream ended before it finished: %w", llms.ErrIncompleteResponse)
	}
	resp.Content = content.String()
	if reasoning != nil {
		reasoning.Content = reasoningText.String()
		resp.Reasoning = reasoning
	}
	return resp, nil
}
