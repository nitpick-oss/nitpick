package gateway

import (
	"net/http"
	"strconv"
	"time"

	"github.com/nitpick-oss/nitpick/internal/server"
	"github.com/nitpick-oss/nitpick/internal/server/access"
)

// budgetRoutes are the administrator's side of spend caps: the budgets, the raises that lift
// them, the requests people make for more, and what has been spent.
func (c *Component) budgetRoutes() []server.Route {
	h := func(f http.HandlerFunc) http.Handler { return f }
	admin := access.RoleAdmin
	return []server.Route{
		{Pattern: "GET /v1/gateway/admin/budgets", Need: admin, Handler: h(c.budgets)},
		{Pattern: "PUT /v1/gateway/admin/budgets", Need: admin, Handler: h(c.setBudget)},
		{Pattern: "DELETE /v1/gateway/admin/budgets/{id}", Need: admin, Handler: h(c.deleteBudget)},
		{Pattern: "GET /v1/gateway/admin/raises", Need: admin, Handler: h(c.raises)},
		{Pattern: "POST /v1/gateway/admin/raises", Need: admin, Handler: h(c.createRaise)},
		{Pattern: "DELETE /v1/gateway/admin/raises/{id}", Need: admin, Handler: h(c.revokeRaise)},
		{Pattern: "GET /v1/gateway/admin/requests", Need: admin, Handler: h(c.requests)},
		{Pattern: "POST /v1/gateway/admin/requests/{id}/approve", Need: admin, Handler: h(c.approveRequest)},
		{Pattern: "POST /v1/gateway/admin/requests/{id}/deny", Need: admin, Handler: h(c.denyRequest)},
		{Pattern: "GET /v1/gateway/admin/usage", Need: admin, Handler: h(c.usage)},
	}
}

func (c *Component) budgets(w http.ResponseWriter, r *http.Request) {
	bs, err := c.store.Budgets(r.Context())
	if err != nil {
		c.refuse(w, r, "gateway.budget.list", "budget", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"budgets": bs, "windows": Windows()})
}

type budgetBody struct {
	Scope    string   `json:"scope"`
	Subject  string   `json:"subject"`
	Window   Window   `json:"window"`
	LimitUSD *float64 `json:"limit_usd"`
}

func (c *Component) setBudget(w http.ResponseWriter, r *http.Request) {
	var b budgetBody
	if err := decode(r, &b); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	if b.LimitUSD == nil {
		fail(w, http.StatusBadRequest, "a budget needs a limit_usd, which may be 0")
		return
	}
	limit, err := ParseDollars(*b.LimitUSD)
	if err != nil {
		c.refuse(w, r, "gateway.budget.set", "budget", invalid("%s", err))
		return
	}
	out, err := c.store.SetBudget(r.Context(), b.Scope, b.Subject, b.Window, limit, actor(r))
	if err != nil {
		c.refuse(w, r, "gateway.budget.set", "budget", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (c *Component) deleteBudget(w http.ResponseWriter, r *http.Request) {
	bid, ok := id(r)
	if !ok {
		fail(w, http.StatusNotFound, "there is no such budget")
		return
	}
	if err := c.store.DeleteBudget(r.Context(), bid, actor(r)); err != nil {
		c.refuse(w, r, "gateway.budget.delete", "budget", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (c *Component) raises(w http.ResponseWriter, r *http.Request) {
	rs, err := c.store.Raises(r.Context(), r.URL.Query().Get("all") == "1")
	if err != nil {
		c.refuse(w, r, "gateway.raise.list", "raise", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"raises": rs})
}

type raiseBody struct {
	Scope     string    `json:"scope"`
	Subject   string    `json:"subject"`
	Window    Window    `json:"window"`
	AddUSD    float64   `json:"add_usd"`
	ExpiresAt time.Time `json:"expires_at"`
	Reason    string    `json:"reason"`
}

func (c *Component) createRaise(w http.ResponseWriter, r *http.Request) {
	var b raiseBody
	if err := decode(r, &b); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	add, err := ParseDollars(b.AddUSD)
	if err != nil {
		c.refuse(w, r, "gateway.raise.create", "raise", invalid("%s", err))
		return
	}
	out, err := c.store.CreateRaise(r.Context(), NewRaise{Scope: b.Scope, Subject: b.Subject, Window: b.Window, Add: add, ExpiresAt: b.ExpiresAt, Reason: b.Reason}, actor(r))
	if err != nil {
		c.refuse(w, r, "gateway.raise.create", "raise", err)
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

func (c *Component) revokeRaise(w http.ResponseWriter, r *http.Request) {
	rid, ok := id(r)
	if !ok {
		fail(w, http.StatusNotFound, "there is no such raise")
		return
	}
	if err := c.store.RevokeRaise(r.Context(), rid, actor(r)); err != nil {
		c.refuse(w, r, "gateway.raise.revoke", "raise", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (c *Component) requests(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status")
	if status != "" && status != StatusPending && status != StatusApproved && status != StatusDenied {
		fail(w, http.StatusBadRequest, "the status must be pending, approved or denied")
		return
	}
	rs, err := c.store.Requests(r.Context(), status)
	if err != nil {
		c.refuse(w, r, "gateway.request.list", "request", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"requests": rs})
}

type approveBody struct {
	AddUSD    float64   `json:"add_usd"`
	ExpiresAt time.Time `json:"expires_at"`
	Note      string    `json:"note"`
}

func (c *Component) approveRequest(w http.ResponseWriter, r *http.Request) {
	rid, ok := id(r)
	if !ok {
		fail(w, http.StatusNotFound, "there is no such request")
		return
	}
	var b approveBody
	if err := decode(r, &b); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	add, err := ParseDollars(b.AddUSD)
	if err != nil {
		c.refuse(w, r, "gateway.request.decide", "request", invalid("%s", err))
		return
	}
	out, err := c.store.Decide(r.Context(), rid, Decision{Approve: true, Add: add, ExpiresAt: b.ExpiresAt, Note: b.Note}, actor(r))
	if err != nil {
		c.refuse(w, r, "gateway.request.decide", "request", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

type denyBody struct {
	Note string `json:"note"`
}

func (c *Component) denyRequest(w http.ResponseWriter, r *http.Request) {
	rid, ok := id(r)
	if !ok {
		fail(w, http.StatusNotFound, "there is no such request")
		return
	}
	var b denyBody
	if err := decode(r, &b); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	out, err := c.store.Decide(r.Context(), rid, Decision{Note: b.Note}, actor(r))
	if err != nil {
		c.refuse(w, r, "gateway.request.decide", "request", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (c *Component) usage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	to := time.Now().UTC()
	from := to.AddDate(0, 0, -30)
	if v := q.Get("days"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > MaxReportDays {
			fail(w, http.StatusBadRequest, "days must be from 1 to "+strconv.Itoa(MaxReportDays))
			return
		}
		from = to.AddDate(0, 0, -n)
	}
	rep, err := c.store.UsageReport(r.Context(), from, to, q.Get("subject"))
	if err != nil {
		c.refuse(w, r, "gateway.usage.read", "usage", err)
		return
	}
	writeJSON(w, http.StatusOK, rep)
}
