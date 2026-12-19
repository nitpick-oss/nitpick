package access

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/nitpick-oss/nitpick/internal/server"
	"github.com/nitpick-oss/nitpick/internal/server/settings"
)

// RoleAdmin may manage bindings and read the audit trail.
const RoleAdmin server.Role = "admin"

// maxBody bounds a request body. A binding is a few hundred bytes.
const maxBody = 16 << 10

// Component is the admin API: role bindings and the audit trail. It is mounted under
// /v1/admin/, and every route needs the admin role of a signed-in session.
type Component struct {
	store *Store
	// known are the roles some component declares, so a binding that names another is
	// refused and a typo is not a permission quietly not given.
	known     []server.Role
	providers []string
	roles     *server.RoleMap
	resolved  *settings.Resolved
	system    *System
	users     *UserAdminConfig
	notify    *NotificationConfig
}

// NewComponent returns the component. known is every role a component declares and
// providers the sign-in providers that are configured. roles is the rule map, so a
// change can be checked against what it would do to the person making it.
func NewComponent(store *Store, known []server.Role, providers []string, roles *server.RoleMap) *Component {
	return &Component{store: store, known: known, providers: providers, roles: roles}
}

// Name implements server.Component.
func (c *Component) Name() string { return "access" }

// Prefixes implements server.Component.
func (c *Component) Prefixes() []string { return []string{"/v1/admin/"} }

// Roles implements server.RoleDeclarer.
func (c *Component) Roles() []server.Role { return []server.Role{RoleAdmin} }

// Health implements server.Component.
func (c *Component) Health(ctx context.Context) error {
	_, err := c.store.Rules(ctx)
	return err
}

// Routes implements server.Component.
func (c *Component) Routes() []server.Route {
	h := func(f http.HandlerFunc) http.Handler { return f }
	return []server.Route{
		{Pattern: "GET /v1/admin/bindings", Need: RoleAdmin, Handler: h(c.list)},
		{Pattern: "POST /v1/admin/bindings", Need: RoleAdmin, Handler: h(c.create)},
		{Pattern: "DELETE /v1/admin/bindings/{id}", Need: RoleAdmin, Handler: h(c.remove)},
		{Pattern: "GET /v1/admin/audit", Need: RoleAdmin, Handler: h(c.audit)},
		{Pattern: "GET /v1/admin/effective", Need: RoleAdmin, Handler: h(c.effective)},
		{Pattern: "GET /v1/admin/options", Need: RoleAdmin, Handler: h(c.options)},
		{Pattern: "GET /v1/admin/settings", Need: RoleAdmin, Handler: h(c.settingsList)},
		{Pattern: "GET /v1/admin/system", Need: RoleAdmin, Handler: h(c.systemShow)},
		{Pattern: "GET /v1/admin/tokens", Need: RoleAdmin, Handler: h(c.tokenList)},
		{Pattern: "POST /v1/admin/tokens", Need: RoleAdmin, Handler: h(c.tokenCreate)},
		{Pattern: "DELETE /v1/admin/tokens/{id}", Need: RoleAdmin, Handler: h(c.tokenRevoke)},
		{Pattern: "GET /v1/admin/users", Need: RoleAdmin, Handler: h(c.userList)},
		{Pattern: "PATCH /v1/admin/users/{id}", Need: RoleAdmin, Handler: h(c.userUpdate)},
		{Pattern: "DELETE /v1/admin/users/{id}", Need: RoleAdmin, Handler: h(c.userDelete)},
		{Pattern: "POST /v1/admin/users/{id}/revoke-sessions", Need: RoleAdmin, Handler: h(c.userRevokeSessions)},
		{Pattern: "POST /v1/admin/users/{id}/reset", Need: RoleAdmin, Handler: h(c.userReset)},
		{Pattern: "GET /v1/admin/invites", Need: RoleAdmin, Handler: h(c.inviteList)},
		{Pattern: "POST /v1/admin/invites", Need: RoleAdmin, Handler: h(c.inviteCreate)},
		{Pattern: "DELETE /v1/admin/invites/{id}", Need: RoleAdmin, Handler: h(c.inviteRevoke)},
		{Pattern: "GET /v1/admin/notifications/targets", Need: RoleAdmin, Handler: h(c.notifyTargetsList)},
		{Pattern: "POST /v1/admin/notifications/targets", Need: RoleAdmin, Handler: h(c.notifyTargetCreate)},
		{Pattern: "PUT /v1/admin/notifications/targets/{id}", Need: RoleAdmin, Handler: h(c.notifyTargetUpdate)},
		{Pattern: "DELETE /v1/admin/notifications/targets/{id}", Need: RoleAdmin, Handler: h(c.notifyTargetDelete)},
		{Pattern: "POST /v1/admin/notifications/targets/{id}/test", Need: RoleAdmin, Handler: h(c.notifyTargetTest)},
		{Pattern: "GET /v1/admin/notifications/deliveries", Need: RoleAdmin, Handler: h(c.notifyDeliveriesList)},
	}
}

func actor(r *http.Request) string {
	if id, ok := server.IdentityFrom(r.Context()); ok {
		return id.Provider + ":" + id.Subject
	}
	return ""
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func (c *Component) list(w http.ResponseWriter, r *http.Request) {
	bs, err := c.store.List(r.Context())
	if err != nil {
		c.store.fail("list bindings", err)
		fail(w, http.StatusInternalServerError, "could not read the bindings")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"bindings": bs})
}

type bindingRequest struct {
	Provider string   `json:"provider"`
	Kind     string   `json:"kind"`
	Selector string   `json:"selector"`
	Roles    []string `json:"roles"`
	Deny     bool     `json:"deny"`
}

func (c *Component) create(w http.ResponseWriter, r *http.Request) {
	var req bindingRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		fail(w, http.StatusBadRequest, "the body is not a binding")
		return
	}
	// The store keeps these trimmed, so the checks below must see what it will keep: a
	// leading space would otherwise slip a binding past the check on the caller's own role.
	req.Provider, req.Kind, req.Selector = strings.TrimSpace(req.Provider), strings.TrimSpace(req.Kind), strings.TrimSpace(req.Selector)
	for i := range req.Roles {
		req.Roles[i] = strings.TrimSpace(req.Roles[i])
	}
	if len(req.Roles) == 0 || len(req.Roles) > 20 {
		fail(w, http.StatusBadRequest, "give 1 to 20 roles")
		return
	}
	if !c.providerKnown(req.Provider) {
		fail(w, http.StatusBadRequest, fmt.Sprintf("provider %q is not configured; the providers are %v", req.Provider, c.providers))
		return
	}
	for _, role := range req.Roles {
		if !c.roleKnown(role) {
			fail(w, http.StatusBadRequest, fmt.Sprintf("no component knows the role %q; the roles are %v", role, c.known))
			return
		}
	}
	by := actor(r)
	if req.Deny {
		// A deny binding that takes admin from anyone would let one administrator lock out
		// the rest, and two of them lock out each other. Remove an administrator by taking
		// them out of the group that grants the role at their identity provider, or with a
		// deny rule in the configuration file, which only whoever runs the server can edit.
		for _, role := range req.Roles {
			if c.roles.Confers(server.Role(role), RoleAdmin) {
				c.store.Record(r.Context(), server.AuditEvent{Actor: by, Action: "binding.create", Target: describe(req), Outcome: "denied", Detail: "a deny binding may not take the admin role"})
				fail(w, http.StatusConflict, fmt.Sprintf("a deny binding may not name %q, since it gives or includes the admin role; take the role away at the identity provider, or with a deny rule in the configuration file", role))
				return
			}
		}
	}
	var made []Binding
	for _, role := range req.Roles {
		b, err := c.store.Create(r.Context(), Binding{Provider: req.Provider, Kind: req.Kind, Selector: req.Selector, Role: role, Deny: req.Deny}, by)
		if errors.Is(err, ErrInvalid) {
			c.store.Record(r.Context(), server.AuditEvent{Actor: by, Action: "binding.create", Target: describe(req), Outcome: "denied", Detail: err.Error()})
			fail(w, http.StatusBadRequest, err.Error())
			return
		}
		if err != nil {
			c.store.fail("create a binding", err)
			c.store.Record(r.Context(), server.AuditEvent{Actor: by, Action: "binding.create", Target: describe(req), Outcome: "error"})
			fail(w, http.StatusInternalServerError, "could not write the binding")
			return
		}
		made = append(made, b)
		c.store.Record(r.Context(), server.AuditEvent{Actor: by, Action: "binding.create", Target: fmt.Sprintf("%s %s:%s -> %s", verb(req.Deny), b.Provider, b.Selector, b.Role), Outcome: "ok"})
	}
	writeJSON(w, http.StatusCreated, map[string]any{"bindings": made})
}

func verb(deny bool) string {
	if deny {
		return "deny"
	}
	return "grant"
}

func describe(req bindingRequest) string {
	return fmt.Sprintf("%s %s:%s -> %v", verb(req.Deny), req.Provider, req.Selector, req.Roles)
}

func withoutRoles(id server.Identity) server.Identity {
	id.Roles = nil
	return id
}

func (c *Component) providerKnown(p string) bool {
	for _, k := range c.providers {
		if k == p {
			return true
		}
	}
	return false
}

func (c *Component) roleKnown(r string) bool {
	for _, k := range c.known {
		if string(k) == r {
			return true
		}
	}
	return false
}

func (c *Component) remove(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseUint(r.PathValue("id"), 10, 32)
	if err != nil {
		fail(w, http.StatusBadRequest, "the id is not a number")
		return
	}
	// A caller who holds admin must still hold it afterwards. The store checks that and
	// deletes in one step, so concurrent deletions cannot each pass against the other.
	var removesAdmin func([]server.RoleRule) bool
	if caller, ok := server.IdentityFrom(r.Context()); ok && caller.Has(RoleAdmin) {
		removesAdmin = func(rest []server.RoleRule) bool {
			return !c.roles.GrantWith(withoutRoles(caller), rest).Has(RoleAdmin)
		}
	}
	b, err := c.store.DeleteUnless(r.Context(), uint(id), removesAdmin)
	if errors.Is(err, ErrWouldRemoveAdmin) {
		c.store.Record(r.Context(), server.AuditEvent{Actor: actor(r), Action: "binding.delete", Target: strconv.FormatUint(id, 10), Outcome: "denied", Detail: "it would remove the caller's own admin role"})
		fail(w, http.StatusConflict, "this would remove your own admin role; ask another administrator")
		return
	}
	if errors.Is(err, ErrNotFound) {
		fail(w, http.StatusNotFound, "no such binding")
		return
	}
	if err != nil {
		c.store.fail("delete a binding", err)
		c.store.Record(r.Context(), server.AuditEvent{Actor: actor(r), Action: "binding.delete", Target: strconv.FormatUint(id, 10), Outcome: "error"})
		fail(w, http.StatusInternalServerError, "could not delete the binding")
		return
	}
	c.store.Record(r.Context(), server.AuditEvent{Actor: actor(r), Action: "binding.delete", Target: fmt.Sprintf("%s %s:%s -> %s", verb(b.Deny), b.Provider, b.Selector, b.Role), Outcome: "ok"})
	w.WriteHeader(http.StatusNoContent)
}

func (c *Component) audit(w http.ResponseWriter, r *http.Request) {
	q := EventQuery{Actor: r.URL.Query().Get("actor"), Action: r.URL.Query().Get("action")}
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 200 {
			fail(w, http.StatusBadRequest, "limit must be a whole number from 1 to 200")
			return
		}
		q.Limit = n
	}
	if v := r.URL.Query().Get("before"); v != "" {
		n, err := strconv.ParseUint(v, 10, 32)
		if err != nil {
			fail(w, http.StatusBadRequest, "before must be an event id")
			return
		}
		q.Before = uint(n)
	}
	events, next, err := c.store.Events(r.Context(), q)
	if err != nil {
		c.store.fail("read the audit trail", err)
		fail(w, http.StatusInternalServerError, "could not read the audit trail")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events, "next": next})
}

// options lists what a binding may name: the providers that are configured and the
// roles some component declares. The admin page offers these as choices, so a typo in
// a security rule cannot be typed. Both are lists, never null, since a form maps over
// them.
func (c *Component) options(w http.ResponseWriter, _ *http.Request) {
	providers := append([]string{}, c.providers...)
	roles := make([]string, 0, len(c.known))
	for _, role := range c.known {
		roles = append(roles, string(role))
	}
	out := map[string]any{
		"providers":   providers,
		"roles":       roles,
		"token_roles": c.store.TokenRoles(),
	}
	if c.users != nil {
		out["local_users_enabled"] = c.users.LocalEnabled
		out["smtp_configured"] = c.users.Mailer != nil
		out["public_url"] = c.users.PublicURL
	}
	writeJSON(w, http.StatusOK, out)
}

// effective says what roles an identity would hold now, from the rules and the
// bindings. It does not read the directory, so a person's directory groups are not
// in it; pass them in groups to see their effect.
func (c *Component) effective(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	id := server.Identity{Provider: q.Get("provider"), Subject: q.Get("subject"), Groups: q["group"]}
	if id.Provider == "" || id.Subject == "" {
		fail(w, http.StatusBadRequest, "give provider and subject")
		return
	}
	rules, err := c.store.Rules(r.Context())
	if err != nil {
		c.store.fail("read the bindings for an access check", err)
		fail(w, http.StatusInternalServerError, "could not read the bindings")
		return
	}
	got := c.roles.GrantWith(id, rules)
	roles := make([]string, 0, len(got.Roles))
	for _, role := range got.Roles {
		roles = append(roles, string(role))
	}
	writeJSON(w, http.StatusOK, map[string]any{"provider": id.Provider, "subject": id.Subject, "groups": id.Groups, "roles": roles})
}

var _ server.Component = (*Component)(nil)
var _ server.RoleDeclarer = (*Component)(nil)
