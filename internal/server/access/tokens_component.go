package access

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/nitpick-oss/nitpick/internal/server"
)

func (c *Component) tokenList(w http.ResponseWriter, r *http.Request) {
	ts, err := c.store.Tokens(r.Context())
	if err != nil {
		c.store.fail("list tokens", err)
		fail(w, http.StatusInternalServerError, "could not read the tokens")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": ts})
}

type tokenRequest struct {
	Component     string `json:"component"`
	Name          string `json:"name"`
	Role          string `json:"role"`
	ExpiresInDays int    `json:"expires_in_days"`
}

// tokenCreate makes a token and answers with its secret, once. The answer is marked
// no-store, so no cache between the server and the administrator keeps the secret.
func (c *Component) tokenCreate(w http.ResponseWriter, r *http.Request) {
	var req tokenRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		fail(w, http.StatusBadRequest, "the body is not a token request")
		return
	}
	by := actor(r)
	target := fmt.Sprintf("%s:%s (%s)", req.Component, req.Name, req.Role)
	tok, secret, err := c.store.CreateToken(r.Context(), NewTokenRequest{Component: req.Component, Name: req.Name, Role: req.Role, ExpiresInDays: req.ExpiresInDays}, by)
	if errors.Is(err, ErrInvalidToken) {
		c.store.Record(r.Context(), server.AuditEvent{Actor: by, Action: "token.create", Target: target, Outcome: "denied", Detail: err.Error()})
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		c.store.fail("create a token", err)
		c.store.Record(r.Context(), server.AuditEvent{Actor: by, Action: "token.create", Target: target, Outcome: "error"})
		fail(w, http.StatusInternalServerError, "could not make the token")
		return
	}
	// The secret is not in the event, and nor is its hash.
	c.store.Record(r.Context(), server.AuditEvent{Actor: by, Action: "token.create", Target: fmt.Sprintf("%s:%s (%s) ...%s", tok.Component, tok.Name, tok.Role, tok.Hint), Outcome: "ok"})
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, map[string]any{"token": tok, "secret": secret})
}

func (c *Component) tokenRevoke(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseUint(r.PathValue("id"), 10, 32)
	if err != nil {
		fail(w, http.StatusBadRequest, "the id is not a number")
		return
	}
	tok, err := c.store.RevokeToken(r.Context(), uint(id))
	if errors.Is(err, ErrNoSuchToken) {
		fail(w, http.StatusNotFound, "no such token")
		return
	}
	if err != nil {
		c.store.fail("revoke a token", err)
		c.store.Record(r.Context(), server.AuditEvent{Actor: actor(r), Action: "token.revoke", Target: strconv.FormatUint(id, 10), Outcome: "error"})
		fail(w, http.StatusInternalServerError, "could not revoke the token")
		return
	}
	c.store.Record(r.Context(), server.AuditEvent{Actor: actor(r), Action: "token.revoke", Target: fmt.Sprintf("%s:%s (%s) ...%s", tok.Component, tok.Name, tok.Role, tok.Hint), Outcome: "ok"})
	w.WriteHeader(http.StatusNoContent)
}
