// Package idp lets the server act as an OpenID Connect identity provider for other
// applications that are deployed with it, so a person signed in here signs in there.
//
// It is the authorization code flow with PKCE and nothing else: no implicit or
// hybrid flow, no password grant, no refresh token, no dynamic registration, no
// consent screen (a client is one the operator wrote into the configuration, which
// is the consent). A client is confidential and holds a secret.
//
// Who may sign in to a client is decided here, not there. A client names a role, and
// a person who does not hold it is refused before any code exists; the client has no
// way to ask for a person this server would not vouch for. The roles are the ones
// the server works out for the session at the moment of the request, so a person
// removed from a group is refused at their next authorize, not at the next login.
//
// A code lives for a minute in the shared state and is redeemed once, by the single
// step that removes it, so a replayed code finds nothing however many replicas or
// retries ask. Nothing that is a valid code or token is stored: the store is keyed by
// a hash.
package idp

import (
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v4"

	"github.com/nitpick-oss/nitpick/internal/server"
	"github.com/nitpick-oss/nitpick/internal/server/state"
)

const (
	// AuthorizePath is under /ui/ because that is where a sign-in may send a person
	// back to: a visitor with no session is sent to the login page and returned here.
	AuthorizePath = "/ui/oauth/authorize"
	// TokenPath is where a client redeems a code.
	TokenPath = "/oauth/token"
	// UserinfoPath answers for an access token.
	UserinfoPath = "/oauth/userinfo"
	// JWKSPath publishes the signing keys.
	JWKSPath = "/oauth/jwks"
	// DiscoveryPath is the document a client is pointed at: the issuer plus this.
	DiscoveryPath = "/.well-known/openid-configuration"

	// CodeTTL is how long an authorization code can be redeemed.
	CodeTTL = time.Minute
	// TokenTTL is how long an ID token and an access token are good for.
	TokenTTL = 5 * time.Minute
	// MaxPending bounds the codes and tokens kept, so a signed-in person who loops on
	// authorize cannot fill the shared state.
	MaxPending = 2000

	maxBody = 8 << 10

	codeKind   = "idp:code"
	accessKind = "idp:access"
)

// Client is an application allowed to sign people in through this server.
type Client struct {
	ID string
	// SecretHash is the hex SHA-256 of the client's secret. A fast hash is enough
	// because the secret is 256 random bits, not something a person chose.
	SecretHash string
	// RedirectURIs are the only places a code is sent, compared exactly.
	RedirectURIs []string
	// Role is the role a person must hold to sign in to this client.
	Role server.Role
	// Name is the label of the link the web app shows to a person who may use this
	// client. Empty means the id.
	Name string
	// LaunchURL is where that link goes: the application's own start of its
	// sign-in. Empty means the client has no link.
	LaunchURL string
}

// Options are what the server's configuration decides.
type Options struct {
	// Issuer is the address clients are told, with no trailing slash. It is https, and
	// the path under it that serves this component is the root.
	Issuer  string
	Keys    []*ecdsa.PrivateKey
	Clients []Client
	// EmailDomain gives a person who signs in with a password an address: their user
	// name at this domain. Empty means only a user name that already is an address has
	// one.
	EmailDomain string
	// EmailResolver looks up the address an administrator vouched for. It answers
	// server.ErrOperatorNamed when there is none and the user name may stand for one, as
	// EmailDomain says. Any other error, or an address that is not verified, refuses the
	// sign-in. Nil derives every address from the user name, except for an account in this
	// server's database, which is refused: its user name may be one the person chose.
	EmailResolver func(ctx context.Context, id server.Identity) (email string, verified bool, err error)
}

// Component implements server.Component.
type Component struct {
	st      *state.Store
	audit   server.Auditor
	log     *slog.Logger
	issuer  string
	signers []signer
	clients map[string]Client
	order   []Client // as configured, so the links keep the operator's order
	domain  string
	resolve func(ctx context.Context, id server.Identity) (email string, verified bool, err error)
}

type discard struct{}

func (discard) Record(context.Context, server.AuditEvent) {}

var (
	hexHash   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	challenge = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
	verifier  = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)
	userName  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	address   = regexp.MustCompile(`^[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+$`)
	hostName  = regexp.MustCompile(`^[a-z0-9-]+(\.[a-z0-9-]+)+$`)
)

// NewComponent returns the component. Every refusal is at start-up: a provider that
// starts with a client it cannot serve, or a key it cannot sign with, answers and
// does nothing.
func NewComponent(st *state.Store, audit server.Auditor, o Options, log *slog.Logger) (*Component, error) {
	if st == nil {
		return nil, errors.New("idp: needs the shared state")
	}
	u, err := url.Parse(o.Issuer)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil || strings.HasSuffix(o.Issuer, "/") {
		return nil, fmt.Errorf("idp: issuer %q must be an https address with no trailing slash, query or fragment", o.Issuer)
	}
	if len(o.Keys) == 0 {
		return nil, errors.New("idp: no signing key")
	}
	if o.EmailDomain != "" && !hostName.MatchString(o.EmailDomain) {
		return nil, fmt.Errorf("idp: email_domain %q is not a lower-case domain name", o.EmailDomain)
	}
	if len(o.Clients) == 0 {
		return nil, errors.New("idp: no client is configured, so no one could sign in")
	}
	clients := map[string]Client{}
	for _, c := range o.Clients {
		if err := checkClient(c); err != nil {
			return nil, err
		}
		if _, dup := clients[c.ID]; dup {
			return nil, fmt.Errorf("idp: client %q is listed twice", c.ID)
		}
		clients[c.ID] = c
	}
	order := slices.Clone(o.Clients)
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	if audit == nil {
		audit = discard{}
	}
	c := &Component{st: st, audit: audit, log: log, issuer: o.Issuer, clients: clients, order: order, domain: o.EmailDomain, resolve: o.EmailResolver}
	for _, k := range o.Keys {
		s, err := newSigner(k)
		if err != nil {
			return nil, fmt.Errorf("idp: %w", err)
		}
		c.signers = append(c.signers, s)
	}
	return c, nil
}

func checkClient(c Client) error {
	switch {
	case c.ID == "" || strings.ContainsAny(c.ID, " :\t\r\n"):
		return fmt.Errorf("idp: client id %q must be non-empty and hold no space or colon", c.ID)
	case !hexHash.MatchString(c.SecretHash):
		return fmt.Errorf("idp: client %q: secret_hash must be the 64 hex digits of a SHA-256", c.ID)
	case c.Role == "":
		return fmt.Errorf("idp: client %q names no role, so it would let in everyone who can sign in", c.ID)
	case len(c.RedirectURIs) == 0:
		return fmt.Errorf("idp: client %q has no redirect_uris", c.ID)
	}
	for _, ru := range c.RedirectURIs {
		u, err := url.Parse(ru)
		loopback := err == nil && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1")
		if err != nil || u.Host == "" || u.Fragment != "" || u.User != nil || (u.Scheme != "https" && (u.Scheme != "http" || !loopback)) {
			return fmt.Errorf("idp: client %q: redirect uri %q must be https with no fragment (http only for localhost)", c.ID, ru)
		}
	}
	return checkLaunch(c)
}

// checkLaunch holds the link to the hosts the client already redirects to, so a typo
// in launch_url cannot send people, signed in here, to a site the operator never named.
func checkLaunch(c Client) error {
	if c.LaunchURL == "" {
		return nil
	}
	u, err := url.Parse(c.LaunchURL)
	loopback := err == nil && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1")
	if err != nil || u.Host == "" || u.Fragment != "" || u.User != nil || (u.Scheme != "https" && (u.Scheme != "http" || !loopback)) {
		return fmt.Errorf("idp: client %q: launch_url %q must be https with no fragment (http only for localhost)", c.ID, c.LaunchURL)
	}
	for _, ru := range c.RedirectURIs {
		if r, err := url.Parse(ru); err == nil && r.Host == u.Host {
			return nil
		}
	}
	return fmt.Errorf("idp: client %q: launch_url %q is on a host that none of its redirect_uris use", c.ID, c.LaunchURL)
}

// Links implements server.LinkLister: one link for each client with a launch_url
// whose role the person holds, in the order the clients were configured.
func (c *Component) Links(id server.Identity) []server.Link {
	var out []server.Link
	for _, cl := range c.order {
		if cl.LaunchURL == "" || !id.Has(cl.Role) {
			continue
		}
		name := cl.Name
		if name == "" {
			name = cl.ID
		}
		out = append(out, server.Link{Name: name, URL: cl.LaunchURL})
	}
	return out
}

// Name implements server.Component.
func (c *Component) Name() string { return "idp" }

// Prefixes implements server.Component.
func (c *Component) Prefixes() []string {
	return []string{"/ui/oauth/", "/oauth/", "/.well-known/"}
}

// Health implements server.Component.
func (c *Component) Health(ctx context.Context) error {
	_, err := c.st.Count(ctx, codeKind+":")
	return err
}

// Routes implements server.Component. The authorize route authenticates by the
// session, which the server has already read; the client's routes carry no session
// and authenticate by what they present.
func (c *Component) Routes() []server.Route {
	h := func(f http.HandlerFunc) http.Handler { return f }
	return []server.Route{
		{Pattern: "GET " + DiscoveryPath, Handler: h(c.discovery)},
		{Pattern: "GET " + JWKSPath, Handler: h(c.jwks)},
		{Pattern: "GET " + AuthorizePath, Handler: h(c.authorize)},
		{Pattern: "POST " + TokenPath, Handler: h(c.token)},
		{Pattern: "GET " + UserinfoPath, Handler: h(c.userinfo)},
		{Pattern: "POST " + UserinfoPath, Handler: h(c.userinfo)},
	}
}

func (c *Component) discovery(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "public, max-age=300")
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                c.issuer,
		"authorization_endpoint":                c.issuer + AuthorizePath,
		"token_endpoint":                        c.issuer + TokenPath,
		"userinfo_endpoint":                     c.issuer + UserinfoPath,
		"jwks_uri":                              c.issuer + JWKSPath,
		"response_types_supported":              []string{"code"},
		"response_modes_supported":              []string{"query"},
		"grant_types_supported":                 []string{"authorization_code"},
		"subject_types_supported":               []string{"public"},
		"id_token_signing_alg_values_supported": []string{"ES256"},
		"scopes_supported":                      []string{"openid", "email", "profile"},
		"token_endpoint_auth_methods_supported": []string{"client_secret_basic", "client_secret_post"},
		"code_challenge_methods_supported":      []string{"S256"},
		"claims_supported":                      []string{"sub", "iss", "aud", "exp", "iat", "auth_time", "nonce", "email", "email_verified", "name", "groups", "roles"},
		// RFC 9207: a client that is told which issuer answered can refuse a response
		// from another, which is the defence against a mix-up between two providers.
		"authorization_response_iss_parameter_supported": true,
	})
}

func (c *Component) jwks(w http.ResponseWriter, r *http.Request) {
	keys := make([]map[string]string, 0, len(c.signers))
	for _, s := range c.signers {
		keys = append(keys, s.jwk)
	}
	w.Header().Set("Cache-Control", "public, max-age=300")
	writeJSON(w, http.StatusOK, map[string]any{"keys": keys})
}

// person is what a code and an access token remember about who signed in. It is the
// claims, fixed when the person was asked, so what a client reads is what was true
// then and not what another request changed in between.
type person struct {
	Sub    string   `json:"s"`
	Name   string   `json:"n,omitempty"`
	Email  string   `json:"e"`
	Groups []string `json:"g"`
	Roles  []string `json:"r"`
	At     int64    `json:"t"`
}

// grant is what is kept against an authorization code.
type grant struct {
	Client      string `json:"c"`
	RedirectURI string `json:"u"`
	Challenge   string `json:"h"`
	Nonce       string `json:"n,omitempty"`
	Person      person `json:"p"`
}

func (c *Component) authorize(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	q := r.URL.Query()
	one := func(name string) (string, bool) {
		v := q[name]
		if len(v) > 1 {
			return "", false
		}
		if len(v) == 0 {
			return "", true
		}
		return v[0], true
	}

	// Until the client and the redirect are known to belong together, an error is
	// shown here and never sent anywhere: a redirect to an address the request chose
	// is an open redirect.
	clientID, ok1 := one("client_id")
	redirect, ok2 := one("redirect_uri")
	client, known := c.clients[clientID]
	if !ok1 || !ok2 || !known || !contains(client.RedirectURIs, redirect) {
		http.Error(w, "this sign-in request names an application or return address that is not registered", http.StatusBadRequest)
		return
	}
	fail := func(code, desc string) {
		c.deny(w, r, redirect, q.Get("state"), code, desc)
	}
	for _, name := range []string{"response_type", "scope", "state", "nonce", "code_challenge", "code_challenge_method", "prompt"} {
		if _, ok := one(name); !ok {
			fail("invalid_request", name+" is given twice")
			return
		}
	}
	if q.Has("request") || q.Has("request_uri") {
		fail("request_not_supported", "request objects are not supported")
		return
	}
	if q.Get("response_type") != "code" {
		fail("unsupported_response_type", "only the code flow is supported")
		return
	}
	if !contains(strings.Fields(q.Get("scope")), "openid") {
		fail("invalid_scope", "the openid scope is required")
		return
	}
	if q.Get("code_challenge_method") != "S256" || !challenge.MatchString(q.Get("code_challenge")) {
		fail("invalid_request", "PKCE with S256 is required")
		return
	}
	if len(q.Get("state")) > 512 || len(q.Get("nonce")) > 512 {
		fail("invalid_request", "state or nonce is too long")
		return
	}

	id, signedIn := server.IdentityFrom(r.Context())
	if !signedIn {
		if contains(strings.Fields(q.Get("prompt")), "none") {
			fail("login_required", "no one is signed in")
			return
		}
		http.Redirect(w, r, "/auth/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
		return
	}

	actor := id.Provider + ":" + id.Subject
	if !id.Has(client.Role) {
		c.audit.Record(r.Context(), server.AuditEvent{Actor: actor, Action: "idp.authorize", Target: client.ID, Outcome: "denied", Detail: "lacks the " + string(client.Role) + " role"})
		fail("access_denied", "this account may not sign in to that application")
		return
	}
	email, ok, err := c.email(r.Context(), id)
	if err != nil {
		c.log.Error("idp: look up an email address", "error", err)
		fail("server_error", "the account's email address could not be read")
		return
	}
	if !ok {
		c.audit.Record(r.Context(), server.AuditEvent{Actor: actor, Action: "idp.authorize", Target: client.ID, Outcome: "denied", Detail: "the account has no email address"})
		fail("access_denied", "this account has no email address to give")
		return
	}

	raw, err := randomToken()
	if err != nil {
		c.log.Error("idp: make a code", "error", err)
		fail("server_error", "a code could not be made")
		return
	}
	roles := make([]string, 0, len(id.Roles))
	for _, role := range id.Roles {
		roles = append(roles, string(role))
	}
	groups := append([]string{}, id.Groups...)
	rec := grant{
		Client: client.ID, RedirectURI: redirect, Challenge: q.Get("code_challenge"), Nonce: q.Get("nonce"),
		Person: person{Sub: actor, Name: id.Display(), Email: email, Groups: groups, Roles: roles, At: c.st.Now().Unix()},
	}
	if err := c.put(r.Context(), codeKind, raw, rec, CodeTTL); err != nil {
		c.log.Error("idp: keep a code", "error", err)
		fail("server_error", "a code could not be kept")
		return
	}
	c.audit.Record(r.Context(), server.AuditEvent{Actor: actor, Action: "idp.authorize", Target: client.ID, Outcome: "ok"})
	c.back(w, r, redirect, url.Values{"code": {raw}, "state": nonEmpty(q.Get("state"))})
}

// deny sends the person back to the client with an error, as RFC 6749 4.1.2.1 has it.
func (c *Component) deny(w http.ResponseWriter, r *http.Request, redirect, state, code, desc string) {
	v := url.Values{"error": {code}, "error_description": {desc}}
	if state != "" {
		v.Set("state", state)
	}
	c.back(w, r, redirect, v)
}

// back sends the browser to a registered redirect address with the answer in its
// query, and names this issuer in it (RFC 9207).
func (c *Component) back(w http.ResponseWriter, r *http.Request, redirect string, v url.Values) {
	u, err := url.Parse(redirect)
	if err != nil {
		http.Error(w, "the return address is not valid", http.StatusBadRequest)
		return
	}
	q := u.Query()
	for k, vs := range v {
		for _, x := range vs {
			q.Set(k, x)
		}
	}
	q.Set("iss", c.issuer)
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), http.StatusSeeOther)
}

// email is the address the person is known by, or false. Only a password sign-in has
// one to give: an administrator set it, or wrote the user name it is derived from. A user
// name the person chose on an invite is only their claim, and so is what another provider
// reports about them. Passing either on as verified would make this server vouch for
// something it never checked.
func (c *Component) email(ctx context.Context, id server.Identity) (string, bool, error) {
	if id.Provider != "password" {
		return "", false, nil
	}
	if c.resolve == nil {
		if id.LocalAccount {
			return "", false, nil
		}
		email, ok := c.derivedEmail(id)
		return email, ok, nil
	}
	email, verified, err := c.resolve(ctx, id)
	if errors.Is(err, server.ErrOperatorNamed) {
		email, ok := c.derivedEmail(id)
		return email, ok, nil
	}
	if err != nil {
		return "", false, err
	}
	email = strings.ToLower(email)
	if !verified || !address.MatchString(email) {
		return "", false, nil
	}
	return email, true, nil
}

// derivedEmail reads an address out of a user name an operator wrote.
func (c *Component) derivedEmail(id server.Identity) (string, bool) {
	name := strings.ToLower(id.Subject)
	switch {
	case address.MatchString(name):
		return name, true
	case c.domain != "" && userName.MatchString(name):
		return name + "@" + c.domain, true
	}
	return "", false
}

func (c *Component) token(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	if err := r.ParseForm(); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	client, status, failure := c.authenticate(r)
	if failure != "" {
		if status == http.StatusUnauthorized {
			w.Header().Set("WWW-Authenticate", `Basic realm="idp"`)
		}
		oauthError(w, status, failure)
		return
	}
	if r.PostForm.Get("grant_type") != "authorization_code" {
		oauthError(w, http.StatusBadRequest, "unsupported_grant_type")
		return
	}

	// The code is taken before it is checked, so a wrong guess burns it. An attacker
	// who stole a code cannot retry the verifier against it.
	var rec grant
	e, found, err := c.st.Take(r.Context(), state.Key(codeKind, r.PostForm.Get("code")))
	if err != nil {
		c.log.Error("idp: redeem a code", "error", err)
		oauthError(w, http.StatusInternalServerError, "server_error")
		return
	}
	if !found || json.Unmarshal(e.Value, &rec) != nil {
		oauthError(w, http.StatusBadRequest, "invalid_grant")
		return
	}
	v := r.PostForm.Get("code_verifier")
	sum := sha256.Sum256([]byte(v))
	if rec.Client != client.ID ||
		subtle.ConstantTimeCompare([]byte(rec.RedirectURI), []byte(r.PostForm.Get("redirect_uri"))) != 1 ||
		!verifier.MatchString(v) ||
		subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(rec.Challenge)) != 1 {
		c.audit.Record(r.Context(), server.AuditEvent{Actor: rec.Person.Sub, Action: "idp.token", Target: client.ID, Outcome: "denied", Detail: "the code did not match the request"})
		oauthError(w, http.StatusBadRequest, "invalid_grant")
		return
	}

	now := c.st.Now()
	idToken, err := c.sign(jwt.MapClaims{
		"iss": c.issuer, "sub": rec.Person.Sub, "aud": client.ID,
		"iat": now.Unix(), "exp": now.Add(TokenTTL).Unix(), "auth_time": rec.Person.At,
		"email": rec.Person.Email, "email_verified": true, "name": rec.Person.Name,
		"groups": rec.Person.Groups, "roles": rec.Person.Roles,
	}, rec.Nonce)
	access, err2 := randomToken()
	if err != nil || err2 != nil {
		c.log.Error("idp: sign a token", "error", errors.Join(err, err2))
		oauthError(w, http.StatusInternalServerError, "server_error")
		return
	}
	if err := c.put(r.Context(), accessKind, access, rec.Person, TokenTTL); err != nil {
		c.log.Error("idp: keep an access token", "error", err)
		oauthError(w, http.StatusInternalServerError, "server_error")
		return
	}
	c.audit.Record(r.Context(), server.AuditEvent{Actor: rec.Person.Sub, Action: "idp.token", Target: client.ID, Outcome: "ok"})
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token": access, "token_type": "Bearer", "expires_in": int(TokenTTL.Seconds()),
		"id_token": idToken, "scope": "openid email profile",
	})
}

// authenticate finds the client and checks its secret. The secret is compared as a
// hash in constant time. A failure writes nothing to the shared state: counting
// failures per client would let anyone lock the real client out, and a secret of 256
// random bits does not need the count.
func (c *Component) authenticate(r *http.Request) (Client, int, string) {
	id, secret, basic := r.PostForm.Get("client_id"), r.PostForm.Get("client_secret"), false
	if h := r.Header.Get("Authorization"); h != "" {
		if secret != "" {
			return Client{}, http.StatusBadRequest, "invalid_request"
		}
		user, pass, ok := r.BasicAuth()
		if !ok {
			return Client{}, http.StatusUnauthorized, "invalid_client"
		}
		u, err1 := url.QueryUnescape(user)
		p, err2 := url.QueryUnescape(pass)
		if err1 != nil || err2 != nil {
			return Client{}, http.StatusUnauthorized, "invalid_client"
		}
		id, secret, basic = u, p, true
	}
	cl, known := c.clients[id]
	sum := sha256.Sum256([]byte(secret))
	want, _ := hex.DecodeString(cl.SecretHash)
	// The compare runs for an unknown client too, against a zero hash, so the time
	// does not say which client ids exist.
	if len(want) != sha256.Size {
		want = make([]byte, sha256.Size)
	}
	match := subtle.ConstantTimeCompare(sum[:], want) == 1
	if !known || secret == "" || !match {
		status := http.StatusBadRequest
		if basic {
			status = http.StatusUnauthorized
		}
		return Client{}, status, "invalid_client"
	}
	return cl, 0, ""
}

func (c *Component) userinfo(w http.ResponseWriter, r *http.Request) {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || tok == "" {
		w.Header().Set("WWW-Authenticate", `Bearer`)
		oauthError(w, http.StatusUnauthorized, "invalid_token")
		return
	}
	e, found, err := c.st.Get(r.Context(), state.Key(accessKind, tok))
	var p person
	if err != nil {
		oauthError(w, http.StatusInternalServerError, "server_error")
		return
	}
	if !found || json.Unmarshal(e.Value, &p) != nil {
		w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
		oauthError(w, http.StatusUnauthorized, "invalid_token")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"sub": p.Sub, "name": p.Name, "email": p.Email, "email_verified": true, "groups": p.Groups, "roles": p.Roles,
	})
}

// sign makes an ID token with the first key.
func (c *Component) sign(claims jwt.MapClaims, nonce string) (string, error) {
	if nonce != "" {
		claims["nonce"] = nonce
	}
	s := c.signers[0]
	t := jwt.NewWithClaims(jwt.SigningMethodES256, claims)
	t.Header["kid"] = s.kid
	return t.SignedString(s.key)
}

// put keeps a value under a hash of its secret name, making room first when too many
// are kept.
func (c *Component) put(ctx context.Context, kind, secret string, v any, ttl time.Duration) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	for range 2 {
		n, err := c.st.Count(ctx, kind+":")
		if err != nil {
			return err
		}
		if n < MaxPending {
			break
		}
		if _, err := c.st.DeleteOldest(ctx, kind+":"); err != nil {
			return err
		}
	}
	return c.st.Put(ctx, state.Key(kind, secret), state.Entry{Value: b, Expires: c.st.Now().Add(ttl)})
}

func randomToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func nonEmpty(s string) []string {
	if s == "" {
		return nil
	}
	return []string{s}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	if w.Header().Get("Cache-Control") == "" {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Pragma", "no-cache")
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func oauthError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"error": code})
}
