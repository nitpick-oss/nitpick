package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/nitpick-oss/nitpick/internal/server/state"
)

const (
	inviteFlowCookie = "__Host-nitpick_invite_flow"
	inviteFlowPrefix = "invite_flow:"
	inviteFlowTTL    = 10 * time.Minute
)

var (
	// ErrOnboardingUnavailable indicates an invite or reset token is unknown, expired, or already used.
	ErrOnboardingUnavailable = errors.New("link is invalid, expired, or already used")
	// ErrOnboardingUsernameTaken indicates the requested local username is already in use.
	ErrOnboardingUsernameTaken = errors.New("username already exists")
	// ErrOnboardingInvalid wraps user-correctable validation failures on invite or reset forms.
	ErrOnboardingInvalid = errors.New("invalid input")
	// ErrWrongPassword indicates the supplied current password did not match during a self-service password change.
	ErrWrongPassword = errors.New("current password is incorrect")
)

// PasswordSelfService is an optional extension of Onboarding that supports
// authenticated self-service password changes and unauthenticated forgot-password
// reset emails.
type PasswordSelfService interface {
	CanChangePassword(ctx context.Context, id Identity) bool
	ChangePassword(ctx context.Context, id Identity, currentPassword, newPassword string) (Identity, error)
	CanRequestPasswordReset() bool
	RequestPasswordReset(ctx context.Context, identifier string) error
}

// InviteInfo describes a valid pending invite for the server-rendered onboarding page.
type InviteInfo struct {
	Username  string
	Email     string
	Roles     []string
	ExpiresAt time.Time
}

// ResetInfo describes a valid pending password reset link.
type ResetInfo struct {
	Username  string
	ExpiresAt time.Time
}

// Onboarding implements invite redemption and password resets for Server.
type Onboarding interface {
	LocalAccountsEnabled() bool
	LookupInvite(ctx context.Context, token string) (InviteInfo, error)
	RedeemInviteLocal(ctx context.Context, token, username, password string) (Identity, error)
	RedeemInviteSSO(ctx context.Context, token string, id Identity) error
	LookupReset(ctx context.Context, token string) (ResetInfo, error)
	RedeemReset(ctx context.Context, token, password string) (Identity, error)
}

type inviteFlowPayload struct {
	Token string `json:"token"`
}

func (s *Server) mountOnboarding() {
	if s.onboarding == nil {
		return
	}
	s.mux.HandleFunc("GET /auth/invite/{token}", s.invitePage)
	s.mux.HandleFunc("POST /auth/invite/{token}", s.inviteRedeemLocal)
	s.mux.HandleFunc("POST /auth/invite/{token}/start-sso", s.inviteStartSSO)
	s.mux.HandleFunc("GET /auth/invite/sso/{provider}", s.inviteSSORedirect)
	s.mux.HandleFunc("POST /auth/invite/{token}/sso", s.inviteRedeemSSODirect)
	s.mux.HandleFunc("GET /ui/invite", s.inviteSSOPage)
	s.mux.HandleFunc("POST /ui/invite", s.inviteSSORedeem)
	s.mux.HandleFunc("GET /auth/reset/{token}", s.resetPage)
	s.mux.HandleFunc("POST /auth/reset/{token}", s.resetSubmit)
	s.mux.HandleFunc("POST /v1/me/password", s.changePassword)
	s.mux.HandleFunc("GET /auth/forgot-password", s.forgotPasswordPage)
	s.mux.HandleFunc("POST /auth/forgot-password", s.forgotPasswordSubmit)
}

func (s *Server) selfService() PasswordSelfService {
	svc, _ := s.onboarding.(PasswordSelfService)
	return svc
}

func (s *Server) formCSRFToken(w http.ResponseWriter, r *http.Request) (string, error) {
	if _, signedIn := IdentityFrom(r.Context()); signedIn {
		if _, secret, ok := s.sessions.Lookup(r); ok {
			return s.csrf.Token(secret), nil
		}
	}
	secret, err := s.csrf.PreSession(w, r)
	if err != nil {
		return "", err
	}
	return s.csrf.Token(secret), nil
}

// verifyPublicPostCSRF validates same-origin and CSRF for routes callable both
// signed out (pre-session CSRF) and signed in (already validated by protect).
func (s *Server) verifyPublicPostCSRF(r *http.Request) bool {
	if _, signedIn := IdentityFrom(r.Context()); signedIn {
		return true
	}
	if !sameOrigin(r) {
		return false
	}
	secret, ok := s.csrf.PreSessionSecret(r)
	return ok && s.csrf.Valid(r, secret)
}

func (s *Server) redirectProviders() []providerEntry {
	var out []providerEntry
	for _, p := range s.providers {
		if p.Form() == FormRedirect {
			out = append(out, providerEntry{ID: p.ID(), Label: p.Label(), Credentials: false})
		}
	}
	return out
}

func (s *Server) invitePage(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	info, err := s.onboarding.LookupInvite(r.Context(), token)
	if err != nil {
		s.renderInviteUnavailable(w, err)
		return
	}
	s.renderInvite(w, r, http.StatusOK, token, info, "", "")
}

func (s *Server) renderInviteUnavailable(w http.ResponseWriter, err error) {
	if !errors.Is(err, ErrOnboardingUnavailable) {
		s.log.Error("lookup invite", "error", err)
		http.Error(w, "could not load this invite", http.StatusServiceUnavailable)
		return
	}
	data := s.page()
	data.Message = "This invite link is invalid, expired, or has already been used."
	s.write(w, "invite.html", http.StatusNotFound, data)
}

func (s *Server) renderInvite(w http.ResponseWriter, r *http.Request, status int, token string, info InviteInfo, chosenUsername, message string) {
	csrfTok, err := s.formCSRFToken(w, r)
	if err != nil {
		http.Error(w, "could not prepare the form", http.StatusInternalServerError)
		return
	}
	data := s.page()
	data.CSRF = csrfTok
	data.Message = message
	data.Token = token
	data.InviteValid = true
	data.Roles = info.Roles
	data.ExpiresAt = info.ExpiresAt.UTC().Format("Jan 2, 2006 15:04 UTC")
	data.LockedUsername = info.Username != ""
	switch {
	case info.Username != "":
		data.Username = info.Username
	case chosenUsername != "":
		data.Username = chosenUsername
	default:
		data.Username = info.Email
	}
	data.LocalEnabled = s.onboarding.LocalAccountsEnabled()
	if !data.LockedUsername {
		data.Providers = s.redirectProviders()
	}
	if id, ok := IdentityFrom(r.Context()); ok {
		data.SignedIn = true
		data.SignedInName = id.Display()
		data.SignedInProvider = id.Provider
	}
	s.write(w, "invite.html", status, data)
}

func (s *Server) inviteRedeemLocal(w http.ResponseWriter, r *http.Request) {
	if !s.verifyPublicPostCSRF(r) {
		http.Error(w, "the request did not come from this site", http.StatusForbidden)
		return
	}
	token := r.PathValue("token")
	info, err := s.onboarding.LookupInvite(r.Context(), token)
	if err != nil {
		s.renderInviteUnavailable(w, err)
		return
	}
	if !s.onboarding.LocalAccountsEnabled() {
		s.renderInvite(w, r, http.StatusBadRequest, token, info, "", "Local password accounts are not enabled on this server.")
		return
	}
	username := strings.TrimSpace(r.PostFormValue("username"))
	password := r.PostFormValue("password")
	confirm := r.PostFormValue("confirm_password")
	if password != confirm {
		s.renderInvite(w, r, http.StatusBadRequest, token, info, username, "Passwords do not match.")
		return
	}
	id, err := s.onboarding.RedeemInviteLocal(r.Context(), token, username, password)
	switch {
	case err == nil:
		s.record(r.Context(), AuditEvent{Actor: actorOf(id), Action: "invite.redeem", Target: "local account", Outcome: "ok"})
		s.SignIn(w, r, id, "/ui/")
	case errors.Is(err, ErrOnboardingUnavailable):
		s.renderInviteUnavailable(w, err)
	case errors.Is(err, ErrOnboardingUsernameTaken):
		s.renderInvite(w, r, http.StatusConflict, token, info, username, "That username is already taken. Choose another.")
	case errors.Is(err, ErrOnboardingInvalid):
		s.renderInvite(w, r, http.StatusBadRequest, token, info, username, userMessage(err))
	default:
		s.log.Error("redeem local invite", "error", err)
		http.Error(w, "could not complete account setup", http.StatusInternalServerError)
	}
}

func (s *Server) inviteStartSSO(w http.ResponseWriter, r *http.Request) {
	if !s.verifyPublicPostCSRF(r) {
		http.Error(w, "the request did not come from this site", http.StatusForbidden)
		return
	}
	token := r.PathValue("token")
	info, err := s.onboarding.LookupInvite(r.Context(), token)
	if err != nil {
		s.renderInviteUnavailable(w, err)
		return
	}
	if info.Username != "" {
		s.renderInvite(w, r, http.StatusBadRequest, token, info, "", "This invite is locked to a local password account.")
		return
	}
	providerID := strings.TrimSpace(r.PostFormValue("provider"))
	if !s.hasRedirectProvider(providerID) {
		s.renderInvite(w, r, http.StatusBadRequest, token, info, "", "Unknown sign-in provider.")
		return
	}
	flowID, err := randomFlowID()
	if err != nil {
		http.Error(w, "could not start sign-in", http.StatusInternalServerError)
		return
	}
	raw, err := json.Marshal(inviteFlowPayload{Token: token})
	if err != nil {
		http.Error(w, "could not start sign-in", http.StatusInternalServerError)
		return
	}
	if err := s.state.Put(r.Context(), inviteFlowKey(flowID), state.Entry{Value: raw, Expires: s.state.Now().Add(inviteFlowTTL)}); err != nil {
		s.log.Error("save invite SSO flow", "error", err)
		http.Error(w, "could not start sign-in", http.StatusInternalServerError)
		return
	}
	if err := SetCookie(w, &http.Cookie{
		Name:     inviteFlowCookie,
		Value:    flowID,
		Path:     "/",
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(inviteFlowTTL / time.Second),
	}); err != nil {
		http.Error(w, "could not start sign-in", http.StatusInternalServerError)
		return
	}
	// Redirect to a same-origin page first so the form submission ends on
	// 'self'; Chromium enforces form-action across redirects and would block
	// a direct redirect chain to an external identity provider.
	http.Redirect(w, r, "/auth/invite/sso/"+url.PathEscape(providerID), http.StatusSeeOther)
}

func (s *Server) inviteSSORedirect(w http.ResponseWriter, r *http.Request) {
	provider, ok := s.redirectProvider(r.PathValue("provider"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	_, hasFlow, err := s.peekInviteFlow(r)
	if err != nil {
		s.log.Error("read invite SSO flow", "error", err)
		http.Error(w, "could not continue sign-in", http.StatusServiceUnavailable)
		return
	}
	if !hasFlow {
		s.renderSSOInviteUnavailable(w)
		return
	}
	data := s.page()
	data.Next = "/auth/" + provider.ID + "/login?next=" + url.QueryEscape("/ui/invite")
	data.ProviderLabel = provider.Label
	s.write(w, "invite_sso_redirect.html", http.StatusOK, data)
}

func (s *Server) inviteRedeemSSODirect(w http.ResponseWriter, r *http.Request) {
	id, ok := IdentityFrom(r.Context())
	if !ok {
		http.Error(w, "sign in required", http.StatusUnauthorized)
		return
	}
	token := r.PathValue("token")
	err := s.onboarding.RedeemInviteSSO(r.Context(), token, id)
	switch {
	case err == nil:
		s.record(r.Context(), AuditEvent{Actor: actorOf(id), Action: "invite.redeem", Target: "sso", Outcome: "ok"})
		http.Redirect(w, r, "/ui/", http.StatusSeeOther)
	case errors.Is(err, ErrOnboardingUnavailable):
		s.renderInviteUnavailable(w, err)
	case errors.Is(err, ErrOnboardingInvalid):
		info, lookErr := s.onboarding.LookupInvite(r.Context(), token)
		if lookErr != nil {
			s.renderInviteUnavailable(w, lookErr)
			return
		}
		s.renderInvite(w, r, http.StatusBadRequest, token, info, "", userMessage(err))
	default:
		s.log.Error("redeem SSO invite", "error", err)
		http.Error(w, "could not accept this invite", http.StatusInternalServerError)
	}
}

func (s *Server) inviteSSOPage(w http.ResponseWriter, r *http.Request) {
	id, ok := IdentityFrom(r.Context())
	if !ok {
		http.Redirect(w, r, "/auth/login?next="+url.QueryEscape("/ui/invite"), http.StatusSeeOther)
		return
	}
	token, ok, err := s.peekInviteFlow(r)
	if err != nil {
		s.log.Error("read invite SSO flow", "error", err)
		http.Error(w, "could not load this invite", http.StatusServiceUnavailable)
		return
	}
	if !ok {
		s.renderSSOInviteUnavailable(w)
		return
	}
	info, err := s.onboarding.LookupInvite(r.Context(), token)
	if err != nil {
		if !errors.Is(err, ErrOnboardingUnavailable) {
			s.log.Error("lookup SSO invite", "error", err)
			http.Error(w, "could not load this invite", http.StatusServiceUnavailable)
			return
		}
		s.renderSSOInviteUnavailable(w)
		return
	}
	csrfTok, err := s.formCSRFToken(w, r)
	if err != nil {
		http.Error(w, "could not prepare the form", http.StatusInternalServerError)
		return
	}
	data := s.page()
	data.CSRF = csrfTok
	data.InviteValid = true
	data.Roles = info.Roles
	data.ExpiresAt = info.ExpiresAt.UTC().Format("Jan 2, 2006 15:04 UTC")
	data.SignedIn = true
	data.SignedInName = id.Display()
	data.SignedInProvider = id.Provider
	s.write(w, "invite_sso.html", http.StatusOK, data)
}

func (s *Server) inviteSSORedeem(w http.ResponseWriter, r *http.Request) {
	id, ok := IdentityFrom(r.Context())
	if !ok {
		http.Error(w, "sign in required", http.StatusUnauthorized)
		return
	}
	token, ok, err := s.takeInviteFlow(w, r)
	if err != nil {
		s.log.Error("consume invite SSO flow", "error", err)
		http.Error(w, "could not accept this invite", http.StatusServiceUnavailable)
		return
	}
	if !ok {
		s.renderSSOInviteUnavailable(w)
		return
	}
	err = s.onboarding.RedeemInviteSSO(r.Context(), token, id)
	switch {
	case err == nil:
		s.record(r.Context(), AuditEvent{Actor: actorOf(id), Action: "invite.redeem", Target: "sso", Outcome: "ok"})
		http.Redirect(w, r, "/ui/", http.StatusSeeOther)
	case errors.Is(err, ErrOnboardingUnavailable), errors.Is(err, ErrOnboardingInvalid):
		s.renderSSOInviteUnavailable(w)
	default:
		s.log.Error("redeem SSO invite flow", "error", err)
		http.Error(w, "could not accept this invite", http.StatusInternalServerError)
	}
}

func (s *Server) renderSSOInviteUnavailable(w http.ResponseWriter) {
	data := s.page()
	data.Message = "This invite link is invalid, expired, or has already been used."
	s.write(w, "invite_sso.html", http.StatusNotFound, data)
}

func (s *Server) peekInviteFlow(r *http.Request) (string, bool, error) {
	c, err := r.Cookie(inviteFlowCookie)
	if err != nil || c.Value == "" {
		return "", false, nil
	}
	entry, ok, err := s.state.Get(r.Context(), inviteFlowKey(c.Value))
	if err != nil {
		return "", false, err
	}
	if !ok {
		return "", false, nil
	}
	var p inviteFlowPayload
	if err := json.Unmarshal(entry.Value, &p); err != nil || p.Token == "" {
		return "", false, nil
	}
	return p.Token, true, nil
}

func (s *Server) takeInviteFlow(w http.ResponseWriter, r *http.Request) (string, bool, error) {
	c, err := r.Cookie(inviteFlowCookie)
	if err != nil || c.Value == "" {
		return "", false, nil
	}
	entry, ok, err := s.state.Take(r.Context(), inviteFlowKey(c.Value))
	if err != nil {
		return "", false, err
	}
	_ = SetCookie(w, &http.Cookie{
		Name:     inviteFlowCookie,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
	if !ok {
		return "", false, nil
	}
	var p inviteFlowPayload
	if err := json.Unmarshal(entry.Value, &p); err != nil || p.Token == "" {
		return "", false, nil
	}
	return p.Token, true, nil
}

func (s *Server) resetPage(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	info, err := s.onboarding.LookupReset(r.Context(), token)
	if err != nil {
		s.renderResetUnavailable(w, err)
		return
	}
	s.renderReset(w, r, http.StatusOK, token, info, "")
}

func (s *Server) renderResetUnavailable(w http.ResponseWriter, err error) {
	if !errors.Is(err, ErrOnboardingUnavailable) {
		s.log.Error("lookup password reset", "error", err)
		http.Error(w, "could not load this reset link", http.StatusServiceUnavailable)
		return
	}
	data := s.page()
	data.Message = "This password reset link is invalid, expired, or has already been used."
	s.write(w, "reset.html", http.StatusNotFound, data)
}

func (s *Server) renderReset(w http.ResponseWriter, r *http.Request, status int, token string, info ResetInfo, message string) {
	csrfTok, err := s.formCSRFToken(w, r)
	if err != nil {
		http.Error(w, "could not prepare the form", http.StatusInternalServerError)
		return
	}
	data := s.page()
	data.CSRF = csrfTok
	data.Message = message
	data.Token = token
	data.ResetValid = true
	data.Username = info.Username
	data.ExpiresAt = info.ExpiresAt.UTC().Format("Jan 2, 2006 15:04 UTC")
	s.write(w, "reset.html", status, data)
}

func (s *Server) resetSubmit(w http.ResponseWriter, r *http.Request) {
	if !s.verifyPublicPostCSRF(r) {
		http.Error(w, "the request did not come from this site", http.StatusForbidden)
		return
	}
	token := r.PathValue("token")
	info, err := s.onboarding.LookupReset(r.Context(), token)
	if err != nil {
		s.renderResetUnavailable(w, err)
		return
	}
	password := r.PostFormValue("password")
	confirm := r.PostFormValue("confirm_password")
	if password != confirm {
		s.renderReset(w, r, http.StatusBadRequest, token, info, "Passwords do not match.")
		return
	}
	id, err := s.onboarding.RedeemReset(r.Context(), token, password)
	switch {
	case err == nil:
		s.record(r.Context(), AuditEvent{Actor: actorOf(id), Action: "user.password_reset", Target: id.Subject, Outcome: "ok"})
		s.SignIn(w, r, id, "/ui/")
	case errors.Is(err, ErrOnboardingUnavailable):
		s.renderResetUnavailable(w, err)
	case errors.Is(err, ErrOnboardingInvalid):
		s.renderReset(w, r, http.StatusBadRequest, token, info, userMessage(err))
	default:
		s.log.Error("redeem password reset", "error", err)
		http.Error(w, "could not reset password", http.StatusInternalServerError)
	}
}

func (s *Server) hasRedirectProvider(id string) bool {
	_, ok := s.redirectProvider(id)
	return ok
}

func (s *Server) redirectProvider(id string) (providerEntry, bool) {
	for _, p := range s.providers {
		if p.ID() == id && p.Form() == FormRedirect {
			return providerEntry{ID: p.ID(), Label: p.Label()}, true
		}
	}
	return providerEntry{}, false
}

func randomFlowID() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

func inviteFlowKey(flowID string) string {
	sum := sha256.Sum256([]byte(flowID))
	return inviteFlowPrefix + hex.EncodeToString(sum[:])
}

func userMessage(err error) string {
	msg := strings.TrimPrefix(err.Error(), ErrOnboardingInvalid.Error()+": ")
	if msg == "" {
		return "Please check your input and try again."
	}
	return strings.ToUpper(msg[:1]) + msg[1:] + "."
}

const (
	selfServiceWindow          = 15 * time.Minute
	maxPasswordChangeFailures  = 5
	maxForgotRequestsPerIP     = 5
	maxForgotRequestsPerTarget = 3

	limitPasswordChange = "pwchange_fail"
	limitResetAddress   = "pwreset_ip"
	limitResetTarget    = "pwreset_id"
)

// maxSelfServiceKeys bounds how many addresses, or how many identifiers, are counted at
// once, so requests that each name a new one cannot fill the shared state. It is a
// variable only so a test can bound it at something a database can be filled to.
var maxSelfServiceKeys = 100_000

type rateCounter struct {
	Count int       `json:"count"`
	Until time.Time `json:"until"`
}

// reserveAttempt charges one attempt to who and reports whether it is within limit. The
// check and the charge are one step, so parallel requests cannot all pass on the same
// count. An error is a limit that could not be read or written, and the caller refuses.
func (s *Server) reserveAttempt(ctx context.Context, kind, who string, limit int) (bool, error) {
	key := state.Key(kind, who)
	room, err := s.roomFor(ctx, kind, key)
	if err != nil {
		return false, err
	}
	allowed := false
	err = s.state.Update(ctx, key, func(cur *state.Entry) (*state.Entry, error) {
		allowed = false
		var c rateCounter
		if cur != nil {
			if err := json.Unmarshal(cur.Value, &c); err != nil {
				return nil, fmt.Errorf("decode a self-service limit: %w", err)
			}
		} else if !room {
			return nil, nil
		}
		now := s.state.Now()
		if !c.Until.After(now) {
			c = rateCounter{Until: now.Add(selfServiceWindow)}
		}
		if c.Count >= limit {
			return cur, nil
		}
		c.Count++
		raw, err := json.Marshal(c)
		if err != nil {
			return nil, fmt.Errorf("encode a self-service limit: %w", err)
		}
		allowed = true
		return &state.Entry{Value: raw, Expires: c.Until}, nil
	})
	if err != nil {
		return false, err
	}
	return allowed, nil
}

// roomFor reports whether a key not yet counted may be. A full table refuses the new key
// and does not evict one: evicting would let a flood clear the count it had run up.
func (s *Server) roomFor(ctx context.Context, kind, key string) (bool, error) {
	n, err := s.state.Count(ctx, kind+":")
	if err != nil {
		return false, fmt.Errorf("count self-service limits: %w", err)
	}
	if n < maxSelfServiceKeys {
		return true, nil
	}
	s.log.Warn("the table of self-service limits is full, so new callers are refused", "kind", kind)
	_, known, err := s.state.Get(ctx, key)
	return known, err
}

// refundAttempt gives back a charge for an attempt that guessed nothing. It outlives the
// request, since a client that leaves early must not keep a charge it did not earn.
func (s *Server) refundAttempt(ctx context.Context, kind, who string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	err := s.state.Update(ctx, state.Key(kind, who), func(cur *state.Entry) (*state.Entry, error) {
		if cur == nil {
			return nil, nil
		}
		var c rateCounter
		if err := json.Unmarshal(cur.Value, &c); err != nil {
			return nil, fmt.Errorf("decode a self-service limit: %w", err)
		}
		if c.Count <= 1 {
			return nil, nil
		}
		c.Count--
		raw, err := json.Marshal(c)
		if err != nil {
			return nil, fmt.Errorf("encode a self-service limit: %w", err)
		}
		return &state.Entry{Value: raw, Expires: cur.Expires}, nil
	})
	if err != nil {
		s.log.Error("refund a self-service attempt", "error", err)
	}
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		writeJSONError(w, http.StatusForbidden, "password changes require a browser session")
		return
	}
	id, ok := IdentityFrom(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "sign in required")
		return
	}
	svc := s.selfService()
	if svc == nil || !svc.CanChangePassword(r.Context(), id) {
		writeJSONError(w, http.StatusForbidden, "this account cannot change its password here")
		return
	}
	var req struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	if req.CurrentPassword == "" || req.NewPassword == "" {
		writeJSONError(w, http.StatusBadRequest, "current password and new password are required")
		return
	}
	account := strings.ToLower(strings.TrimSpace(id.Subject))
	allowed, err := s.reserveAttempt(r.Context(), limitPasswordChange, account, maxPasswordChangeFailures)
	if err != nil {
		s.log.Error("charge a password change", "error", err)
		writeJSONError(w, http.StatusServiceUnavailable, "password changes are temporarily unavailable; try again later")
		return
	}
	if !allowed {
		writeJSONError(w, http.StatusTooManyRequests, "too many incorrect password attempts; try again later")
		return
	}
	updated, err := svc.ChangePassword(r.Context(), id, req.CurrentPassword, req.NewPassword)
	switch {
	case err == nil:
		s.refundAttempt(r.Context(), limitPasswordChange, account)
		// Re-resolve access as a fresh sign-in so this session adopts the
		// incremented revocation generation while every other session ends.
		res, rerr := s.access.resolve(r.Context(), updated, true)
		if rerr != nil || res.Denial != denyNone {
			s.sessions.End(w, r)
			writeJSONError(w, http.StatusInternalServerError, "password updated, but session refresh failed; please sign in again")
			return
		}
		s.sessions.drop(r.Context(), r)
		kept := updated
		kept.Roles = res.Identity.Roles
		kept.DirectoryGen = res.Generation
		secret, serr := s.sessions.start(r.Context(), w, kept)
		if serr != nil {
			s.log.Error("refresh session after password change", "error", serr)
			writeJSONError(w, http.StatusInternalServerError, "password updated, but session refresh failed; please sign in again")
			return
		}
		s.record(r.Context(), AuditEvent{Actor: actorOf(kept), Action: "user.password_change", Target: kept.Subject, Outcome: "ok"})
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"status": "ok",
			"csrf":   s.csrf.Token(secret),
		})
	case errors.Is(err, ErrWrongPassword):
		s.record(r.Context(), AuditEvent{Actor: actorOf(id), Action: "user.password_change", Target: id.Subject, Outcome: "denied", Detail: "wrong current password"})
		writeJSONError(w, http.StatusForbidden, "current password is incorrect")
	case errors.Is(err, ErrOnboardingInvalid):
		// The new password was refused before the current one was looked at.
		s.refundAttempt(r.Context(), limitPasswordChange, account)
		writeJSONError(w, http.StatusBadRequest, userMessage(err))
	default:
		s.log.Error("self-service password change", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not update password")
	}
}

func (s *Server) forgotPasswordPage(w http.ResponseWriter, r *http.Request) {
	svc := s.selfService()
	if svc == nil || !svc.CanRequestPasswordReset() {
		http.NotFound(w, r)
		return
	}
	csrfTok, err := s.formCSRFToken(w, r)
	if err != nil {
		http.Error(w, "could not prepare the form", http.StatusInternalServerError)
		return
	}
	data := s.page()
	data.CSRF = csrfTok
	s.write(w, "forgot_password.html", http.StatusOK, data)
}

func (s *Server) forgotPasswordSubmit(w http.ResponseWriter, r *http.Request) {
	svc := s.selfService()
	if svc == nil || !svc.CanRequestPasswordReset() {
		http.NotFound(w, r)
		return
	}
	if !s.verifyPublicPostCSRF(r) {
		http.Error(w, "the request did not come from this site", http.StatusForbidden)
		return
	}
	identifier := strings.TrimSpace(r.PostFormValue("identifier"))
	allowed, err := s.admitForgotPassword(r, identifier)
	if err != nil {
		// Said for every identifier alike, so it does not tell which accounts exist.
		s.log.Error("charge a password reset request", "error", err)
		http.Error(w, "password resets are temporarily unavailable; try again later", http.StatusServiceUnavailable)
		return
	}
	if allowed {
		s.queuePasswordReset(svc, identifier)
	}
	csrfTok, err := s.formCSRFToken(w, r)
	if err != nil {
		http.Error(w, "could not prepare the form", http.StatusInternalServerError)
		return
	}
	data := s.page()
	data.CSRF = csrfTok
	data.ResetRequested = true
	s.write(w, "forgot_password.html", http.StatusOK, data)
}

// admitForgotPassword charges a reset request to its address and then to the account it
// names. A request over its address's limit is not charged to the account: one client
// could otherwise lock a person out of resets, and add a row for each name it makes up.
func (s *Server) admitForgotPassword(r *http.Request, identifier string) (bool, error) {
	allowed, err := s.reserveAttempt(r.Context(), limitResetAddress, ClientAddress(r, s.trustForwardedFor), maxForgotRequestsPerIP)
	if err != nil || !allowed || identifier == "" {
		return false, err
	}
	return s.reserveAttempt(r.Context(), limitResetTarget, strings.ToLower(identifier), maxForgotRequestsPerTarget)
}

// queuePasswordReset looks the account up and sends the mail after the answer has gone. A
// request that waited for it would take longer for an account that exists.
func (s *Server) queuePasswordReset(svc PasswordSelfService, identifier string) {
	started := s.background.start(func(ctx context.Context) {
		// The HTTP server recovers a handler's panic. Here one would end the process.
		defer func() {
			if rec := recover(); rec != nil {
				s.log.Error("self-service password reset request panicked", "panic", rec)
			}
		}()
		outcome := "ok"
		if err := svc.RequestPasswordReset(ctx, identifier); err != nil {
			s.log.Error("self-service password reset request", "error", err)
			outcome = "error"
		}
		s.recordThrottled(ctx, "password-reset-request", 10*time.Second, AuditEvent{
			Action:  "user.password_reset_request",
			Outcome: outcome,
		})
	})
	if !started {
		s.log.Warn("a password reset request was dropped: too many are waiting, or the server is stopping")
	}
}
