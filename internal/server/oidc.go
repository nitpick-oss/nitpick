package server

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v4"
)

// GitHubOIDCIssuer is the issuer of GitHub Actions OIDC identity tokens.
const GitHubOIDCIssuer = "https://token.actions.githubusercontent.com"

// oidcKeyRefresh bounds how often an unknown key id triggers a JWKS fetch, so a
// flood of tokens naming random key ids cannot turn into a flood of requests to
// the issuer.
const oidcKeyRefresh = time.Minute

// OIDCVerifier verifies RS256 workload identity tokens against an issuer's JWKS
// and caches the fetched signing keys across components.
type OIDCVerifier struct {
	issuer   string
	audience string
	jwksURL  string
	client   *http.Client

	mu      sync.Mutex
	keys    map[string]*rsa.PublicKey
	fetched time.Time
	// fetchMu serializes fetches without holding mu across the network.
	fetchMu sync.Mutex
}

// NewOIDCVerifier builds a verifier for tokens signed by issuer for audience.
// Empty jwksURL defaults to issuer/.well-known/jwks. Nil client uses a client
// with a timeout.
func NewOIDCVerifier(issuer, audience, jwksURL string, client *http.Client) *OIDCVerifier {
	return &OIDCVerifier{
		issuer:   issuer,
		audience: audience,
		jwksURL:  jwksURL,
		client:   client,
	}
}

func (v *OIDCVerifier) resolvedJWKSURL() string {
	if v.jwksURL != "" {
		return v.jwksURL
	}
	return strings.TrimRight(v.issuer, "/") + "/.well-known/jwks"
}

// Verify checks bearer's RS256 signature and required claims and returns the
// verified subject claim. Every refusal returns false with no detail so callers
// cannot distinguish which check rejected a token.
func (v *OIDCVerifier) Verify(ctx context.Context, bearer string) (string, bool) {
	if v == nil || v.issuer == "" || v.audience == "" || bearer == "" {
		return "", false
	}
	claims := &jwt.RegisteredClaims{}
	_, err := jwt.ParseWithClaims(bearer, claims, func(t *jwt.Token) (any, error) {
		kid, _ := t.Header["kid"].(string)
		if kid == "" {
			return nil, errors.New("token names no key")
		}
		return v.key(ctx, kid)
	},
		// RS256 only. A verifier that takes the algorithm from the token can be
		// handed "none", or an HMAC keyed with the public key it publishes.
		jwt.WithValidMethods([]string{"RS256"}),
	)
	// Required claims are checked explicitly: jwt/v4 treats an absent expiry as
	// valid, and its issuer and audience checks are opt-in.
	if err != nil || claims.ExpiresAt == nil || claims.Subject == "" ||
		!claims.VerifyIssuer(v.issuer, true) || !claims.VerifyAudience(v.audience, true) {
		return "", false
	}
	return claims.Subject, true
}

func (v *OIDCVerifier) key(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	if k, done, err := v.cached(kid); done {
		return k, err
	}
	// One fetch at a time, without holding mu across the network, so a slow
	// issuer cannot stall tokens whose signing key is already cached.
	v.fetchMu.Lock()
	defer v.fetchMu.Unlock()
	if k, done, err := v.cached(kid); done {
		return k, err
	}
	keys, err := v.fetch(ctx)
	v.mu.Lock()
	// Stamp before checking err so a failing issuer is not queried on every
	// unknown key id, except when the caller cancelled its own context.
	if err == nil || ctx.Err() == nil {
		v.fetched = time.Now()
	}
	if err == nil {
		v.keys = keys
	}
	k, ok := v.keys[kid]
	v.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("no key %q", kid)
	}
	return k, nil
}

func (v *OIDCVerifier) cached(kid string) (key *rsa.PublicKey, done bool, err error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if k, ok := v.keys[kid]; ok {
		return k, true, nil
	}
	if !v.fetched.IsZero() && time.Since(v.fetched) < oidcKeyRefresh {
		return nil, true, fmt.Errorf("no key %q", kid)
	}
	return nil, false, nil
}

func (v *OIDCVerifier) fetch(ctx context.Context) (map[string]*rsa.PublicKey, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.resolvedJWKSURL(), nil)
	if err != nil {
		return nil, err
	}
	c := v.client
	if c == nil {
		c = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch signing keys: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch signing keys: %s", resp.Status)
	}
	var set struct {
		Keys []struct {
			Kty, Kid, N, E string
		} `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&set); err != nil {
		return nil, fmt.Errorf("decode signing keys: %w", err)
	}
	keys := map[string]*rsa.PublicKey{}
	for _, k := range set.Keys {
		if k.Kty != "RSA" {
			continue
		}
		n, errN := base64.RawURLEncoding.DecodeString(k.N)
		e, errE := base64.RawURLEncoding.DecodeString(k.E)
		if errN != nil || errE != nil || len(e) == 0 || len(e) > 4 {
			continue
		}
		exp := 0
		for _, b := range e {
			exp = exp<<8 | int(b)
		}
		keys[k.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: exp}
	}
	return keys, nil
}

// ExpireKeyCache marks the cached key fetch timestamp stale so the next unknown
// key id triggers a JWKS refresh while keeping already-cached keys usable.
func (v *OIDCVerifier) ExpireKeyCache() {
	v.mu.Lock()
	v.fetched = time.Now().Add(-2 * oidcKeyRefresh)
	v.mu.Unlock()
}

// OIDCRule grants a role on one server component to workflows whose verified
// subject claim matches Pattern.
type OIDCRule struct {
	Component string
	Role      string
	// Pattern matches the entire subject claim; "*" matches any run of
	// characters including "/" and ":".
	Pattern string
	re      *regexp.Regexp
}

// Match reports whether subject matches the rule's pattern.
func (r OIDCRule) Match(subject string) bool {
	return r.re != nil && r.re.MatchString(subject)
}

var oidcComponentRoles = map[string]map[string]bool{
	"notary":   {"authoritative": true, "provisional": true, "read": true},
	"insights": {"write": true, "read": true},
	"gateway":  {"use": true},
}

// ParseOIDCRule parses either component:role:subject-pattern (for notary,
// insights, or gateway) or the shorthand notary form role:subject-pattern.
// Shorthand rules apply only to the notary so existing deployments never gain
// unintended insights or gateway access.
func ParseOIDCRule(v string) (OIDCRule, error) {
	first, rest, ok := strings.Cut(v, ":")
	if !ok || first == "" || rest == "" {
		return OIDCRule{}, errors.New("oidc rule must be component:role:subject-pattern or notary role:subject-pattern")
	}
	if roles, isComponent := oidcComponentRoles[first]; isComponent {
		role, pattern, hasPattern := strings.Cut(rest, ":")
		if !hasPattern || role == "" || pattern == "" {
			return OIDCRule{}, fmt.Errorf("oidc rule for %s must be %s:role:subject-pattern", first, first)
		}
		if !roles[role] {
			return OIDCRule{}, fmt.Errorf("unknown %s role %q", first, role)
		}
		return compileOIDCRule(first, role, pattern)
	}
	if oidcComponentRoles["notary"][first] {
		return compileOIDCRule("notary", first, rest)
	}
	return OIDCRule{}, fmt.Errorf("unknown oidc component or notary role %q: use notary:<authoritative|provisional|read>:pattern, insights:<write|read>:pattern, or gateway:use:pattern", first)
}

func compileOIDCRule(component, role, pattern string) (OIDCRule, error) {
	quoted := regexp.QuoteMeta(pattern)
	re, err := regexp.Compile("^" + strings.ReplaceAll(quoted, `\*`, ".*") + "$")
	if err != nil {
		return OIDCRule{}, fmt.Errorf("oidc subject pattern %q: %w", pattern, err)
	}
	return OIDCRule{Component: component, Role: role, Pattern: pattern, re: re}, nil
}

// OIDCAuthorizer checks workload identity tokens against component-scoped allow
// rules using a shared OIDCVerifier.
type OIDCAuthorizer struct {
	verifier *OIDCVerifier
	allow    []OIDCRule
}

// NewOIDCAuthorizer builds an authorizer over verifier and allow. Rules are
// evaluated in order per component; the first matching rule decides the role.
func NewOIDCAuthorizer(verifier *OIDCVerifier, allow []OIDCRule) *OIDCAuthorizer {
	cp := append([]OIDCRule(nil), allow...)
	return &OIDCAuthorizer{verifier: verifier, allow: cp}
}

// Verifier returns the underlying token verifier so callers can share its JWKS
// cache.
func (a *OIDCAuthorizer) Verifier() *OIDCVerifier {
	if a == nil {
		return nil
	}
	return a.verifier
}

// HasComponent reports whether at least one rule grants access to component.
func (a *OIDCAuthorizer) HasComponent(component string) bool {
	if a == nil {
		return false
	}
	for _, r := range a.allow {
		if r.Component == component {
			return true
		}
	}
	return false
}

// Authenticate verifies bearer and matches it against rules for component.
// Rules for other components are ignored, so a token authorized only for one
// component is always refused by every other component.
func (a *OIDCAuthorizer) Authenticate(ctx context.Context, component, bearer string) (subject, role string, ok bool) {
	m, ok := a.AuthenticateRule(ctx, component, bearer)
	return m.Subject, m.Role, ok
}

// OIDCMatch is a verified workload and the rule that let it in.
type OIDCMatch struct {
	// Subject is the token's subject claim. A workload can mint many: GitHub puts the git
	// ref in it, so anyone who can push a branch has a new one.
	Subject string
	Role    string
	// RulePattern is the subject pattern of the rule that matched, as the operator wrote
	// it. A limit counted against it cannot be reset by changing the subject.
	RulePattern string
}

// AuthenticateRule is Authenticate, and also says which rule matched.
func (a *OIDCAuthorizer) AuthenticateRule(ctx context.Context, component, bearer string) (OIDCMatch, bool) {
	if a == nil || a.verifier == nil || component == "" || bearer == "" || !a.HasComponent(component) {
		return OIDCMatch{}, false
	}
	sub, valid := a.verifier.Verify(ctx, bearer)
	if !valid {
		return OIDCMatch{}, false
	}
	for _, r := range a.allow {
		if r.Component == component && r.Match(sub) {
			return OIDCMatch{Subject: sub, Role: r.Role, RulePattern: r.Pattern}, true
		}
	}
	return OIDCMatch{}, false
}
