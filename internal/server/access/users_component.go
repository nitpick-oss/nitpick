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

	"gorm.io/gorm"

	"github.com/nitpick-oss/nitpick/internal/server"
	"github.com/nitpick-oss/nitpick/internal/server/mail"
	"github.com/nitpick-oss/nitpick/internal/server/users"
)

// UserAdminConfig connects local user management, invites, and optional SMTP
// delivery to the admin API.
type UserAdminConfig struct {
	Store        *users.Store
	LocalEnabled bool
	StaticUsers  []string
	Mailer       mail.Sender
	PublicURL    string
}

// WithUsers enables the /v1/admin/users and /v1/admin/invites endpoints. It also keeps an
// invitee from choosing a username that role rules or bindings already name.
func (c *Component) WithUsers(cfg UserAdminConfig) *Component {
	cfg.PublicURL = strings.TrimRight(strings.TrimSpace(cfg.PublicURL), "/")
	if cfg.Store != nil {
		cfg.Store.WithReservedUsernames(c.store.ReservedUsername(c.roles))
	}
	c.users = &cfg
	return c
}

func (c *Component) requireUserAdmin(w http.ResponseWriter) (*UserAdminConfig, bool) {
	if c.users == nil || c.users.Store == nil {
		fail(w, http.StatusNotFound, "user and invite management is not configured on this server")
		return nil, false
	}
	return c.users, true
}

func (c *Component) hasSSOProvider() bool {
	for _, p := range c.providers {
		if p != "password" {
			return true
		}
	}
	return false
}

func (c *Component) userList(w http.ResponseWriter, r *http.Request) {
	cfg, ok := c.requireUserAdmin(w)
	if !ok {
		return
	}
	dbUsers, err := cfg.Store.ListUsers(r.Context())
	if err != nil {
		c.store.fail("list local users", err)
		fail(w, http.StatusInternalServerError, "could not read local users")
		return
	}
	out := make([]users.User, 0, len(cfg.StaticUsers)+len(dbUsers))
	for _, name := range cfg.StaticUsers {
		out = append(out, users.User{
			Username: name,
			Source:   "file",
			Active:   true,
		})
	}
	out = append(out, dbUsers...)
	writeJSON(w, http.StatusOK, map[string]any{
		"users":         out,
		"local_enabled": cfg.LocalEnabled,
	})
}

type userUpdateRequest struct {
	Active *bool   `json:"active"`
	Email  *string `json:"email"`
}

func (c *Component) userUpdate(w http.ResponseWriter, r *http.Request) {
	cfg, ok := c.requireUserAdmin(w)
	if !ok {
		return
	}
	id, err := strconv.ParseUint(r.PathValue("id"), 10, 32)
	if err != nil || id == 0 {
		fail(w, http.StatusBadRequest, "the user id must be a positive number")
		return
	}
	var req userUpdateRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		fail(w, http.StatusBadRequest, "the body is not a user update")
		return
	}
	if req.Active == nil && req.Email == nil {
		fail(w, http.StatusBadRequest, "give active or email to update")
		return
	}
	cur, err := cfg.Store.GetUser(r.Context(), uint(id))
	if errors.Is(err, users.ErrNotFound) {
		fail(w, http.StatusNotFound, "no such local user")
		return
	}
	if err != nil {
		c.store.fail("read local user", err)
		fail(w, http.StatusInternalServerError, "could not read the user")
		return
	}
	if req.Active != nil && !*req.Active && isSelfPasswordUser(r, cur.Username) {
		c.store.Record(r.Context(), server.AuditEvent{Actor: actor(r), Action: "user.update", Target: cur.Username, Outcome: "denied", Detail: "cannot disable own account"})
		fail(w, http.StatusConflict, "you cannot disable your own account")
		return
	}
	if req.Email != nil {
		// Checked before the active state changes, so a bad address changes nothing.
		if _, err := users.ValidateEmail(*req.Email); err != nil {
			fail(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	updated := cur
	if req.Active != nil {
		caller, _ := server.IdentityFrom(r.Context())
		updated, err = c.setActive(r.Context(), caller, uint(id), *req.Active)
		if c.refusedCaller(w, r, "user.update", cur.Username, err) {
			return
		}
		if err != nil {
			c.store.fail("update local user active state", err)
			fail(w, http.StatusInternalServerError, "could not update the user")
			return
		}
	}
	if req.Email != nil {
		updated, err = cfg.Store.UpdateEmail(r.Context(), uint(id), *req.Email)
		if errors.Is(err, users.ErrInvalid) {
			fail(w, http.StatusBadRequest, err.Error())
			return
		}
		if err != nil {
			c.store.fail("update local user email", err)
			fail(w, http.StatusInternalServerError, "could not update the user")
			return
		}
	}
	var details []string
	if req.Active != nil {
		details = append(details, fmt.Sprintf("active=%t", updated.Active))
	}
	if req.Email != nil {
		details = append(details, "email updated")
	}
	c.store.Record(r.Context(), server.AuditEvent{
		Actor:   actor(r),
		Action:  "user.update",
		Target:  updated.Username,
		Outcome: "ok",
		Detail:  strings.Join(details, ", "),
	})
	writeJSON(w, http.StatusOK, map[string]any{"user": updated})
}

// errCallerNotAdmin is a change whose maker lost the admin role before it could commit.
var errCallerNotAdmin = errors.New("the caller no longer holds the admin role")

// adminChange makes an account change take turns with every other, and re-reads in its
// transaction that the caller may still make it. The request's own check ran before the
// locks, so two administrators could each pass it and then remove the other.
func (c *Component) adminChange(caller server.Identity, after func(tx *gorm.DB, target users.User) error) users.AccountChange {
	change := users.AccountChange{
		Check: func(tx *gorm.DB) error {
			rows, err := lockBindings(tx)
			if err != nil {
				return err
			}
			if !c.roles.GrantWith(withoutRoles(caller), ruleList(rows, 0)).Has(RoleAdmin) {
				return errCallerNotAdmin
			}
			return nil
		},
		After: after,
	}
	if caller.Provider == passwordProvider {
		change.Caller = caller.Subject
	}
	return change
}

// setActive enables or disables an account for caller. Disabling revokes the account's
// device tokens in the same step, since a session ending does not stop them.
func (c *Component) setActive(ctx context.Context, caller server.Identity, id uint, active bool) (users.User, error) {
	return c.users.Store.SetActiveWith(ctx, id, active, c.adminChange(caller, func(tx *gorm.DB, target users.User) error {
		if active {
			return nil
		}
		return c.store.RevokeByOwnerInTx(tx, passwordProvider+":"+target.Username)
	}))
}

// deleteUser removes an account for caller, with its bindings and device tokens.
func (c *Component) deleteUser(ctx context.Context, caller server.Identity, id uint) (users.User, error) {
	return c.users.Store.DeleteUserChange(ctx, id, c.adminChange(caller, func(tx *gorm.DB, target users.User) error {
		if err := c.store.DeleteUserBindingsInTx(tx, passwordProvider, target.Username); err != nil {
			return err
		}
		return c.store.RevokeByOwnerInTx(tx, passwordProvider+":"+target.Username)
	}))
}

// removeBinding deletes a binding for caller, unless that takes their own admin role or
// they have lost it, or their account, since the request was let in.
func (c *Component) removeBinding(ctx context.Context, caller server.Identity, id uint) (Binding, error) {
	return c.store.deleteChecked(ctx, id, func(tx *gorm.DB, rest []server.RoleRule) error {
		if !c.roles.GrantWith(withoutRoles(caller), rest).Has(RoleAdmin) {
			return ErrWouldRemoveAdmin
		}
		if c.users == nil || c.users.Store == nil || caller.Provider != passwordProvider {
			return nil
		}
		// Read with the bindings locked, which disabling an account also takes, so one that
		// was disabled first is seen here.
		return c.users.Store.CheckActiveInTx(tx, caller.Subject)
	})
}

// refusedCaller answers a change whose maker may no longer make it, and reports whether
// err was one.
func (c *Component) refusedCaller(w http.ResponseWriter, r *http.Request, action, target string, err error) bool {
	if !errors.Is(err, errCallerNotAdmin) && !errors.Is(err, users.ErrCallerInactive) {
		return false
	}
	c.store.Record(r.Context(), server.AuditEvent{Actor: actor(r), Action: action, Target: target, Outcome: "denied", Detail: "the caller is no longer an administrator"})
	fail(w, http.StatusForbidden, "your account may no longer make this change")
	return true
}

func (c *Component) userDelete(w http.ResponseWriter, r *http.Request) {
	cfg, ok := c.requireUserAdmin(w)
	if !ok {
		return
	}
	id, err := strconv.ParseUint(r.PathValue("id"), 10, 32)
	if err != nil || id == 0 {
		fail(w, http.StatusBadRequest, "the user id must be a positive number")
		return
	}
	cur, err := cfg.Store.GetUser(r.Context(), uint(id))
	if errors.Is(err, users.ErrNotFound) {
		fail(w, http.StatusNotFound, "no such local user")
		return
	}
	if err != nil {
		c.store.fail("read local user for delete", err)
		fail(w, http.StatusInternalServerError, "could not read the user")
		return
	}
	if isSelfPasswordUser(r, cur.Username) {
		c.store.Record(r.Context(), server.AuditEvent{Actor: actor(r), Action: "user.delete", Target: cur.Username, Outcome: "denied", Detail: "cannot delete own account"})
		fail(w, http.StatusConflict, "you cannot delete your own account")
		return
	}
	caller, _ := server.IdentityFrom(r.Context())
	gone, err := c.deleteUser(r.Context(), caller, uint(id))
	if c.refusedCaller(w, r, "user.delete", cur.Username, err) {
		return
	}
	if errors.Is(err, users.ErrNotFound) {
		fail(w, http.StatusNotFound, "no such local user")
		return
	}
	if err != nil {
		c.store.fail("delete local user", err)
		fail(w, http.StatusInternalServerError, "could not delete the user")
		return
	}
	c.store.Record(r.Context(), server.AuditEvent{Actor: actor(r), Action: "user.delete", Target: gone.Username, Outcome: "ok"})
	w.WriteHeader(http.StatusNoContent)
}

func (c *Component) userRevokeSessions(w http.ResponseWriter, r *http.Request) {
	cfg, ok := c.requireUserAdmin(w)
	if !ok {
		return
	}
	id, err := strconv.ParseUint(r.PathValue("id"), 10, 32)
	if err != nil || id == 0 {
		fail(w, http.StatusBadRequest, "the user id must be a positive number")
		return
	}
	updated, err := cfg.Store.RevokeSessions(r.Context(), uint(id))
	if errors.Is(err, users.ErrNotFound) {
		fail(w, http.StatusNotFound, "no such local user")
		return
	}
	if err != nil {
		c.store.fail("revoke local user sessions", err)
		fail(w, http.StatusInternalServerError, "could not revoke sessions")
		return
	}
	c.store.Record(r.Context(), server.AuditEvent{Actor: actor(r), Action: "user.revoke_sessions", Target: updated.Username, Outcome: "ok"})
	writeJSON(w, http.StatusOK, map[string]any{"user": updated})
}

type resetRequest struct {
	ExpiresInHours int  `json:"expires_in_hours"`
	SendEmail      bool `json:"send_email"`
}

func (c *Component) userReset(w http.ResponseWriter, r *http.Request) {
	cfg, ok := c.requireUserAdmin(w)
	if !ok {
		return
	}
	if !cfg.LocalEnabled {
		fail(w, http.StatusBadRequest, "local database accounts are not enabled on this server")
		return
	}
	id, err := strconv.ParseUint(r.PathValue("id"), 10, 32)
	if err != nil || id == 0 {
		fail(w, http.StatusBadRequest, "the user id must be a positive number")
		return
	}
	var req resetRequest
	if r.Body != nil {
		dec := json.NewDecoder(io.LimitReader(r.Body, maxBody))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			fail(w, http.StatusBadRequest, "the body is not a password reset request")
			return
		}
	}
	target, err := cfg.Store.GetUser(r.Context(), uint(id))
	if errors.Is(err, users.ErrNotFound) {
		fail(w, http.StatusNotFound, "no such local user")
		return
	}
	if err != nil {
		c.store.fail("read local user for reset", err)
		fail(w, http.StatusInternalServerError, "could not read the user")
		return
	}
	if req.SendEmail {
		if cfg.Mailer == nil || cfg.PublicURL == "" {
			fail(w, http.StatusBadRequest, "SMTP mail and public_url must be configured to send reset emails")
			return
		}
		if target.Email == "" {
			fail(w, http.StatusBadRequest, "this user has no email address")
			return
		}
	}
	by := actor(r)
	reset, token, err := cfg.Store.CreateReset(r.Context(), uint(id), req.ExpiresInHours, by)
	if errors.Is(err, users.ErrInvalid) {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	if errors.Is(err, users.ErrNotFound) {
		fail(w, http.StatusNotFound, "no such local user")
		return
	}
	if err != nil {
		c.store.fail("create password reset", err)
		fail(w, http.StatusInternalServerError, "could not create password reset link")
		return
	}
	path := "/auth/reset/" + token
	fullURL := ""
	if cfg.PublicURL != "" {
		fullURL = cfg.PublicURL + path
	}
	emailSent := false
	emailErr := ""
	if req.SendEmail {
		if err := cfg.Mailer.Send(r.Context(), mail.ResetMessage(target.Email, target.Username, fullURL, reset.ExpiresAt)); err != nil {
			c.store.fail("send password reset email", err)
			emailErr = err.Error()
		} else {
			emailSent = true
		}
	}
	c.store.Record(r.Context(), server.AuditEvent{
		Actor:   by,
		Action:  "user.reset_create",
		Target:  fmt.Sprintf("%s ...%s", target.Username, reset.Hint),
		Outcome: "ok",
	})
	w.Header().Set("Cache-Control", "no-store")
	resp := map[string]any{
		"reset":      reset,
		"path":       path,
		"url":        fullURL,
		"email_sent": emailSent,
	}
	if emailErr != "" {
		resp["email_error"] = emailErr
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (c *Component) inviteList(w http.ResponseWriter, r *http.Request) {
	cfg, ok := c.requireUserAdmin(w)
	if !ok {
		return
	}
	list, err := cfg.Store.ListInvites(r.Context())
	if err != nil {
		c.store.fail("list invites", err)
		fail(w, http.StatusInternalServerError, "could not read invites")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"invites": list})
}

type inviteRequest struct {
	Username      string   `json:"username"`
	Email         string   `json:"email"`
	Roles         []string `json:"roles"`
	Note          string   `json:"note"`
	ExpiresInDays int      `json:"expires_in_days"`
	SendEmail     bool     `json:"send_email"`
}

func (c *Component) inviteCreate(w http.ResponseWriter, r *http.Request) {
	cfg, ok := c.requireUserAdmin(w)
	if !ok {
		return
	}
	var req inviteRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		fail(w, http.StatusBadRequest, "the body is not an invite request")
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	req.Email = strings.TrimSpace(req.Email)
	if len(req.Roles) == 0 || len(req.Roles) > 20 {
		fail(w, http.StatusBadRequest, "give 1 to 20 roles")
		return
	}
	for i := range req.Roles {
		req.Roles[i] = strings.TrimSpace(req.Roles[i])
		if !c.roleKnown(req.Roles[i]) {
			fail(w, http.StatusBadRequest, fmt.Sprintf("no component knows the role %q; the roles are %v", req.Roles[i], c.known))
			return
		}
	}
	if req.Username != "" && !cfg.LocalEnabled {
		fail(w, http.StatusBadRequest, "locking a username requires auth.password.database to be enabled")
		return
	}
	if !cfg.LocalEnabled && !c.hasSSOProvider() {
		fail(w, http.StatusBadRequest, "enable auth.password.database or an OIDC, OAuth2, or SAML provider to invite users")
		return
	}
	if req.SendEmail {
		if cfg.Mailer == nil || cfg.PublicURL == "" {
			fail(w, http.StatusBadRequest, "SMTP mail and public_url must be configured to send invite emails")
			return
		}
		if req.Email == "" {
			fail(w, http.StatusBadRequest, "email is required when send_email is true")
			return
		}
	}
	by := actor(r)
	inv, token, err := cfg.Store.CreateInvite(r.Context(), users.NewInviteRequest{
		Username:      req.Username,
		Email:         req.Email,
		Roles:         req.Roles,
		Note:          req.Note,
		ExpiresInDays: req.ExpiresInDays,
	}, by)
	switch {
	case errors.Is(err, users.ErrUsernameTaken):
		fail(w, http.StatusConflict, "that username already exists")
		return
	case errors.Is(err, users.ErrInvalid):
		fail(w, http.StatusBadRequest, err.Error())
		return
	case err != nil:
		c.store.fail("create invite", err)
		fail(w, http.StatusInternalServerError, "could not create invite")
		return
	}
	path := "/auth/invite/" + token
	fullURL := ""
	if cfg.PublicURL != "" {
		fullURL = cfg.PublicURL + path
	}
	emailSent := false
	emailErr := ""
	if req.SendEmail {
		if err := cfg.Mailer.Send(r.Context(), mail.InviteMessage(inv.Email, fullURL, inv.Roles, inv.ExpiresAt)); err != nil {
			c.store.fail("send invite email", err)
			emailErr = err.Error()
		} else {
			emailSent = true
		}
	}
	target := fmt.Sprintf("...%s (%s)", inv.Hint, strings.Join(inv.Roles, ","))
	if inv.Username != "" {
		target = inv.Username + " " + target
	} else if inv.Email != "" {
		target = inv.Email + " " + target
	}
	c.store.Record(r.Context(), server.AuditEvent{Actor: by, Action: "invite.create", Target: target, Outcome: "ok"})
	w.Header().Set("Cache-Control", "no-store")
	resp := map[string]any{
		"invite":     inv,
		"path":       path,
		"url":        fullURL,
		"email_sent": emailSent,
	}
	if emailErr != "" {
		resp["email_error"] = emailErr
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (c *Component) inviteRevoke(w http.ResponseWriter, r *http.Request) {
	cfg, ok := c.requireUserAdmin(w)
	if !ok {
		return
	}
	id, err := strconv.ParseUint(r.PathValue("id"), 10, 32)
	if err != nil || id == 0 {
		fail(w, http.StatusBadRequest, "the invite id must be a positive number")
		return
	}
	gone, err := cfg.Store.RevokeInvite(r.Context(), uint(id))
	if errors.Is(err, users.ErrNotFound) {
		fail(w, http.StatusNotFound, "no such invite")
		return
	}
	if err != nil {
		c.store.fail("revoke invite", err)
		fail(w, http.StatusInternalServerError, "could not revoke invite")
		return
	}
	c.store.Record(r.Context(), server.AuditEvent{Actor: actor(r), Action: "invite.revoke", Target: "..." + gone.Hint, Outcome: "ok"})
	w.WriteHeader(http.StatusNoContent)
}

func isSelfPasswordUser(r *http.Request, username string) bool {
	id, ok := server.IdentityFrom(r.Context())
	return ok && id.Provider == "password" && strings.EqualFold(id.Subject, username)
}
