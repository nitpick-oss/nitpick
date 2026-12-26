package gateway

import (
	"errors"
	"net/http"

	"github.com/nitpick-oss/nitpick/internal/server"
)

// callerRoutes are the routes a person's machine uses, with a gateway token. Each answers in the
// shape an OpenAI-compatible client reads, so the SDK's error handling classifies what it is told.
func (c *Component) callerRoutes() []server.Route {
	h := func(f http.HandlerFunc) http.Handler { return f }
	return []server.Route{
		{Pattern: "POST /v1/gateway/chat/completions", Handler: h(c.chat)},
		{Pattern: "POST /v1/gateway/embeddings", Handler: h(c.embeddings)},
		{Pattern: "GET /v1/gateway/models", Handler: h(c.callableModels)},
		{Pattern: "GET /v1/gateway/standing", Handler: h(c.standing)},
		{Pattern: "POST /v1/gateway/requests", Handler: h(c.askForMore)},
		{Pattern: "GET /v1/gateway/requests", Handler: h(c.myRequests)},
	}
}

func (c *Component) callerOnly(w http.ResponseWriter, r *http.Request) (caller, bool) {
	who, status, msg := c.authenticate(r)
	if status != 0 {
		if status == http.StatusUnauthorized {
			w.Header().Set("WWW-Authenticate", `Bearer realm="nitpick gateway"`)
		}
		openAIError(w, status, "authentication_error", "invalid_token", msg)
		return caller{}, false
	}
	return who, true
}

// callableModels is the list the OpenAI API calls /models, with the price of each.
func (c *Component) callableModels(w http.ResponseWriter, r *http.Request) {
	if _, ok := c.callerOnly(w, r); !ok {
		return
	}
	ms, err := c.store.Callable(r.Context())
	if err != nil {
		c.store.fail("list the models", err)
		openAIError(w, http.StatusInternalServerError, "server_error", "gateway_error", "the gateway could not list the models")
		return
	}
	data := make([]map[string]any, 0, len(ms))
	for _, m := range ms {
		data = append(data, map[string]any{"id": m.Alias, "object": "model", "owned_by": m.Provider,
			"price_source": m.PriceSource, "input_usd_per_million": m.InputUSD, "output_usd_per_million": m.OutputUSD})
	}
	open, err := c.store.PassThroughs(r.Context())
	if err != nil {
		c.store.fail("list the pass-through providers", err)
		openAIError(w, http.StatusInternalServerError, "server_error", "gateway_error", "the gateway could not list the models")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data, "allow_all_models": open})
}

// standing is where the caller stands against each cap that applies to them.
func (c *Component) standing(w http.ResponseWriter, r *http.Request) {
	who, ok := c.callerOnly(w, r)
	if !ok {
		return
	}
	st, err := c.store.StandingsFor(r.Context(), who.payer())
	if err != nil {
		c.store.fail("read a standing", err)
		openAIError(w, http.StatusInternalServerError, "server_error", "gateway_error", "the gateway could not read your budgets")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"person": who.Subject, "budgets": st})
}

type askBody struct {
	Window  Window  `json:"window"`
	WantUSD float64 `json:"want_usd"`
	Note    string  `json:"note"`
}

// askForMore records a request for room. The person is whoever the token speaks for, and the body
// has no field to name another.
func (c *Component) askForMore(w http.ResponseWriter, r *http.Request) {
	who, ok := c.callerOnly(w, r)
	if !ok {
		return
	}
	var b askBody
	if err := decode(r, &b); err != nil {
		openAIError(w, http.StatusBadRequest, "invalid_request_error", "bad_body", err.Error())
		return
	}
	want, err := ParseDollars(b.WantUSD)
	if err != nil {
		openAIError(w, http.StatusBadRequest, "invalid_request_error", "bad_amount", err.Error())
		return
	}
	req, err := c.store.AskForMoreAs(r.Context(), who.payer(), b.Window, want, b.Note)
	switch {
	case err == nil:
		writeJSON(w, http.StatusCreated, req)
	case errors.Is(err, ErrInvalid):
		openAIError(w, http.StatusBadRequest, "invalid_request_error", "bad_request", sentence(err))
	case errors.Is(err, ErrConflict):
		openAIError(w, http.StatusConflict, "invalid_request_error", "too_many_requests_open", err.Error())
	default:
		c.store.fail("record a request for more", err)
		openAIError(w, http.StatusInternalServerError, "server_error", "gateway_error", "the gateway could not record your request")
	}
}

func (c *Component) myRequests(w http.ResponseWriter, r *http.Request) {
	who, ok := c.callerOnly(w, r)
	if !ok {
		return
	}
	rs, err := c.store.MyRequests(r.Context(), who.payer())
	if err != nil {
		c.store.fail("list a person's requests", err)
		openAIError(w, http.StatusInternalServerError, "server_error", "gateway_error", "the gateway could not list your requests")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"requests": rs})
}
