package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/nitpick-oss/nitpick/internal/server"
	"github.com/nitpick-oss/nitpick/internal/server/access"
	"github.com/nitpick-oss/nitpick/internal/telemetry"
)

// Prefix is the path the component owns. The admin API sits under it and not under
// /v1/admin/, because that prefix belongs to the access component and two components may not
// claim one.
const Prefix = "/v1/gateway/"

// maxBody bounds a request body. A provider with its key, or a model with its price, is a few
// hundred bytes.
const maxBody = 16 << 10

// Component is the gateway's HTTP surface. Today that is the administrator's side: the
// providers, the models and their prices, the spend caps, the raises and requests that move
// them, and the usage. Every route needs the admin role of a signed-in session. The route that
// makes a model call is added beside these.
type Component struct {
	store  *Store
	tokens server.TokenSource
	oidc   *server.OIDCAuthorizer
	tracer telemetry.Tracer
}

// NewComponent returns the component over a store. tokens finds the gateway tokens that
// callers present; a component with none answers every caller 401, which is what an
// administrator-only deployment wants.
func NewComponent(store *Store, tokens server.TokenSource) *Component {
	return &Component{store: store, tokens: tokens}
}

// WithOIDC enables workload OIDC authentication on caller gateway routes and
// returns the component.
func (c *Component) WithOIDC(auth *server.OIDCAuthorizer) *Component {
	c.oidc = auth
	return c
}

// Name implements server.Component.
func (c *Component) Name() string { return "gateway" }

// Prefixes implements server.Component.
func (c *Component) Prefixes() []string { return []string{Prefix} }

// Health implements server.Component.
func (c *Component) Health(ctx context.Context) error { return c.store.Health(ctx) }

// Routes implements server.Component.
func (c *Component) Routes() []server.Route {
	h := func(f http.HandlerFunc) http.Handler { return f }
	admin := access.RoleAdmin
	routes := []server.Route{
		{Pattern: "GET /v1/gateway/admin/options", Need: admin, Handler: h(c.options)},
		{Pattern: "GET /v1/gateway/admin/providers", Need: admin, Handler: h(c.providers)},
		{Pattern: "POST /v1/gateway/admin/providers", Need: admin, Handler: h(c.createProvider)},
		{Pattern: "PUT /v1/gateway/admin/providers/{id}", Need: admin, Handler: h(c.updateProvider)},
		{Pattern: "DELETE /v1/gateway/admin/providers/{id}", Need: admin, Handler: h(c.deleteProvider)},
		{Pattern: "GET /v1/gateway/admin/providers/{id}/models", Need: admin, Handler: h(c.listProviderModels)},
		{Pattern: "GET /v1/gateway/admin/models", Need: admin, Handler: h(c.models)},
		{Pattern: "POST /v1/gateway/admin/models", Need: admin, Handler: h(c.createModel)},
		{Pattern: "PUT /v1/gateway/admin/models/{id}", Need: admin, Handler: h(c.updateModel)},
		{Pattern: "DELETE /v1/gateway/admin/models/{id}", Need: admin, Handler: h(c.deleteModel)},
	}
	routes = append(routes, c.budgetRoutes()...)
	return append(routes, c.callerRoutes()...)
}

func actor(r *http.Request) string {
	if id, ok := server.IdentityFrom(r.Context()); ok {
		return id.Provider + ":" + id.Subject
	}
	return ""
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// decode reads a JSON body into v, refusing unknown fields. The error it returns is the same
// whatever was wrong and never repeats the body, which may carry an API key.
func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return errors.New("the body is not what this route takes")
	}
	return nil
}

// refuse answers a failed change and records it. A refusal for bad input says why, since the
// message describes the input and never repeats it; any other failure is a store fault and says
// only that, because its text may name a table or a driver.
func (c *Component) refuse(w http.ResponseWriter, r *http.Request, action, target string, err error) {
	by := actor(r)
	switch {
	case errors.Is(err, ErrInvalid):
		c.store.deny(r.Context(), by, action, target, err)
		fail(w, http.StatusBadRequest, sentence(err))
	case errors.Is(err, ErrConflict):
		c.store.deny(r.Context(), by, action, target, err)
		fail(w, http.StatusConflict, err.Error())
	case errors.Is(err, ErrNotFound):
		fail(w, http.StatusNotFound, "there is no such "+target)
	default:
		c.store.fail(action, err)
		c.store.event(r.Context(), by, action, target, "error", "")
		fail(w, http.StatusInternalServerError, "the gateway could not do that")
	}
}

// sentence is what an error says, without the kind of error that wraps it. The kind is for errors.Is. The
// administrator reads the sentence, and "invalid: a raise must end in the future" has a word too many.
func sentence(err error) string {
	return strings.TrimPrefix(err.Error(), ErrInvalid.Error()+": ")
}

func id(r *http.Request) (uint, bool) {
	n, err := strconv.ParseUint(r.PathValue("id"), 10, 32)
	return uint(n), err == nil && n > 0
}

type kindInfo struct {
	Kind             Kind   `json:"kind"`
	SuggestedBaseURL string `json:"suggested_base_url"`
	Catalog          bool   `json:"catalog"`
	Local            bool   `json:"local"`
}

func (c *Component) options(w http.ResponseWriter, _ *http.Request) {
	kinds := make([]kindInfo, 0, len(Kinds()))
	for _, k := range Kinds() {
		kinds = append(kinds, kindInfo{Kind: k, SuggestedBaseURL: SuggestedBaseURL(k), Catalog: CatalogCovers(k), Local: k == KindOllama})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"kinds":           kinds,
		"catalog_version": CatalogVersion(),
		"current_key":     c.store.sealer.CurrentID(),
	})
}

func (c *Component) providers(w http.ResponseWriter, r *http.Request) {
	ps, err := c.store.Providers(r.Context())
	if err != nil {
		c.refuse(w, r, "gateway.provider.list", "provider", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"providers": ps})
}

type providerBody struct {
	Name         string `json:"name"`
	Kind         Kind   `json:"kind"`
	BaseURL      string `json:"base_url"`
	APIKey       string `json:"api_key"`
	AllowPrivate bool   `json:"allow_private"`

	AllowAllModels bool       `json:"allow_all_models"`
	DefaultPrice   *priceBody `json:"default_price"`
	CeilingPrice   *priceBody `json:"ceiling_price"`
}

func (c *Component) createProvider(w http.ResponseWriter, r *http.Request) {
	var b providerBody
	if err := decode(r, &b); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	def, err := b.DefaultPrice.card()
	if err != nil {
		c.refuse(w, r, "gateway.provider.create", "provider", err)
		return
	}
	ceil, err := b.CeilingPrice.card()
	if err != nil {
		c.refuse(w, r, "gateway.provider.create", "provider", err)
		return
	}
	in := NewProvider{Name: b.Name, Kind: b.Kind, BaseURL: b.BaseURL, APIKey: b.APIKey, AllowPrivate: b.AllowPrivate,
		AllowAllModels: b.AllowAllModels, DefaultPrice: def, CeilingPrice: ceil}
	p, err := c.store.CreateProvider(r.Context(), in, actor(r))
	if err != nil {
		c.refuse(w, r, "gateway.provider.create", "provider", err)
		return
	}
	writeJSON(w, http.StatusCreated, p)
}

type providerPatchBody struct {
	Enabled           *bool      `json:"enabled"`
	BaseURL           *string    `json:"base_url"`
	AllowPrivate      *bool      `json:"allow_private"`
	APIKey            *string    `json:"api_key"`
	AllowAllModels    *bool      `json:"allow_all_models"`
	DefaultPrice      *priceBody `json:"default_price"`
	ClearDefaultPrice bool       `json:"clear_default_price"`
	CeilingPrice      *priceBody `json:"ceiling_price"`
	ClearCeilingPrice bool       `json:"clear_ceiling_price"`
}

func (c *Component) updateProvider(w http.ResponseWriter, r *http.Request) {
	pid, ok := id(r)
	if !ok {
		fail(w, http.StatusNotFound, "there is no such provider")
		return
	}
	var b providerPatchBody
	if err := decode(r, &b); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	def, err := b.DefaultPrice.card()
	if err != nil {
		c.refuse(w, r, "gateway.provider.update", "provider", err)
		return
	}
	ceil, err := b.CeilingPrice.card()
	if err != nil {
		c.refuse(w, r, "gateway.provider.update", "provider", err)
		return
	}
	patch := ProviderPatch{Enabled: b.Enabled, BaseURL: b.BaseURL, AllowPrivate: b.AllowPrivate, APIKey: b.APIKey,
		AllowAllModels: b.AllowAllModels, DefaultPrice: def, ClearDefaultPrice: b.ClearDefaultPrice,
		CeilingPrice: ceil, ClearCeilingPrice: b.ClearCeilingPrice}
	p, err := c.store.UpdateProvider(r.Context(), pid, patch, actor(r))
	if err != nil {
		c.refuse(w, r, "gateway.provider.update", "provider", err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (c *Component) deleteProvider(w http.ResponseWriter, r *http.Request) {
	pid, ok := id(r)
	if !ok {
		fail(w, http.StatusNotFound, "there is no such provider")
		return
	}
	if err := c.store.DeleteProvider(r.Context(), pid, actor(r)); err != nil {
		c.refuse(w, r, "gateway.provider.delete", "provider", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// listProviderModels lists what a provider offers, for the page that adds a model to pick from. It makes a
// call to the provider with the provider's key, which is why it is for an administrator, and it is not
// audited: it changes nothing.
func (c *Component) listProviderModels(w http.ResponseWriter, r *http.Request) {
	pid, ok := id(r)
	if !ok {
		fail(w, http.StatusNotFound, "there is no such provider")
		return
	}
	l, err := c.store.ListModels(r.Context(), pid)
	if err != nil {
		c.refuse(w, r, "gateway.provider.models", "provider", err)
		return
	}
	writeJSON(w, http.StatusOK, l)
}

func (c *Component) models(w http.ResponseWriter, r *http.Request) {
	ms, err := c.store.Models(r.Context())
	if err != nil {
		c.refuse(w, r, "gateway.model.list", "model", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"models": ms, "catalog_version": CatalogVersion()})
}

// priceBody is a price on the wire. Every rate is a pointer so that "not given" is told apart
// from zero, which is a real price.
type priceBody struct {
	Input      *float64 `json:"input"`
	Output     *float64 `json:"output"`
	CacheRead  *float64 `json:"cache_read"`
	CacheWrite *float64 `json:"cache_write"`
}

func (p *priceBody) card() (*Card, error) {
	if p == nil {
		return nil, nil
	}
	c, err := checkAdminCard(p.Input, p.Output, p.CacheRead, p.CacheWrite)
	if err != nil {
		return nil, invalid("%s", err)
	}
	if c == nil {
		return nil, invalid("a price needs both an input and an output rate")
	}
	return c, nil
}

type modelBody struct {
	ProviderID      uint       `json:"provider_id"`
	Alias           string     `json:"alias"`
	UpstreamModel   string     `json:"upstream_model"`
	Enabled         *bool      `json:"enabled"`
	Price           *priceBody `json:"price"`
	MaxOutputTokens *int       `json:"max_output_tokens"`
}

func (c *Component) createModel(w http.ResponseWriter, r *http.Request) {
	var b modelBody
	if err := decode(r, &b); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	card, err := b.Price.card()
	if err != nil {
		c.refuse(w, r, "gateway.model.create", "model", err)
		return
	}
	in := NewModel{ProviderID: b.ProviderID, Alias: b.Alias, UpstreamModel: b.UpstreamModel, Enabled: b.Enabled == nil || *b.Enabled,
		Price: card, MaxOutputTokens: b.MaxOutputTokens}
	m, err := c.store.CreateModel(r.Context(), in, actor(r))
	if err != nil {
		c.refuse(w, r, "gateway.model.create", "model", err)
		return
	}
	writeJSON(w, http.StatusCreated, m)
}

type modelPatchBody struct {
	Enabled              *bool      `json:"enabled"`
	UpstreamModel        *string    `json:"upstream_model"`
	Price                *priceBody `json:"price"`
	ClearPrice           bool       `json:"clear_price"`
	MaxOutputTokens      *int       `json:"max_output_tokens"`
	ClearMaxOutputTokens bool       `json:"clear_max_output_tokens"`
}

func (c *Component) updateModel(w http.ResponseWriter, r *http.Request) {
	mid, ok := id(r)
	if !ok {
		fail(w, http.StatusNotFound, "there is no such model")
		return
	}
	var b modelPatchBody
	if err := decode(r, &b); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	card, err := b.Price.card()
	if err != nil {
		c.refuse(w, r, "gateway.model.update", "model", err)
		return
	}
	m, err := c.store.UpdateModel(r.Context(), mid, ModelPatch{Enabled: b.Enabled, UpstreamModel: b.UpstreamModel, Price: card,
		ClearPrice: b.ClearPrice, MaxOutputTokens: b.MaxOutputTokens, ClearMaxOutput: b.ClearMaxOutputTokens}, actor(r))
	if err != nil {
		c.refuse(w, r, "gateway.model.update", "model", err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func (c *Component) deleteModel(w http.ResponseWriter, r *http.Request) {
	mid, ok := id(r)
	if !ok {
		fail(w, http.StatusNotFound, "there is no such model")
		return
	}
	if err := c.store.DeleteModel(r.Context(), mid, actor(r)); err != nil {
		c.refuse(w, r, "gateway.model.delete", "model", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

var _ server.Component = (*Component)(nil)
