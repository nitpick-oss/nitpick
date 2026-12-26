// Package device lets a person sign a command-line client in to the server, by the
// device authorization grant (RFC 8628): the client asks for a code, the person
// opens the server in a browser they are already signed in to and approves it, and
// the client receives machine tokens of its own.
//
// The tokens are the ones an administrator could make on the Tokens page, made for
// one person and one machine, so they appear there and are revoked there. Nothing
// here widens what a token can do: a person who may approve is a person who is
// signed in with the role the server names, and the roles minted are fixed by the
// server's configuration, not asked for by the client.
//
// A grant lives in the shared state for ten minutes. Approving only marks it. The
// tokens are made when the client, holding the device code, asks for them, in the
// one step that removes the grant, so no secret is ever stored and a grant is
// redeemed once however many servers or retries ask.
package device

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nitpick-oss/nitpick/internal/server"
	"github.com/nitpick-oss/nitpick/internal/server/access"
	"github.com/nitpick-oss/nitpick/internal/server/auth"
	"github.com/nitpick-oss/nitpick/internal/server/state"
)

const (
	// Prefix is the path the component owns.
	Prefix = "/v1/device/"
	// ApprovalPath is the page a person opens to approve, under /ui/ so that a
	// visitor who is not signed in is sent to sign in and back.
	ApprovalPath = "/ui/device"

	// CodeTTL is how long a grant can be approved and redeemed.
	CodeTTL = 10 * time.Minute
	// PollSeconds is the shortest interval between a client's polls.
	PollSeconds = 5
	// MaxPending bounds the grants kept, so callers who need no sign-in cannot
	// fill the shared state.
	MaxPending = 500
	// MaxPerAddress bounds how many sign-ins one address may start in CodeTTL, so that no one
	// client can use up MaxPending and leave everyone else unable to sign in.
	MaxPerAddress = 20
	// DefaultTokenDays is how long a minted token lasts when the server does not say.
	DefaultTokenDays = 90

	maxBody = 4 << 10

	// userAlphabet has no vowels, so a code cannot spell a word, and none of the
	// characters people confuse. Twenty letters over eight places is about 35 bits,
	// which a signed-in approver's five wrong guesses in a quarter hour cannot touch.
	userAlphabet = "BCDFGHJKLMNPQRSTVWXZ"
	userLen      = 8

	statusPending  = "pending"
	statusApproved = "approved"
	statusDenied   = "denied"

	codeKind = "device:code"
	userKind = "device:user"
	addrKind = "device:addr"
)

// Grant is one token a sign-in makes: the component it is for and the role it holds.
type Grant struct {
	Component string `json:"component"`
	Role      string `json:"role"`
}

// Minter makes and revokes machine tokens. access.Store is the one.
type Minter interface {
	CreateToken(ctx context.Context, req access.NewTokenRequest, by string) (access.Token, string, error)
	RevokeToken(ctx context.Context, id uint) (access.Token, error)
}

// Options are what the server's configuration decides.
type Options struct {
	// Approver is a role the server's rules already hand to the people trusted to
	// read its data, so approving a sign-in needs no role of its own to grant.
	Approver server.Role
	// Grants are the tokens a sign-in makes, one each.
	Grants []Grant
	// TokenDays is how long they last. Zero is DefaultTokenDays.
	TokenDays int
	// Investigation, when its URL is set, adds an ingest key made by Investigation to
	// each sign-in. It is not a token of this server and is not revoked here.
	Investigation Investigation
	// Directory is asked again about the approver when the tokens are made. Nil asks no one.
	Directory server.Directory
	// TrustForwardedFor is server.Config.TrustForwardedFor, for the limit on each address.
	TrustForwardedFor bool
}

// Component implements server.Component.
type Component struct {
	st       *state.Store
	mint     Minter
	audit    server.Auditor
	log      *slog.Logger
	approver server.Role
	grants   []Grant
	days     int
	guesses  *auth.Limiter

	directory         server.Directory
	trustForwardedFor bool

	inv       Investigation
	invClient *http.Client
}

// NewComponent returns the component. A component that could approve no one or make
// no token is an error: it would start and do nothing.
func NewComponent(st *state.Store, mint Minter, audit server.Auditor, o Options, log *slog.Logger) (*Component, error) {
	switch {
	case st == nil || mint == nil:
		return nil, errors.New("device: needs the shared state and a token store")
	case o.Approver == "":
		return nil, errors.New("device: no role is allowed to approve a sign-in")
	case len(o.Grants) == 0:
		return nil, errors.New("device: no token would be made; turn on the notary or insights")
	case o.TokenDays < 0 || o.TokenDays > access.MaxExpiryDays:
		return nil, fmt.Errorf("device: token_days must be from 1 to %d", access.MaxExpiryDays)
	}
	if o.TokenDays == 0 {
		o.TokenDays = DefaultTokenDays
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	if audit == nil {
		audit = discard{}
	}
	g := auth.DefaultLimiter("device")
	g.Use(st, func(op string, err error) { log.Error("device: "+op, "error", err) })
	c := &Component{st: st, mint: mint, audit: audit, log: log, approver: o.Approver, grants: o.Grants, days: o.TokenDays, guesses: g,
		directory: o.Directory, trustForwardedFor: o.TrustForwardedFor}
	if o.Investigation.URL != "" || o.Investigation.IssuerKeyFile != "" {
		u, err := CheckInvestigation(o.Investigation)
		if err != nil {
			return nil, err
		}
		c.inv = Investigation{URL: u, IssuerKeyFile: o.Investigation.IssuerKeyFile}
		pu, _ := url.Parse(u)
		c.invClient = newInvestigationClient(pu.Hostname(), investigationTimeout)
	}
	return c, nil
}

type discard struct{}

func (discard) Record(context.Context, server.AuditEvent) {}

// Name implements server.Component.
func (c *Component) Name() string { return "device" }

// Prefixes implements server.Component.
func (c *Component) Prefixes() []string { return []string{Prefix} }

// Health implements server.Component.
func (c *Component) Health(ctx context.Context) error {
	_, err := c.st.Count(ctx, codeKind+":")
	return err
}

// Routes implements server.Component. The first two take no session: the client has
// none, and the device code is what authenticates its poll.
func (c *Component) Routes() []server.Route {
	h := func(f http.HandlerFunc) http.Handler { return f }
	return []server.Route{
		{Pattern: "POST /v1/device/code", Handler: h(c.start)},
		{Pattern: "POST /v1/device/token", Handler: h(c.poll)},
		{Pattern: "GET /v1/device/pending", Need: c.approver, Handler: h(c.lookup)},
		{Pattern: "POST /v1/device/decision", Need: c.approver, Handler: h(c.decide)},
	}
}

// grant is what is kept for one sign-in. Its key is the hash of the device code.
type grant struct {
	UserCode   string `json:"u"`
	ClientName string `json:"c"`
	Hostname   string `json:"h"`
	Status     string `json:"s"`
	ApprovedBy string `json:"a,omitempty"`
	Interval   int    `json:"i"`
	LastPoll   int64  `json:"p,omitempty"`

	// Who approved, in the parts a directory is asked by, and the count of revocations their
	// session was good for.
	Provider     string `json:"op,omitempty"`
	Subject      string `json:"os,omitempty"`
	DirectoryKey string `json:"ok,omitempty"`
	Generation   uint64 `json:"og,omitempty"`
}

func (g grant) entry(expires time.Time) *state.Entry {
	b, _ := json.Marshal(g)
	return &state.Entry{Value: b, Expires: expires}
}

func decodeGrant(e *state.Entry) (grant, bool) {
	var g grant
	if e == nil || json.Unmarshal(e.Value, &g) != nil {
		return grant{}, false
	}
	return g, true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func oauthError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"error": code})
}

func actor(r *http.Request) string {
	if id, ok := server.IdentityFrom(r.Context()); ok {
		return id.Provider + ":" + id.Subject
	}
	return ""
}

// label keeps what a client says about itself to something a person can read on the
// approval page: printable, one line, and at most max bytes. It is shown to the approver and kept in
// a token's name, so it must not carry markup-looking control characters or run long.
func label(s string, max int) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		switch {
		case unicode.IsControl(r), r == '<', r == '>', r == '"', r == '`':
			continue
		}
		if b.Len()+utf8.RuneLen(r) > max {
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func newUserCode() (string, error) {
	var b strings.Builder
	n := big.NewInt(int64(len(userAlphabet)))
	for i := 0; i < userLen; i++ {
		v, err := rand.Int(rand.Reader, n)
		if err != nil {
			return "", fmt.Errorf("read random bytes: %w", err)
		}
		b.WriteByte(userAlphabet[v.Int64()])
	}
	return b.String(), nil
}

// display is a user code as the person reads it, XXXX-XXXX.
func display(code string) string { return code[:4] + "-" + code[4:] }

// normalize reads a code as typed: any case, with or without the hyphen or spaces.
func normalize(s string) (string, bool) {
	s = strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(strings.TrimSpace(s)))
	if len(s) != userLen {
		return "", false
	}
	for _, r := range s {
		if !strings.ContainsRune(userAlphabet, r) {
			return "", false
		}
	}
	return s, true
}

func newDeviceCode() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("read random bytes: %w", err)
	}
	return "npd_" + base64.RawURLEncoding.EncodeToString(b[:]), nil
}

var (
	errTaken   = errors.New("user code taken")
	errTooMany = errors.New("too many sign-ins from one address")
)

// countStart charges a sign-in to the address that asks for it, and is errTooMany when that address
// has had its share. The times are in the shared state, so asking another replica gains nothing. A
// refused request is not counted, or a client that keeps trying would never be let back in.
func (c *Component) countStart(ctx context.Context, addr string) error {
	return c.st.Update(ctx, state.Key(addrKind, addr), func(cur *state.Entry) (*state.Entry, error) {
		var starts []int64
		if cur != nil {
			_ = json.Unmarshal(cur.Value, &starts) // what cannot be read counts as none
		}
		now := c.st.Now()
		starts = slices.DeleteFunc(starts, func(at int64) bool { return at <= now.Add(-CodeTTL).UnixNano() })
		if len(starts) >= MaxPerAddress {
			return nil, errTooMany
		}
		b, err := json.Marshal(append(starts, now.UnixNano()))
		if err != nil {
			return nil, fmt.Errorf("encode the sign-ins of an address: %w", err)
		}
		return &state.Entry{Value: b, Expires: now.Add(CodeTTL)}, nil
	})
}

type startRequest struct {
	ClientName string `json:"client_name"`
	Hostname   string `json:"hostname"`
}

// start begins a sign-in. It takes no session and no secret, so what it can cost is
// bounded: one small entry that expires, no more than MaxPending of them, and no more than
// MaxPerAddress of those from one address.
func (c *Component) start(w http.ResponseWriter, r *http.Request) {
	var req startRequest
	if body, _ := io.ReadAll(io.LimitReader(r.Body, maxBody)); len(body) > 0 {
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			oauthError(w, http.StatusBadRequest, "invalid_request")
			return
		}
	}
	ctx := r.Context()
	if n, err := c.st.Count(ctx, codeKind+":"); err != nil {
		c.log.Error("device: count the pending sign-ins", "error", err)
		oauthError(w, http.StatusInternalServerError, "server_error")
		return
	} else if n >= MaxPending {
		oauthError(w, http.StatusServiceUnavailable, "temporarily_unavailable")
		return
	}
	switch err := c.countStart(ctx, server.ClientAddress(r, c.trustForwardedFor)); {
	case errors.Is(err, errTooMany):
		oauthError(w, http.StatusTooManyRequests, "slow_down")
		return
	case err != nil:
		c.log.Error("device: count the sign-ins of an address", "error", err)
		oauthError(w, http.StatusInternalServerError, "server_error")
		return
	}
	g := grant{ClientName: label(req.ClientName, 60), Hostname: label(req.Hostname, 60), Status: statusPending, Interval: PollSeconds}
	if g.ClientName == "" {
		g.ClientName = "nitpick"
	}
	expires := c.st.Now().Add(CodeTTL)
	for range 5 {
		user, err := newUserCode()
		if err != nil {
			oauthError(w, http.StatusInternalServerError, "server_error")
			return
		}
		device, err := newDeviceCode()
		if err != nil {
			oauthError(w, http.StatusInternalServerError, "server_error")
			return
		}
		codeKey, userKey := state.Key(codeKind, device), state.Key(userKind, user)
		err = c.st.Update(ctx, userKey, func(cur *state.Entry) (*state.Entry, error) {
			if cur != nil {
				return nil, errTaken
			}
			return &state.Entry{Value: []byte(codeKey), Expires: expires}, nil
		})
		if errors.Is(err, errTaken) {
			continue
		}
		if err != nil {
			c.log.Error("device: claim a user code", "error", err)
			oauthError(w, http.StatusInternalServerError, "server_error")
			return
		}
		g.UserCode = user
		if err := c.st.Put(ctx, codeKey, *g.entry(expires)); err != nil {
			_ = c.st.Delete(ctx, userKey)
			c.log.Error("device: keep a sign-in", "error", err)
			oauthError(w, http.StatusInternalServerError, "server_error")
			return
		}
		c.audit.Record(ctx, server.AuditEvent{Action: "device.request", Target: describe(g), Outcome: "ok"})
		writeJSON(w, http.StatusOK, map[string]any{
			"device_code":       device,
			"user_code":         display(user),
			"verification_path": ApprovalPath,
			"expires_in":        int(CodeTTL.Seconds()),
			"interval":          PollSeconds,
		})
		return
	}
	oauthError(w, http.StatusServiceUnavailable, "temporarily_unavailable")
}

func describe(g grant) string {
	if g.Hostname == "" {
		return g.ClientName
	}
	return g.ClientName + " on " + g.Hostname
}

type pollRequest struct {
	DeviceCode string `json:"device_code"`
}

// MintedToken is one token a redeemed sign-in made. Secret is shown here and nowhere
// else.
type MintedToken struct {
	Component string     `json:"component"`
	Role      string     `json:"role"`
	Name      string     `json:"name"`
	Secret    string     `json:"secret"`
	ExpiresAt *time.Time `json:"expires_at"`
	// URL is where the secret is used, for a key made by another service. A token of
	// this server leaves it out, and a client that does not know it ignores it.
	URL string `json:"url,omitempty"`
}

// poll answers the client. Every answer but the last is an RFC 8628 error code; the
// last is the tokens.
func (c *Component) poll(w http.ResponseWriter, r *http.Request) {
	var req pollRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || !strings.HasPrefix(req.DeviceCode, "npd_") {
		oauthError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	ctx := r.Context()
	codeKey := state.Key(codeKind, req.DeviceCode)

	var (
		reply string
		done  *grant
		redem bool
	)
	err := c.st.Update(ctx, codeKey, func(cur *state.Entry) (*state.Entry, error) {
		reply, done, redem = "", nil, false
		g, ok := decodeGrant(cur)
		if !ok {
			// Unknown, expired and already redeemed read the same, so a caller learns
			// nothing about which device codes ever existed.
			reply = "expired_token"
			return nil, nil
		}
		switch g.Status {
		case statusDenied:
			reply, done = "access_denied", &g
			return nil, nil
		case statusApproved:
			done, redem = &g, true
			return nil, nil
		}
		now := c.st.Now().UnixNano()
		reply = "authorization_pending"
		if g.LastPoll != 0 && now-g.LastPoll < int64(g.Interval)*int64(time.Second) {
			// RFC 8628 section 3.5: a client that polls early is told to slow down and
			// its interval grows, so a loop that ignores the interval costs itself.
			g.Interval += PollSeconds
			reply = "slow_down"
		}
		g.LastPoll = now
		return g.entry(cur.Expires), nil
	})
	if err != nil {
		c.log.Error("device: poll", "error", err)
		oauthError(w, http.StatusInternalServerError, "server_error")
		return
	}
	if done != nil {
		_ = c.st.Delete(ctx, state.Key(userKind, done.UserCode))
	}
	switch {
	case redem:
		c.redeem(ctx, w, codeKey, *done)
	case reply != "":
		oauthError(w, http.StatusBadRequest, reply)
	}
}

// redeem makes the tokens. The grant is already gone, so a second poll finds nothing
// and cannot make a second set. If making them fails the grant is put back for a
// short while, so the client's next poll is a retry and the approval is not wasted.
//
// Whoever approved may have been switched off since, and a token outlives a session by months, so
// they are looked up again first. If that cannot be done, nothing is made.
func (c *Component) redeem(ctx context.Context, w http.ResponseWriter, codeKey string, g grant) {
	active, err := c.approverActive(ctx, g)
	if err == nil && !active {
		c.audit.Record(ctx, server.AuditEvent{Actor: g.ApprovedBy, Action: "device.redeem", Target: describe(g), Outcome: "denied", Detail: "whoever approved it may no longer use the server"})
		oauthError(w, http.StatusBadRequest, "access_denied")
		return
	}
	var made []MintedToken
	if err == nil {
		made, err = c.mintAll(ctx, codeKey, g)
	}
	if err != nil {
		c.log.Error("device: make the tokens", "error", err)
		c.audit.Record(ctx, server.AuditEvent{Actor: g.ApprovedBy, Action: "device.redeem", Target: describe(g), Outcome: "error"})
		retry := g
		retry.LastPoll = 0
		if perr := c.st.Put(context.WithoutCancel(ctx), codeKey, *retry.entry(c.st.Now().Add(2 * time.Minute))); perr != nil {
			c.log.Error("device: keep a sign-in for a retry", "error", perr)
		}
		oauthError(w, http.StatusInternalServerError, "server_error")
		return
	}
	if c.inv.URL != "" {
		made = c.withInvestigation(ctx, g, made)
	}
	// The secrets are not in the event, and nor are their hashes.
	c.audit.Record(ctx, server.AuditEvent{Actor: g.ApprovedBy, Action: "device.redeem", Target: describe(g), Outcome: "ok", Detail: fmt.Sprintf("%d tokens", len(made))})
	writeJSON(w, http.StatusOK, map[string]any{"tokens": made, "approved_by": g.ApprovedBy})
}

// approverActive reports whether the person who approved may still use the server, and has not had
// their sessions revoked since: the approval may be what a stolen session was used for.
func (c *Component) approverActive(ctx context.Context, g grant) (bool, error) {
	if g.Provider == "" || g.Subject == "" {
		return false, nil
	}
	if c.directory == nil {
		return true, nil
	}
	name := g.DirectoryKey
	if name == "" {
		name = g.Subject
	}
	entry, err := c.directory.Lookup(ctx, g.Provider, name)
	if err != nil {
		return false, fmt.Errorf("look up the approver: %w", err)
	}
	revoked := entry.Governed && entry.Generation > g.Generation
	return entry.Allows() && !revoked, nil
}

// withInvestigation adds the ingest key. It cannot fail the sign-in: the tokens of this
// server are made and the grant is spent, so a refusal only leaves the entry out. The
// log and the audit event carry the status code and nothing of either key.
func (c *Component) withInvestigation(ctx context.Context, g grant, made []MintedToken) []MintedToken {
	name := label(fmt.Sprintf("nitpick login: %s on %s", g.ApprovedBy, g.ClientName), 100)
	got, err := c.issueInvestigationKey(ctx, name)
	if err != nil {
		var ie errInvestigation
		if !errors.As(err, &ie) {
			ie = errInvestigation{reason: "unknown"}
		}
		c.log.Error("device: investigation key not made", "reason", ie.reason, "status", ie.status)
		c.audit.Record(ctx, server.AuditEvent{Actor: g.ApprovedBy, Action: "device.investigation", Target: describe(g), Outcome: "error", Detail: fmt.Sprintf("%s, status %d", ie.reason, ie.status)})
		return made
	}
	c.audit.Record(ctx, server.AuditEvent{Actor: g.ApprovedBy, Action: "device.investigation", Target: describe(g), Outcome: "ok"})
	return append(made, MintedToken{Component: InvestigationComponent, Secret: got.Key, ExpiresAt: got.ExpiresAt, URL: c.inv.URL})
}

// maxTokenName is the longest name a token may have, in bytes.
const maxTokenName = 100

// tokenName names a sign-in's tokens for the machine and the approver. The suffix tells two sign-ins
// from one host and one person apart, and the name has to be unique for its component, so it is
// what is before the suffix that is cut to fit.
func tokenName(g grant, codeKey string) string {
	suffix := " " + codeKey[len(codeKey)-12:]
	return label(fmt.Sprintf("device %s %s", g.Hostname, g.ApprovedBy), maxTokenName-len(suffix)) + suffix
}

func (c *Component) mintAll(ctx context.Context, codeKey string, g grant) ([]MintedToken, error) {
	name := tokenName(g, codeKey)
	var (
		out  []MintedToken
		made []access.Token
	)
	for _, want := range c.grants {
		tok, secret, err := c.mint.CreateToken(ctx, access.NewTokenRequest{Component: want.Component, Name: name, Role: want.Role, ExpiresInDays: c.days, Owner: g.ApprovedBy,
			OwnerProvider: g.Provider, OwnerSubject: g.Subject, OwnerDirectoryKey: g.DirectoryKey}, g.ApprovedBy)
		if err != nil {
			// A sign-in makes all its tokens or none: one that holds an insights token
			// and no notary token has nothing the person was shown.
			for _, t := range made {
				if _, rerr := c.mint.RevokeToken(context.WithoutCancel(ctx), t.ID); rerr != nil {
					c.log.Error("device: revoke a token from a failed sign-in", "error", rerr)
				}
			}
			return nil, fmt.Errorf("make the %s token: %w", want.Component, err)
		}
		made = append(made, tok)
		out = append(out, MintedToken{Component: tok.Component, Role: tok.Role, Name: tok.Name, Secret: secret, ExpiresAt: tok.ExpiresAt})
	}
	return out, nil
}

// lookup shows an approver what a code is for, so they approve a request they
// recognise and not whatever code they were handed.
func (c *Component) lookup(w http.ResponseWriter, r *http.Request) {
	who := actor(r)
	if ok, _ := c.guesses.Allowed(r.Context(), who); !ok {
		oauthError(w, http.StatusTooManyRequests, "slow_down")
		return
	}
	code, ok := normalize(r.URL.Query().Get("user_code"))
	if !ok {
		c.guesses.Fail(r.Context(), who)
		oauthError(w, http.StatusNotFound, "unknown_code")
		return
	}
	g, _, found := c.find(r.Context(), code)
	if !found || g.Status != statusPending {
		c.guesses.Fail(r.Context(), who)
		oauthError(w, http.StatusNotFound, "unknown_code")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"user_code":   display(code),
		"client_name": g.ClientName,
		"hostname":    g.Hostname,
		"grants":      c.grants,
		"token_days":  c.days,
	})
}

// find reads a grant by its user code.
func (c *Component) find(ctx context.Context, userCode string) (grant, string, bool) {
	e, ok, err := c.st.Get(ctx, state.Key(userKind, userCode))
	if err != nil || !ok {
		return grant{}, "", false
	}
	codeKey := string(e.Value)
	ce, ok, err := c.st.Get(ctx, codeKey)
	if err != nil || !ok {
		return grant{}, "", false
	}
	g, ok := decodeGrant(&ce)
	return g, codeKey, ok
}

type decisionRequest struct {
	UserCode string `json:"user_code"`
	Approve  bool   `json:"approve"`
}

// decide records the approver's answer. It moves a pending grant and nothing else,
// so approving twice, or approving what is denied, changes nothing.
func (c *Component) decide(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	who := actor(r)
	if ok, _ := c.guesses.Allowed(ctx, who); !ok {
		oauthError(w, http.StatusTooManyRequests, "slow_down")
		return
	}
	var req decisionRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	code, ok := normalize(req.UserCode)
	if !ok {
		c.guesses.Fail(ctx, who)
		oauthError(w, http.StatusNotFound, "unknown_code")
		return
	}
	g, codeKey, found := c.find(ctx, code)
	if !found {
		c.guesses.Fail(ctx, who)
		oauthError(w, http.StatusNotFound, "unknown_code")
		return
	}
	id, _ := server.IdentityFrom(ctx)
	var decided grant
	moved := false
	err := c.st.Update(ctx, codeKey, func(cur *state.Entry) (*state.Entry, error) {
		moved = false
		now, ok := decodeGrant(cur)
		if !ok || now.Status != statusPending {
			return cur, nil
		}
		now.Status = statusDenied
		if req.Approve {
			now.Status, now.ApprovedBy = statusApproved, who
			now.Provider, now.Subject, now.DirectoryKey, now.Generation = id.Provider, id.Subject, id.DirectoryKey, id.DirectoryGen
		}
		decided, moved = now, true
		return now.entry(cur.Expires), nil
	})
	if err != nil {
		c.log.Error("device: record a decision", "error", err)
		oauthError(w, http.StatusInternalServerError, "server_error")
		return
	}
	if !moved {
		oauthError(w, http.StatusConflict, "already_decided")
		return
	}
	action := "device.deny"
	if req.Approve {
		action = "device.approve"
	}
	c.audit.Record(ctx, server.AuditEvent{Actor: who, Action: action, Target: describe(g), Outcome: "ok"})
	writeJSON(w, http.StatusOK, map[string]any{"status": decided.Status})
}

var _ server.Component = (*Component)(nil)
