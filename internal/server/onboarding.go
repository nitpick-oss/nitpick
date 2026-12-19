package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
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
)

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
	s.mux.HandleFunc("POST /auth/invite/{token}/sso", s.inviteRedeemSSODirect)
	s.mux.HandleFunc("GET /ui/invite", s.inviteSSOPage)
	s.mux.HandleFunc("POST /ui/invite", s.inviteSSORedeem)
	s.mux.HandleFunc("GET /auth/reset/{token}", s.resetPage)
	s.mux.HandleFunc("POST /auth/reset/{token}", s.resetSubmit)
}

func (s *Server) formCSRFToken(w http.ResponseWriter, r *http.Request) (string, error) {
	if _, secret, ok := s.sessions.Lookup(r); ok {
		return s.csrf.Token(secret), nil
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
	http.Redirect(w, r, "/auth/"+providerID+"/login?next="+url.QueryEscape("/ui/invite"), http.StatusSeeOther)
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
	for _, p := range s.providers {
		if p.ID() == id && p.Form() == FormRedirect {
			return true
		}
	}
	return false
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
