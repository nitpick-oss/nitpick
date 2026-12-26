package scim

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nitpick-oss/nitpick/internal/server"
)

// MinSecretLen is the shortest bearer secret the server accepts. A provisioning token
// is a long-lived credential that can create administrators, so it must not be
// guessable.
const MinSecretLen = 32

// Token is a credential for a provisioning client.
type Token struct {
	Name string
	hash [32]byte
}

// NewToken builds a token from its plain secret, which must be at least MinSecretLen
// bytes.
func NewToken(name, secret string) (Token, error) {
	if len(secret) < MinSecretLen {
		return Token{}, fmt.Errorf("a SCIM token secret must be at least %d characters; make one with: openssl rand -hex 32", MinSecretLen)
	}
	return Token{Name: name, hash: sha256.Sum256([]byte(secret))}, nil
}

// TokenFromHash builds a token from the hex SHA-256 of its secret, so the secret is
// never on the server.
func TokenFromHash(name, hexHash string) (Token, error) {
	raw, err := hex.DecodeString(hexHash)
	if err != nil || len(raw) != sha256.Size {
		return Token{}, errors.New("a token hash must be 64 hex characters")
	}
	t := Token{Name: name}
	copy(t.hash[:], raw)
	return t, nil
}

// Component is the SCIM endpoint of the server, under /scim/v2/. It authenticates its
// own requests with bearer tokens, and the people it manages are never signed in by
// it: the sign-in providers do that, and ask the Directory about them.
type Component struct {
	store  *Store
	tokens []Token
	audit  server.Auditor
	log    *slog.Logger

	mu        sync.Mutex
	lastAudit time.Time
}

// NewComponent returns the component. audit may be nil.
func NewComponent(store *Store, tokens []Token, audit server.Auditor, log *slog.Logger) *Component {
	if log == nil {
		log = slog.Default()
	}
	return &Component{store: store, tokens: tokens, audit: audit, log: log}
}

// Name implements server.Component.
func (c *Component) Name() string { return "scim" }

// Prefixes implements server.Component.
func (c *Component) Prefixes() []string { return []string{"/scim/v2/"} }

// Health implements server.Component.
func (c *Component) Health(ctx context.Context) error {
	_, _, err := c.store.ListUsers(ctx, "", 1, 0)
	return err
}

// Routes implements server.Component. They take no role: each request carries a
// bearer token, checked here.
func (c *Component) Routes() []server.Route {
	h := func(f http.HandlerFunc) http.Handler { return c.authed(f) }
	return []server.Route{
		{Pattern: "GET /scim/v2/ServiceProviderConfig", Handler: h(c.serviceProviderConfig)},
		{Pattern: "GET /scim/v2/ResourceTypes", Handler: h(c.resourceTypes)},
		{Pattern: "GET /scim/v2/ResourceTypes/{id}", Handler: h(c.resourceType)},
		{Pattern: "GET /scim/v2/Schemas", Handler: h(c.schemas)},
		{Pattern: "GET /scim/v2/Schemas/{id}", Handler: h(c.schema)},
		{Pattern: "GET /scim/v2/Users", Handler: h(c.listUsers)},
		{Pattern: "POST /scim/v2/Users", Handler: h(c.createUser)},
		{Pattern: "GET /scim/v2/Users/{id}", Handler: h(c.getUser)},
		{Pattern: "PUT /scim/v2/Users/{id}", Handler: h(c.putUser)},
		{Pattern: "PATCH /scim/v2/Users/{id}", Handler: h(c.patchUser)},
		{Pattern: "DELETE /scim/v2/Users/{id}", Handler: h(c.deleteUser)},
		{Pattern: "GET /scim/v2/Groups", Handler: h(c.listGroups)},
		{Pattern: "POST /scim/v2/Groups", Handler: h(c.createGroup)},
		{Pattern: "GET /scim/v2/Groups/{id}", Handler: h(c.getGroup)},
		{Pattern: "PUT /scim/v2/Groups/{id}", Handler: h(c.putGroup)},
		{Pattern: "PATCH /scim/v2/Groups/{id}", Handler: h(c.patchGroup)},
		{Pattern: "DELETE /scim/v2/Groups/{id}", Handler: h(c.deleteGroup)},
	}
}

type ctxToken struct{}

// authed checks the bearer token before the handler runs.
func (c *Component) authed(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok, ok := c.authenticate(r)
		if !ok {
			c.denied(r)
			w.Header().Set("WWW-Authenticate", `Bearer realm="scim"`)
			writeError(w, http.StatusUnauthorized, "", "a bearer token is required")
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), ctxToken{}, tok)))
	})
}

func (c *Component) authenticate(r *http.Request) (Token, bool) {
	secret, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || secret == "" {
		return Token{}, false
	}
	sum := sha256.Sum256([]byte(secret))
	var found Token
	ok = false
	// Every token is compared, so the time taken does not say which one was close.
	for _, t := range c.tokens {
		if subtle.ConstantTimeCompare(t.hash[:], sum[:]) == 1 {
			found, ok = t, true
		}
	}
	return found, ok
}

// denied records a refused token, at most twice a minute so that a client trying
// secrets cannot fill the audit trail.
func (c *Component) denied(r *http.Request) {
	c.log.Warn("scim: a request carried no valid token", "path", r.URL.Path)
	if c.audit == nil {
		return
	}
	c.mu.Lock()
	due := time.Since(c.lastAudit) >= 30*time.Second
	if due {
		c.lastAudit = time.Now()
	}
	c.mu.Unlock()
	if due {
		c.audit.Record(r.Context(), server.AuditEvent{Action: "scim.auth", Outcome: "denied", Detail: "a request carried no valid token"})
	}
}

func tokenOf(r *http.Request) string {
	if t, ok := r.Context().Value(ctxToken{}).(Token); ok {
		return "token:" + t.Name
	}
	return ""
}

func (c *Component) record(r *http.Request, action, target, outcome, detail string) {
	if c.audit != nil {
		c.audit.Record(r.Context(), server.AuditEvent{Actor: tokenOf(r), Action: action, Target: target, Outcome: outcome, Detail: detail})
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", ContentType)
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, scimType, detail string) {
	body := map[string]any{"schemas": []string{SchemaError}, "status": strconv.Itoa(status), "detail": detail}
	if scimType != "" {
		body["scimType"] = scimType
	}
	writeJSON(w, status, body)
}

// fault turns a store error into a SCIM error. What the client is told never holds the
// text of a database error.
func (c *Component) fault(w http.ResponseWriter, r *http.Request, err error) {
	var fe *filterError
	switch {
	case errors.Is(err, ErrNotFound):
		writeError(w, http.StatusNotFound, "", "the resource does not exist")
	case errors.Is(err, ErrUniqueness):
		writeError(w, http.StatusConflict, "uniqueness", err.Error())
	case errors.Is(err, errInvalidMemberPath):
		writeError(w, http.StatusBadRequest, "invalidPath", errInvalidMemberPath.Error())
	case errors.Is(err, ErrInvalid):
		writeError(w, http.StatusBadRequest, "invalidValue", strings.TrimPrefix(err.Error(), ErrInvalid.Error()+": "))
	case errors.As(err, &fe):
		writeError(w, http.StatusBadRequest, "invalidFilter", fe.msg)
	default:
		c.log.Error("scim: "+r.Method+" "+r.URL.Path, "error", err)
		writeError(w, http.StatusInternalServerError, "", "the server could not complete the request")
	}
}

// decode reads a JSON body of bounded size.
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if ct := r.Header.Get("Content-Type"); !strings.Contains(strings.ToLower(ct), "json") {
		writeError(w, http.StatusUnsupportedMediaType, "", "send application/scim+json or application/json")
		return false
	}
	body := http.MaxBytesReader(w, r.Body, maxBody)
	dec := json.NewDecoder(body)
	if err := dec.Decode(v); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeError(w, http.StatusRequestEntityTooLarge, "", fmt.Sprintf("the body is larger than %d bytes", maxBody))
			return false
		}
		writeError(w, http.StatusBadRequest, "invalidSyntax", "the body is not valid JSON of the expected shape")
		return false
	}
	if _, err := dec.Token(); err != io.EOF {
		writeError(w, http.StatusBadRequest, "invalidSyntax", "the body holds more than one JSON value")
		return false
	}
	return true
}

type page struct{ start, count int }

func pageOf(r *http.Request) (page, error) {
	p := page{start: 1, count: defaultCount}
	q := r.URL.Query()
	if v := q.Get("startIndex"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return p, invalid("startIndex must be a whole number")
		}
		p.start = min(max(n, 1), maxStartIndex)
	}
	if v := q.Get("count"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return p, invalid("count must be a whole number")
		}
		p.count = min(max(n, 0), maxCount)
	}
	return p, nil
}

func listResponse(total int, p page, resources any, n int) map[string]any {
	return map[string]any{"schemas": []string{SchemaList}, "totalResults": total, "startIndex": p.start, "itemsPerPage": n, "Resources": resources}
}

func (c *Component) listUsers(w http.ResponseWriter, r *http.Request) {
	p, err := pageOf(r)
	if err != nil {
		c.fault(w, r, err)
		return
	}
	users, total, err := c.store.ListUsers(r.Context(), r.URL.Query().Get("filter"), p.start, p.count)
	if err != nil {
		c.fault(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, listResponse(total, p, users, len(users)))
}

func (c *Component) createUser(w http.ResponseWriter, r *http.Request) {
	var raw rawUser
	if !decode(w, r, &raw) {
		return
	}
	in, err := toUserInput(raw)
	if err != nil {
		c.fault(w, r, invalid("%v", err))
		return
	}
	u, name, err := c.store.CreateUser(r.Context(), in)
	if err != nil {
		c.record(r, "scim.user.create", clipTarget(raw.UserName), outcomeOf(err), "")
		c.fault(w, r, err)
		return
	}
	// A user created switched off is not an event to act on, but it is one to see.
	detail := ""
	if !u.Active {
		detail = "created inactive"
	}
	c.record(r, "scim.user.create", clipTarget(name), "ok", detail)
	w.Header().Set("Location", u.Meta.Location)
	writeJSON(w, http.StatusCreated, u)
}

func outcomeOf(err error) string {
	if errors.Is(err, ErrUniqueness) || errors.Is(err, ErrInvalid) || errors.Is(err, errInvalidMemberPath) || errors.Is(err, ErrNotFound) {
		return "denied"
	}
	return "error"
}

func clipTarget(s string) string {
	if len(s) > 200 {
		return s[:200]
	}
	return s
}

func (c *Component) getUser(w http.ResponseWriter, r *http.Request) {
	u, err := c.store.GetUser(r.Context(), r.PathValue("id"))
	if err != nil {
		c.fault(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, u)
}

func (c *Component) putUser(w http.ResponseWriter, r *http.Request) {
	var raw rawUser
	if !decode(w, r, &raw) {
		return
	}
	in, err := toUserInput(raw)
	if err != nil {
		c.fault(w, r, invalid("%v", err))
		return
	}
	u, actions, err := c.store.ReplaceUser(r.Context(), r.PathValue("id"), in)
	if err != nil {
		c.record(r, "scim.user.replace", r.PathValue("id"), outcomeOf(err), "")
		c.fault(w, r, err)
		return
	}
	c.recordUserChange(r, "scim.user.replace", u, actions)
	writeJSON(w, http.StatusOK, u)
}

func (c *Component) patchUser(w http.ResponseWriter, r *http.Request) {
	var req patchRequest
	if !decode(w, r, &req) {
		return
	}
	u, actions, err := c.store.PatchUser(r.Context(), r.PathValue("id"), req.Operations)
	if err != nil {
		c.record(r, "scim.user.patch", r.PathValue("id"), outcomeOf(err), "")
		c.fault(w, r, err)
		return
	}
	c.recordUserChange(r, "scim.user.patch", u, actions)
	writeJSON(w, http.StatusOK, u)
}

// recordUserChange audits an update. A switch off or a rename is what ends a person's
// sessions, so it is named in the entry.
func (c *Component) recordUserChange(r *http.Request, action string, u User, actions []string) {
	c.record(r, action, clipTarget(u.UserName), "ok", strings.Join(actions, ","))
}

func (c *Component) deleteUser(w http.ResponseWriter, r *http.Request) {
	name, err := c.store.DeleteUser(r.Context(), r.PathValue("id"))
	if err != nil {
		c.record(r, "scim.user.delete", r.PathValue("id"), outcomeOf(err), "")
		c.fault(w, r, err)
		return
	}
	c.record(r, "scim.user.delete", clipTarget(name), "ok", "sessions revoked")
	w.WriteHeader(http.StatusNoContent)
}

func (c *Component) listGroups(w http.ResponseWriter, r *http.Request) {
	p, err := pageOf(r)
	if err != nil {
		c.fault(w, r, err)
		return
	}
	groups, total, err := c.store.ListGroups(r.Context(), r.URL.Query().Get("filter"), p.start, p.count)
	if err != nil {
		c.fault(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, listResponse(total, p, groups, len(groups)))
}

func (c *Component) createGroup(w http.ResponseWriter, r *http.Request) {
	var raw rawGroup
	if !decode(w, r, &raw) {
		return
	}
	g, err := c.store.CreateGroup(r.Context(), toGroupInput(raw))
	if err != nil {
		c.record(r, "scim.group.create", clipTarget(raw.DisplayName), outcomeOf(err), "")
		c.fault(w, r, err)
		return
	}
	c.record(r, "scim.group.create", clipTarget(g.DisplayName), "ok", fmt.Sprintf("%d members", len(g.Members)))
	w.Header().Set("Location", g.Meta.Location)
	writeJSON(w, http.StatusCreated, g)
}

func (c *Component) getGroup(w http.ResponseWriter, r *http.Request) {
	g, err := c.store.GetGroup(r.Context(), r.PathValue("id"))
	if err != nil {
		c.fault(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, g)
}

func (c *Component) putGroup(w http.ResponseWriter, r *http.Request) {
	var raw rawGroup
	if !decode(w, r, &raw) {
		return
	}
	g, err := c.store.ReplaceGroup(r.Context(), r.PathValue("id"), toGroupInput(raw))
	if err != nil {
		c.record(r, "scim.group.replace", r.PathValue("id"), outcomeOf(err), "")
		c.fault(w, r, err)
		return
	}
	c.record(r, "scim.group.replace", clipTarget(g.DisplayName), "ok", fmt.Sprintf("%d members", len(g.Members)))
	writeJSON(w, http.StatusOK, g)
}

func (c *Component) patchGroup(w http.ResponseWriter, r *http.Request) {
	var req patchRequest
	if !decode(w, r, &req) {
		return
	}
	g, err := c.store.PatchGroup(r.Context(), r.PathValue("id"), req.Operations)
	if err != nil {
		c.record(r, "scim.group.patch", r.PathValue("id"), outcomeOf(err), "")
		c.fault(w, r, err)
		return
	}
	c.record(r, "scim.group.patch", clipTarget(g.DisplayName), "ok", fmt.Sprintf("%d members", len(g.Members)))
	writeJSON(w, http.StatusOK, g)
}

func (c *Component) deleteGroup(w http.ResponseWriter, r *http.Request) {
	name, err := c.store.DeleteGroup(r.Context(), r.PathValue("id"))
	if err != nil {
		c.record(r, "scim.group.delete", r.PathValue("id"), outcomeOf(err), "")
		c.fault(w, r, err)
		return
	}
	c.record(r, "scim.group.delete", clipTarget(name), "ok", "")
	w.WriteHeader(http.StatusNoContent)
}

var _ server.Component = (*Component)(nil)
