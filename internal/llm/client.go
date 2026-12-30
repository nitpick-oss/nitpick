// Package llm builds configured model clients and constrains their output to a
// schema.
//
// Provider construction goes through the SDK's by-name registry, so every
// provider the SDK supports, including local ollama and llama.cpp servers and
// any OpenAI-compatible gateway reached via base_url, is usable from.
// nitpick.yaml without changes here.
package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	llms "github.com/nocturnium/llm-go-sdk/v6"
	"github.com/nocturnium/llm-go-sdk/v6/pkg/middleware/resilience"
	_ "github.com/nocturnium/llm-go-sdk/v6/pkg/providers/all" // register every provider with llms.New

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/telemetry"
)

// defaultMaxRetries bounds transient-failure retries when the config is silent.
const defaultMaxRetries = 3

// Client is a configured model ready to answer review requests.
type Client struct {
	// LLM is the underlying SDK client, already wrapped for resilience.
	LLM llms.LLM

	// Spec is the configuration this client was built from.
	Spec config.ModelSpec

	// mode is the resolved structured-output strategy. It starts from the
	// spec and may be downgraded at runtime when a provider rejects the
	// schema response format. modeMu guards it because review runs call a
	// single client from concurrent workers.
	mode   config.StructuredMode
	modeMu sync.RWMutex

	// Log receives one line per stall retry, so a review that took forty
	// minutes says why in its own log rather than in a timing someone has to
	// notice. Nil discards.
	Log *slog.Logger

	// stallRetries is how many times a request whose answer never finished
	// arriving is sent again; see generateTyped. It shares max_retries with
	// the SDK's transient-failure retries, because both answer the same
	// question, how many times this deployment is willing to pay for one
	// batch, and a config that lowers one has no reason to want the other.
	stallRetries int

	// noTemperature is set once a router has refused a request because no
	// endpoint for the model takes a temperature. It is per client, so the
	// refusal is paid for once and not on every call.
	noTemperature atomic.Bool

	// reasoningMandatory is set once the provider has refused to turn
	// reasoning off for this model. It is per client, like noTemperature, so
	// a retry that cannot work is not sent again on every batch.
	reasoningMandatory atomic.Bool

	// forcedToolChoiceUnsupported is set once the provider has refused a
	// forced tool_choice ("required" or a named function). It is per client,
	// so later peers and critique turns downgrade to "auto" upfront without
	// paying a 400 round-trip on every forced submission.
	forcedToolChoiceUnsupported atomic.Bool

	// clock replaces time.Now for the retry budget. Nil outside tests.
	clock func() time.Time

	// fallback is the client a caller escalates to when this one cannot
	// answer. Nil when the spec names none. See ShouldEscalate.
	fallback *Client

	// retries receives the SDK's retry callback. Nil on a client built for a
	// test, which bypasses the resilience wrapper entirely.
	retries  *retryLog
	observed *observedLLM

	// replay answers a request it has already paid for from disk. Nil unless
	// the operator set EnvResponseCache.
	replay *replayLLM

	// ledgered is the notary's hook. Nil until UseLedger is first called.
	ledgered *ledgerLLM

	// tracer is kept so a ledger attached after UseTracer reports too.
	tracer telemetry.Tracer
}

// Provider returns the configured provider name.
func (c *Client) Provider() string { return c.Spec.Provider }

// Model returns the configured model name.
func (c *Client) Model() string { return c.Spec.Model }

// String describes the client as provider/model, for logs and errors.
func (c *Client) String() string { return c.Spec.Provider + "/" + c.Spec.Model }

// ToolChatObservation keeps bounded requests visible without wrapping them in retries.
type ToolChatObservation struct {
	Client   *Client
	Messages []llms.Message
	Options  []llms.CallOption
	Response *llms.Response
	Err      error
}

type toolChatObserverKey struct{}

// WithToolChatObserver attaches local evidence capture to bounded requests. The
// capture is optional to attach, but not to lose: an error from observe is joined
// into ToolChat's error, so a run that was meant to retain every request fails
// instead of counting a request it could not record.
func WithToolChatObserver(ctx context.Context, observe func(context.Context, ToolChatObservation) error) context.Context {
	return context.WithValue(ctx, toolChatObserverKey{}, observe)
}

// ToolChat makes one attempt, retaining replay and metering but bypassing retries.
// Two capability refusals are adapted before failing: a model that refuses to
// turn reasoning off is asked at its lowest effort, and a model that refuses a
// forced tool_choice ("required" or a named function) is asked with "auto" and
// a closing directive while keeping the offered tools intact for prefix cache
// reuse. Both refusals are remembered per client so later turns avoid the 400.
func (c *Client) ToolChat(ctx context.Context, msgs []llms.Message, opts ...llms.CallOption) (*llms.Response, error) {
	inner := c.LLM
	if c.replay != nil {
		inner = c.replay
	} else if c.observed != nil {
		inner = c.observed
	}
	// ToolChat skips the resilience wrapper where the hook sits, so it asks the
	// ledger itself. Without this a deep review's agent turns would be paid for
	// again on every replay.
	if c.ledgered != nil && inner != llms.LLM(c.ledgered) {
		inner = c.ledgered.over(inner)
	}
	opts = c.ReasoningOptions(opts)
	msgs, opts = c.ToolChoiceOptions(msgs, opts)
	resp, err := inner.GenerateContent(ctx, msgs, opts...)
	// Refused before any token was produced, so sending it again is not a second attempt that
	// the loop's step count or the meter should see; what is observed is the request that ran.
	for range 2 {
		if next, ok := c.RetryReasoning(err, opts); ok {
			opts = next
			resp, err = inner.GenerateContent(ctx, msgs, opts...)
			continue
		}
		if nextMsgs, nextOpts, ok := c.RetryToolChoice(err, msgs, opts); ok {
			msgs, opts = nextMsgs, nextOpts
			resp, err = inner.GenerateContent(ctx, msgs, opts...)
			continue
		}
		break
	}
	if observe, ok := ctx.Value(toolChatObserverKey{}).(func(context.Context, ToolChatObservation) error); ok {
		err = errors.Join(err, observe(ctx, ToolChatObservation{Client: c, Messages: msgs, Options: opts, Response: resp, Err: err}))
	}
	return resp, err
}

// Build constructs a client from a model spec. Unknown providers and missing
// credentials fail here, before any request is made.
//
// It resolves the credential under a background context, so a credential_command
// is bounded by its own timeout rather than by the caller's cancellation. Use
// BuildContext from a path that has a context: on Ctrl-C, a secret manager
// waiting on a fingerprint should stop with the run.
func Build(spec config.ModelSpec) (*Client, error) {
	return BuildContext(context.Background(), spec)
}

// BuildContext is Build under a caller's context, which bounds the credential
// command it may have to run.
func BuildContext(ctx context.Context, spec config.ModelSpec) (*Client, error) {
	if err := validateProvider(spec.Provider); err != nil {
		return nil, err
	}

	route, routed, err := routeFor(ctx, spec)
	if err != nil {
		return nil, err
	}
	var cfg llms.Config
	transport := spec.Provider
	if routed {
		// The spec is kept as the person wrote it, so what keys off the provider (the router's
		// reasoning and pinning options, the cache, the cost report) still sees an OpenRouter
		// model as one. Only the transport changes.
		cfg, transport = gatewayConfig(spec, route), ProviderNitpick
	} else if cfg, err = providerConfig(ctx, spec); err != nil {
		return nil, err
	}

	client, err := llms.New(transport, cfg)
	if err != nil {
		return nil, fmt.Errorf("build model %s/%s: %w", spec.Provider, spec.Model, err)
	}

	// The fallback is built here rather than on demand, so a misconfigured one
	// fails before any request is made instead of at the moment a batch has
	// already lost its primary.
	var fallback *Client
	if fb, ok := spec.ResolveFallback(); ok {
		if fallback, err = BuildContext(ctx, fb); err != nil {
			return nil, fmt.Errorf("build fallback for %s/%s: %w", spec.Provider, spec.Model, err)
		}
	}

	maxRetries := defaultMaxRetries
	if spec.MaxRetries != nil {
		maxRetries = *spec.MaxRetries
	}
	// The retry observer is built here because the resilient client needs it
	// and the Client needs the resilient client, so the logger cannot be known
	// yet. It arrives later through setLog.
	rl := &retryLog{model: spec.Provider + "/" + spec.Model}
	observed := &observedLLM{inner: client, provider: spec.Provider, model: spec.Model}
	var inner llms.LLM = observed
	var replay *replayLLM
	if (os.Getenv(EnvPurchaseBudget) != "" || os.Getenv(EnvReplayOnly) != "") && strings.TrimSpace(os.Getenv(EnvResponseCache)) == "" {
		return nil, errors.New("purchase budget and offline replay require a persistent response cache")
	}
	if dir := strings.TrimSpace(os.Getenv(EnvResponseCache)); dir != "" {
		switch {
		case routed:
			cfg = gatewayCacheConfig(spec, route)
		case spec.Provider == ProviderOpenRouter:
			cfg, err = openRouterConfig(cfg, os.Getenv)
		case spec.Provider == ProviderSynthetic:
			cfg, err = syntheticConfig(cfg, os.Getenv)
		}
		if err != nil {
			return nil, err
		}
		namespace, err := replayNamespace(spec, cfg)
		if err != nil {
			return nil, err
		}
		replay = newReplayLLM(observed, filepath.Join(dir, namespace))
		replay.billingProvider = spec.Provider
		inner = replay
	}
	resilient := resilience.NewResilientClient(inner,
		resilience.WithMaxRetries(maxRetries),
		resilience.WithOnRetry(rl.observe))

	mode := spec.StructuredOutput
	if mode == "" {
		mode = config.StructuredAuto
	}

	return &Client{LLM: resilient, Spec: spec, mode: mode, stallRetries: maxRetries, fallback: fallback, retries: rl, observed: observed, replay: replay}, nil
}

// NewClientForTest wraps an arbitrary SDK client, bypassing provider
// construction. It exists so the review engine can be exercised end to end
// against a scripted model with no network and no credentials, which is the
// only way to test the pipeline's behavior rather than a provider's.
func NewClientForTest(client llms.LLM, spec config.ModelSpec) *Client {
	mode := spec.StructuredOutput
	if mode == "" {
		mode = config.StructuredAuto
	}
	retries := defaultMaxRetries
	if spec.MaxRetries != nil {
		retries = *spec.MaxRetries
	}
	return &Client{LLM: client, Spec: spec, mode: mode, stallRetries: retries}
}

// validateProvider checks a provider name against the SDK registry and reports
// the available names when it does not match, since a typo here is the most
// likely configuration mistake.
func validateProvider(name string) error {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return fmt.Errorf("provider is required")
	}

	available := llms.RegisteredProviders()
	if slices.Contains(available, name) {
		return nil
	}

	sorted := slices.Sorted(slices.Values(available))
	return fmt.Errorf("unknown provider %q (available: %s)", name, strings.Join(sorted, ", "))
}

// Roles holds the clients a review run uses. BuildRoles fills every field; when
// the config names no override they are distinct clients built from the same
// spec.
type Roles struct {
	Review *Client
	Triage *Client

	// Validate is the expert-validation client. It may be nil, callers that
	// assemble Roles by hand, such as the eval harness, only name the roles
	// they are measuring, so read it through Validator rather than directly.
	Validate *Client

	// Router is the batch classifier, nil when no route needs one.
	Router *Client

	// Build constructs a client for a spec a route or ensemble names. Nil
	// means Build in this package; the eval harness sets its own so every
	// client a review reaches for is metered. Clients are cached by spec
	// key, so a run pays construction once per distinct model.
	Build func(config.ModelSpec) (*Client, error)

	mu      sync.Mutex
	clients map[string]*Client
	log     *slog.Logger
	// ledger is applied to clients built after UseLedger, so a route's model
	// is recorded like the default one.
	ledger Ledger
	// tracer is applied the same way, so a route's model is traced too.
	tracer telemetry.Tracer
}

// Each calls fn for every client the roles hold, the named ones first and
// then the cached route and ensemble clients, each once.
func (r *Roles) Each(fn func(*Client)) {
	if r == nil {
		return
	}
	seen := map[*Client]bool{}
	var visit func(*Client)
	visit = func(c *Client) {
		if c != nil && !seen[c] {
			seen[c] = true
			fn(c)
			visit(c.Fallback())
		}
	}
	for _, c := range []*Client{r.Review, r.Triage, r.Validate, r.Router} {
		visit(c)
	}
	r.mu.Lock()
	cached := make([]*Client, 0, len(r.clients))
	for _, c := range r.clients {
		cached = append(cached, c)
	}
	r.mu.Unlock()
	for _, c := range cached {
		visit(c)
	}
}

// For returns the client for a spec, building and caching it on first use.
// The review client is returned for an identical spec without a build, so a
// route that names the default model shares its client. Identical means every
// setting: a client renders temperature, token and reasoning options from its
// own Spec, so a route that differs only there needs a client of its own.
func (r *Roles) For(spec config.ModelSpec) (*Client, error) {
	key := specIdentity(spec)
	if r.Review != nil && specIdentity(r.Review.Spec) == key {
		return r.Review, nil
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if c, ok := r.clients[key]; ok {
		return c, nil
	}

	build := r.Build
	if build == nil {
		build = Build
	}
	c, err := build(spec)
	if err != nil {
		return nil, err
	}
	if r.log != nil {
		c.setLog(r.log)
	}
	if r.ledger != nil {
		c.UseLedger(r.ledger)
	}
	if r.tracer != nil {
		c.UseTracer(r.tracer)
	}
	if r.clients == nil {
		r.clients = map[string]*Client{}
	}
	r.clients[key] = c
	return c, nil
}

// specIdentity keys a client by the whole spec. ModelSpec.Key names only the
// endpoint and weights, which would hand a route the review client's
// generation settings.
func specIdentity(spec config.ModelSpec) string {
	b, err := json.Marshal(spec)
	if err != nil {
		// Validation keeps unencodable values out of a spec, so this is not
		// expected. If it happens anyway, a key carrying the whole spec in Go
		// syntax shares a client only between specs that are the same value,
		// which is the safe direction.
		return fmt.Sprintf("%#v", spec)
	}
	return string(b)
}

// WithLogger points every client at l and returns r, for the engine to call
// once it knows where its own log goes.
func (r *Roles) WithLogger(l *slog.Logger) *Roles {
	if r == nil {
		return r
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.log = l
	for _, c := range []*Client{r.Review, r.Triage, r.Validate, r.Router} {
		c.setLog(l)
	}
	for _, c := range r.clients {
		c.setLog(l)
	}
	return r
}

// setLog points a client and its fallback at l.
//
// The fallback is reached only through its primary, so it is never in the
// roster the loop above walks. Left out, a fallback's stalls and retries go to
// a discarding logger, which is silence in the one place this feature exists
// to make visible.
func (c *Client) setLog(l *slog.Logger) {
	for ; c != nil; c = c.fallback {
		c.Log = l
		if c.retries != nil {
			c.retries.set(l)
		}
	}
}

// SetLogger points this client, its fallback and their retry observers at l.
//
// Exported because not every client comes from Roles: fix and respond build
// one directly, and assigning the Log field alone leaves the SDK's retries
// writing nowhere, which is the silence this observer exists to end.
func (c *Client) SetLogger(l *slog.Logger) { c.setLog(l) }

// logger is Log, or a discarding logger.
func (c *Client) logger() *slog.Logger {
	if c != nil && c.Log != nil {
		return c.Log
	}
	return slog.New(slog.DiscardHandler)
}

// Validator returns the client the expert-validation pass speaks through,
// falling back to the review client.
//
// The fallback is what makes validation A/B-able by flipping one config field:
// a harness that wires Roles itself and never heard of this role still gets a
// working validation pass, and validating with the reviewing model is the
// honest default when nothing else was named.
func (r *Roles) Validator() *Client {
	if r == nil {
		return nil
	}
	if r.Validate != nil {
		return r.Validate
	}
	return r.Review
}

// BuildRoles constructs every client a review run needs. Building them all up
// front means a misconfigured triage or validation model fails immediately
// rather than after the expensive review calls have already been paid for.
func BuildRoles(cfg *config.Config) (*Roles, error) {
	return BuildRolesContext(context.Background(), cfg)
}

// BuildRolesContext bounds credential resolution for every role by ctx.
func BuildRolesContext(ctx context.Context, cfg *config.Config) (*Roles, error) {
	build := func(spec config.ModelSpec) (*Client, error) { return BuildContext(ctx, spec) }
	review, err := build(cfg.Models.ResolveModel(config.RoleReview))
	if err != nil {
		return nil, fmt.Errorf("review model: %w", err)
	}

	triage, err := build(cfg.Models.ResolveModel(config.RoleTriage))
	if err != nil {
		return nil, fmt.Errorf("triage model: %w", err)
	}

	validate, err := build(cfg.Models.ResolveModel(config.RoleValidate))
	if err != nil {
		return nil, fmt.Errorf("validation model: %w", err)
	}

	roles := &Roles{Review: review, Triage: triage, Validate: validate, Build: build}

	if spec, ok := cfg.Models.ResolveRouter(); ok && cfg.Models.NeedsRouter() {
		if roles.Router, err = build(spec); err != nil {
			return nil, fmt.Errorf("router model: %w", err)
		}
	}
	// Route and ensemble models are built here rather than on first use so
	// a misnamed provider fails before any review runs, the way the roles
	// do, instead of on the first batch that happens to match.
	for _, r := range cfg.Models.Routes {
		if _, err := roles.For(cfg.Models.ResolveRoute(r)); err != nil {
			return nil, fmt.Errorf("route %q review model: %w", r.Name, err)
		}
		for _, spec := range cfg.Models.ResolveEnsemble(&r) {
			if _, err := roles.For(spec); err != nil {
				return nil, fmt.Errorf("route %q ensemble model: %w", r.Name, err)
			}
		}
	}
	for _, spec := range cfg.Models.ResolveEnsemble(nil) {
		if _, err := roles.For(spec); err != nil {
			return nil, fmt.Errorf("ensemble model: %w", err)
		}
	}

	return roles, nil
}

// CallOptions renders the spec's generation parameters as SDK call options.
func (c *Client) CallOptions() []llms.CallOption { return callOptions(c.Spec, c.noTemperature.Load()) }

// CallOptionsWith is CallOptions with the temperature and the reasoning level
// chosen by the caller, for a stage that samples differently from the model's
// own configuration. A nil temperature or an empty level keeps the model's.
func (c *Client) CallOptionsWith(temperature *float64, reasoning config.ReasoningLevel) []llms.CallOption {
	spec := c.Spec
	if temperature != nil {
		spec.Temperature = temperature
	}
	if reasoning != "" {
		spec.Reasoning = reasoning
	}
	return callOptions(spec, c.noTemperature.Load())
}

// OmitsTemperature reports whether this client has learned that its model takes
// no temperature, so a caller building its own options leaves one out.
func (c *Client) OmitsTemperature() bool { return c.noTemperature.Load() }

// RejectsTemperature reports whether err is OpenRouter's refusal of a request
// whose temperature no endpoint for the model takes, which require_parameters
// turns into a failed review on the newest OpenAI and Anthropic models. A caller
// that sees true sends the call again with [WithoutTemperature]. It only
// classifies: the router's words name no parameter, so the client learns that
// its model takes none from a retry that succeeds, through [Client.NoteNoTemperature].
func (c *Client) RejectsTemperature(err error, call []llms.CallOption) bool {
	if err == nil || llms.ApplyOptions(call...).Temperature == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no endpoints found") && strings.Contains(msg, "parameters")
}

// NoteNoTemperature records that a call without a temperature succeeded where
// the same call with one was refused, so later calls leave the temperature out
// from the start.
func (c *Client) NoteNoTemperature() { c.noTemperature.Store(true) }

// RefusesReasoningOff reports whether err is a provider's refusal to turn
// reasoning off for the model. The refusal is final for that model: the same
// request is refused every time.
func RefusesReasoningOff(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "reasoning is mandatory for this endpoint")
}

// ReasoningOptions is call, with reasoning at the model's lowest effort in place of off when
// this client has learned the model cannot be told to stop and call asks for it off. A caller
// that talks to the model without Client's own retries uses it so a tool loop is not refused
// on every step.
func (c *Client) ReasoningOptions(call []llms.CallOption) []llms.CallOption {
	if c.reasoningMandatory.Load() && askedReasoningOff(call) {
		return c.mandatoryRetryOptions(call)
	}
	return call
}

// RetryReasoning decides whether a request that was refused is sent again. It is when err is
// a provider's refusal to turn reasoning off and call asked for it; the refusal is learned,
// and the options returned ask for the lowest effort instead.
func (c *Client) RetryReasoning(err error, call []llms.CallOption) ([]llms.CallOption, bool) {
	if !RefusesReasoningOff(err) || !askedReasoningOff(call) {
		return nil, false
	}
	c.reasoningMandatory.Store(true)
	c.logger().Warn("the model cannot turn reasoning off; sending again at its lowest effort", "model", c.String())
	return c.mandatoryRetryOptions(call), true
}

// ReasoningIsMandatory reports whether this client has learned that its model
// cannot be told to stop reasoning.
func (c *Client) ReasoningIsMandatory() bool { return c.reasoningMandatory.Load() }

// RefusesForcedToolChoice reports whether err is a provider's 4xx refusal of a
// forced tool_choice ("required" or a named function). Transport failures,
// rate limits, 5xx errors, and unrelated 400s return false so transient issues
// never permanently downgrade the shared client.
func RefusesForcedToolChoice(err error) bool {
	if err == nil {
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return false
	}
	var apiErr *llms.APIError
	if errors.As(err, &apiErr) {
		if apiErr.StatusCode == 429 || apiErr.StatusCode < 400 || apiErr.StatusCode >= 500 {
			return false
		}
	}
	lower := strings.ToLower(err.Error())
	if !strings.Contains(lower, "tool_choice") && !strings.Contains(lower, "tool choice") {
		return false
	}
	for _, transient := range []string{
		"rate limit", "rate_limit", "too many requests", "overloaded",
		"timeout", "timed out", "deadline exceeded", "temporarily",
	} {
		if strings.Contains(lower, transient) {
			return false
		}
	}
	for _, signal := range []string{
		"not supported", "does not support", "unsupported", "not allowed",
		"invalid", "must be", "cannot", "only \"auto\"", "only 'auto'", "only auto",
	} {
		if strings.Contains(lower, signal) {
			return true
		}
	}
	return false
}

// ToolChoiceOptions returns msgs and call with forced tool_choice downgraded to
// "auto" plus a closing directive when this client has learned its endpoint
// rejects forced tool_choice. Offered tools stay intact so KV prefix caches
// remain valid across turns.
func (c *Client) ToolChoiceOptions(msgs []llms.Message, call []llms.CallOption) ([]llms.Message, []llms.CallOption) {
	if !c.forcedToolChoiceUnsupported.Load() {
		return msgs, call
	}
	tc, forced := askedForcedToolChoice(call)
	if !forced {
		return msgs, call
	}
	return downgradeToolChoice(msgs, call, tc)
}

// RetryToolChoice decides whether a request refused for forced tool_choice
// should be resent with tool_choice="auto" and a short directive on the last
// user turn. Once learned, later calls downgrade upfront via ToolChoiceOptions.
func (c *Client) RetryToolChoice(err error, msgs []llms.Message, call []llms.CallOption) ([]llms.Message, []llms.CallOption, bool) {
	if !RefusesForcedToolChoice(err) {
		return nil, nil, false
	}
	tc, forced := askedForcedToolChoice(call)
	if !forced {
		return nil, nil, false
	}
	c.forcedToolChoiceUnsupported.Store(true)
	c.logger().Warn("the model does not support forced tool_choice; sending again with auto",
		"model", c.String(), "mode", tc.Mode, "tool", tc.Tool)
	nextMsgs, nextOpts := downgradeToolChoice(msgs, call, tc)
	return nextMsgs, nextOpts, true
}

// ForcedToolChoiceUnsupported reports whether this client has learned that its
// endpoint rejects forced tool_choice ("required" or a named function).
func (c *Client) ForcedToolChoiceUnsupported() bool { return c.forcedToolChoiceUnsupported.Load() }

func askedForcedToolChoice(call []llms.CallOption) (*llms.ToolChoice, bool) {
	tc := llms.ApplyOptions(call...).ToolChoice
	if tc == nil {
		return nil, false
	}
	if tc.Mode == llms.ToolChoiceRequired || tc.Mode == llms.ToolChoiceTool {
		return tc, true
	}
	return nil, false
}

func downgradeToolChoice(msgs []llms.Message, call []llms.CallOption, tc *llms.ToolChoice) ([]llms.Message, []llms.CallOption) {
	nextOpts := append(slices.Clone(call), llms.WithToolChoiceAuto())
	directive := "You must respond with a tool call now."
	if tc != nil && tc.Mode == llms.ToolChoiceTool && tc.Tool != "" {
		directive = "Call only the " + tc.Tool + " tool now."
	}
	nextMsgs := slices.Clone(msgs)
	if n := len(nextMsgs); n > 0 && nextMsgs[n-1].Role == llms.RoleUser {
		if !strings.HasSuffix(strings.TrimSpace(nextMsgs[n-1].Content), directive) {
			if strings.TrimSpace(nextMsgs[n-1].Content) == "" {
				nextMsgs[n-1].Content = directive
			} else {
				nextMsgs[n-1].Content += "\n\n" + directive
			}
		}
	} else {
		nextMsgs = append(nextMsgs, llms.Message{Role: llms.RoleUser, Content: directive})
	}
	return nextMsgs, nextOpts
}

// WithoutTemperature returns call with its temperature unset. Options apply in
// order, so appending the unset is enough and no earlier option is edited.
func WithoutTemperature(call []llms.CallOption) []llms.CallOption {
	return append(slices.Clone(call), func(o *llms.CallOptions) { o.Temperature = nil })
}

// callOptions renders a spec's generation parameters as SDK call options. A
// temperature the model has been found to refuse is left out.
func callOptions(spec config.ModelSpec, omitTemperature bool) []llms.CallOption {
	var opts []llms.CallOption

	if spec.Temperature != nil && !omitTemperature {
		opts = append(opts, llms.WithTemperature(*spec.Temperature))
	}
	if r, ok := reasoningOption(spec.Reasoning); ok {
		opts = append(opts, r)
	}
	if strings.EqualFold(strings.TrimSpace(spec.Provider), "llamacpp") && spec.Reasoning == config.ReasoningOff {
		// llama-server ignores the SDK's thinking.type switch and reads
		// chat_template_kwargs.enable_thinking and reasoning_effort instead.
		opts = append(opts,
			llms.WithExtraBodyParam("chat_template_kwargs", map[string]any{"enable_thinking": false}),
			llms.WithExtraBodyParam("reasoning_effort", "none"),
		)
	}
	if strings.EqualFold(spec.Provider, "openrouter") {
		if spec.Reasoning == config.ReasoningOff {
			// The SDK's neutral switch emits thinking.type, while OpenRouter
			// routes its own reasoning.enabled field to upstream providers.
			opts = append(opts, llms.WithExtraBodyParam("reasoning", map[string]any{"enabled": false}))
		}
		// OpenRouter routes each request to whichever endpoint it likes, and
		// many ignore parameters they do not support. require_parameters
		// makes the router pick an endpoint that honours reasoning and
		// max_tokens, so a caller who asked for no reasoning gets a provider
		// that obeys instead of one that thinks for minutes and answers in
		// truncated prose. Pins restrict the same routing request.
		routing := map[string]any{
			"require_parameters": true,
		}
		if len(spec.Providers) > 0 {
			routing["only"] = append([]string(nil), spec.Providers...)
			routing["allow_fallbacks"] = false
		}
		opts = append(opts, llms.WithExtraBodyParam("provider", routing))
	}
	if len(spec.Providers) > 0 && !strings.EqualFold(spec.Provider, "openrouter") {
		// OpenRouter's provider routing. "only" restricts the candidate set;
		// "order" ranks whatever set the other filters leave, which is not the
		// same thing and was the bug. With order plus allow_fallbacks false,
		// a request whose ranked providers were filtered out for any other
		// reason ends with nothing left, and OpenRouter answers "No endpoints
		// found" rather than using the pin. The routing funnel showed the
		// fallback filter taking eleven endpoints to zero for a pin whose
		// providers all served the model. See issue #46.
		//
		// allow_fallbacks stays false: "only" bounds which providers may be
		// chosen, and this is what stops the router serving the request from
		// outside that list when none of them is available.
		opts = append(opts, llms.WithExtraBodyParam("provider", map[string]any{
			"only":            append([]string(nil), spec.Providers...),
			"allow_fallbacks": false,
		}))
	}
	switch {
	case spec.MaxTokens > 0:
		opts = append(opts, llms.WithMaxTokens(spec.MaxTokens))
	case (strings.EqualFold(strings.TrimSpace(spec.Provider), "openrouter") || strings.EqualFold(strings.TrimSpace(spec.Provider), ProviderNitpick)) && spec.Reasoning != config.ReasoningOff:
		// A reasoning model with no cap can think for the whole call timeout.
		// DeepSeek V4 Flash on a 330 KB prompt gave no answer in 300s at the
		// default and at effort minimal, and took 157s and 182s at effort low
		// (tens of thousands of reasoning tokens), because upstreams accept
		// the effort and ignore it. Gateway aliases can back the same models,
		// so they share this first-attempt cap. max_tokens counts reasoning
		// tokens, so a cap ends the runaway in tens of seconds, and the empty
		// answer at the cap is already retried once with reasoning off. See
		// issue #214.
		opts = append(opts, llms.WithMaxTokens(firstAttemptMaxTokens))
	case strings.EqualFold(strings.TrimSpace(spec.Provider), "anthropic"):
		// Anthropic's API requires max_tokens, and the SDK fills an unset
		// one with 4,096, a cap a reasoning model's thinking exhausts on
		// an ordinary review. Every other provider is sent no cap at all
		// when none is configured, so the model's own maximum applies;
		// this is the closest the direct Anthropic path can get without
		// asking the API what each model's maximum is.
		opts = append(opts, llms.WithMaxTokens(anthropicUnsetMaxTokens))
	}
	if tier := strings.TrimSpace(spec.ServiceTier); tier != "" {
		opts = append(opts, llms.WithExtraBodyParam("service_tier", tier))
	}
	return opts
}

// firstAttemptMaxTokens caps an OpenRouter request that set no max_tokens and
// did not turn reasoning off. It is the size the stall and credit retries
// already use, which is large enough for any review this tool asks for.
const firstAttemptMaxTokens = creditCappedMaxTokens

// anthropicUnsetMaxTokens is sent to the direct Anthropic provider when no
// max_tokens is configured, in place of the SDK's 4,096. It is below the
// output maximum of every current Claude model, so it never causes a
// request to be rejected, and it is a floor against the SDK's default, not
// a ceiling this project chose for the model.
const anthropicUnsetMaxTokens = 32768

// Timeout returns the per-request timeout, or zero when unset.
func (c *Client) Timeout() time.Duration { return c.Spec.Timeout }

// providerConfig builds the SDK config for a spec, credential and all.
//
// Shared with the embedding client, which needs the same endpoint rules and
// the same credential order and none of the chat machinery around them. Split
// out rather than duplicated: a credential order that differs between two call
// sites is one that will differ in the wrong direction eventually.
func providerConfig(ctx context.Context, spec config.ModelSpec) (llms.Config, error) {
	cfg := llms.Config{
		Model:   strings.TrimSpace(spec.Model),
		BaseURL: strings.TrimSpace(spec.BaseURL),
		Timeout: spec.Timeout,
		Extra:   spec.Extra,

		// Opt-in only. Providers that target localhost by design (ollama,
		// llamacpp) enable this themselves, so leaving it off here does not
		// break the ordinary local-model path.
		AllowPrivateIPs: spec.AllowPrivateEndpoint,
		// The SDK split plain-HTTP from private-IP access in v5; the config
		// documents allow_private_endpoint as granting both.
		AllowHTTP: spec.AllowPrivateEndpoint,
	}
	// Credential resolution: the keystore and a secret manager before the
	// environment, and the SDK's own conventional variable only when none of
	// them said anything. See credential.go for the order and why.
	switch key, ok, err := resolveCredential(ctx, spec, nil); {
	case err != nil:
		return llms.Config{}, fmt.Errorf("model %s/%s: %w", spec.Provider, spec.Model, err)
	case ok:
		cfg.APIKey = key
	}
	return cfg, nil
}

// reasoningOption renders a configured reasoning level as a call option.
//
// Unset sends nothing, so a model keeps whatever it does by default. That is
// the shipped behaviour and the only one any number in docs/findings.md was
// measured under: sending a level nobody asked for would change every
// published result without changing the document that reports it.
func reasoningOption(level config.ReasoningLevel) (llms.CallOption, bool) {
	switch level {
	case "":
		return nil, false
	case config.ReasoningOff:
		// A portable "do not think". Providers with a boolean switch honour it
		// verbatim; those that only take a budget see zero effort and zero
		// tokens, which is the same request.
		off := false
		return llms.WithReasoning(llms.ReasoningConfig{Enabled: &off}), true
	default:
		return llms.WithReasoningEffort(llms.ReasoningEffort(level)), true
	}
}
