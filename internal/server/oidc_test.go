package server

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v4"
)

type testOIDCIssuer struct {
	key  *rsa.PrivateKey
	srv  *httptest.Server
	hits int
}

func newTestOIDCIssuer(t *testing.T) *testOIDCIssuer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	iss := &testOIDCIssuer{key: key}
	iss.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		iss.hits++
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "kid": "k1",
			"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		}}})
	}))
	t.Cleanup(iss.srv.Close)
	return iss
}

func (p *testOIDCIssuer) sign(t *testing.T, subject string, mutate func(*jwt.RegisteredClaims)) string {
	t.Helper()
	claims := &jwt.RegisteredClaims{
		Issuer:    "https://issuer.test",
		Subject:   subject,
		Audience:  jwt.ClaimStrings{"np.example.com"},
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(5 * time.Minute)),
	}
	if mutate != nil {
		mutate(claims)
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	tok.Header["kid"] = "k1"
	signed, err := tok.SignedString(p.key)
	if err != nil {
		t.Fatal(err)
	}
	return signed
}

func mustParseOIDCRule(t *testing.T, raw string) OIDCRule {
	t.Helper()
	r, err := ParseOIDCRule(raw)
	if err != nil {
		t.Fatalf("ParseOIDCRule(%q): %v", raw, err)
	}
	return r
}

func TestParseOIDCRuleAcceptsComponentQualifiedAndNotaryShorthand(t *testing.T) {
	cases := []struct {
		raw       string
		component string
		role      string
		pattern   string
	}{
		{"authoritative:repo:acme/app:ref:refs/heads/main", "notary", "authoritative", "repo:acme/app:ref:refs/heads/main"},
		{"provisional:repo:acme/app:*", "notary", "provisional", "repo:acme/app:*"},
		{"read:repo:acme/*", "notary", "read", "repo:acme/*"},
		{"notary:authoritative:repo:acme/app:ref:refs/heads/main", "notary", "authoritative", "repo:acme/app:ref:refs/heads/main"},
		{"notary:provisional:repo:acme/app:*", "notary", "provisional", "repo:acme/app:*"},
		{"notary:read:repo:acme/*", "notary", "read", "repo:acme/*"},
		{"insights:write:repo:acme/app:*", "insights", "write", "repo:acme/app:*"},
		{"insights:read:repo:acme/*", "insights", "read", "repo:acme/*"},
		{"gateway:use:repo:acme/app:*", "gateway", "use", "repo:acme/app:*"},
	}
	for _, tc := range cases {
		r, err := ParseOIDCRule(tc.raw)
		if err != nil {
			t.Errorf("ParseOIDCRule(%q) failed: %v", tc.raw, err)
			continue
		}
		if r.Component != tc.component || r.Role != tc.role || r.Pattern != tc.pattern {
			t.Errorf("ParseOIDCRule(%q) = {%q %q %q}, want {%q %q %q}",
				tc.raw, r.Component, r.Role, r.Pattern, tc.component, tc.role, tc.pattern)
		}
	}
}

func TestParseOIDCRuleRefusesInvalidComponentsRolesAndEmptyPatterns(t *testing.T) {
	bad := []string{
		"",
		"notary",
		"notary:",
		"notary:provisional",
		"notary:provisional:",
		"notary:write:repo:acme/app:*",
		"insights:use:repo:acme/app:*",
		"insights:write:",
		"gateway:read:repo:acme/app:*",
		"gateway:use:",
		"scim:write:repo:acme/app:*",
		"write:repo:acme/app:*",
		"use:repo:acme/app:*",
		":repo:acme/app:*",
	}
	for _, raw := range bad {
		if r, err := ParseOIDCRule(raw); err == nil {
			t.Errorf("ParseOIDCRule(%q) accepted as %+v", raw, r)
		}
	}
}

func TestOIDCAuthorizerIsolatesRulesStrictlyPerComponent(t *testing.T) {
	idp := newTestOIDCIssuer(t)
	v := NewOIDCVerifier("https://issuer.test", "np.example.com", idp.srv.URL, nil)
	auth := NewOIDCAuthorizer(v, []OIDCRule{
		mustParseOIDCRule(t, "provisional:repo:acme/app:*"),
		mustParseOIDCRule(t, "insights:write:repo:acme/app:pull_request"),
	})

	tok := idp.sign(t, "repo:acme/app:pull_request", nil)

	if sub, role, ok := auth.Authenticate(context.Background(), "notary", tok); !ok || role != "provisional" || sub != "repo:acme/app:pull_request" {
		t.Fatalf("notary got (%q, %q, %v)", sub, role, ok)
	}
	if sub, role, ok := auth.Authenticate(context.Background(), "insights", tok); !ok || role != "write" || sub != "repo:acme/app:pull_request" {
		t.Fatalf("insights got (%q, %q, %v)", sub, role, ok)
	}
	// Least privilege: notary and insights rules must never grant gateway access.
	if sub, role, ok := auth.Authenticate(context.Background(), "gateway", tok); ok {
		t.Fatalf("gateway accepted token without a gateway rule: (%q, %q)", sub, role)
	}
	// Shared verifier cache: both notary and insights reused one JWKS fetch.
	if idp.hits != 1 {
		t.Errorf("JWKS fetched %d times across components, want 1", idp.hits)
	}
}

func TestOIDCAuthorizerEvaluatesFirstMatchingRulePerComponent(t *testing.T) {
	idp := newTestOIDCIssuer(t)
	v := NewOIDCVerifier("https://issuer.test", "np.example.com", idp.srv.URL, nil)
	auth := NewOIDCAuthorizer(v, []OIDCRule{
		mustParseOIDCRule(t, "insights:write:repo:acme/app:ref:refs/heads/main"),
		mustParseOIDCRule(t, "insights:read:repo:acme/*"),
		mustParseOIDCRule(t, "gateway:use:repo:acme/app:*"),
	})

	mainTok := idp.sign(t, "repo:acme/app:ref:refs/heads/main", nil)
	if _, role, ok := auth.Authenticate(context.Background(), "insights", mainTok); !ok || role != "write" {
		t.Fatalf("main insights = (%q, %v), want write", role, ok)
	}
	otherTok := idp.sign(t, "repo:acme/other:pull_request", nil)
	if _, role, ok := auth.Authenticate(context.Background(), "insights", otherTok); !ok || role != "read" {
		t.Fatalf("other insights = (%q, %v), want read", role, ok)
	}
	if _, _, ok := auth.Authenticate(context.Background(), "gateway", otherTok); ok {
		t.Fatal("other repo matched acme/app gateway rule")
	}
	if _, role, ok := auth.Authenticate(context.Background(), "gateway", mainTok); !ok || role != "use" {
		t.Fatalf("app gateway = (%q, %v), want use", role, ok)
	}
}

func TestOIDCVerifierRefusesMissingClaimsAndNonRS256(t *testing.T) {
	idp := newTestOIDCIssuer(t)
	v := NewOIDCVerifier("https://issuer.test", "np.example.com", idp.srv.URL, nil)

	// Positive control proves refusal is due to the mutated claim, not a broken verifier.
	if sub, ok := v.Verify(context.Background(), idp.sign(t, "repo:acme/app:pull_request", nil)); !ok || sub == "" {
		t.Fatal("valid control token was refused")
	}

	cases := map[string]func(*jwt.RegisteredClaims){
		"wrong audience": func(c *jwt.RegisteredClaims) { c.Audience = jwt.ClaimStrings{"other"} },
		"wrong issuer":   func(c *jwt.RegisteredClaims) { c.Issuer = "https://evil.test" },
		"expired":        func(c *jwt.RegisteredClaims) { c.ExpiresAt = jwt.NewNumericDate(time.Now().Add(-time.Minute)) },
		"missing expiry": func(c *jwt.RegisteredClaims) { c.ExpiresAt = nil },
		"empty subject":  func(c *jwt.RegisteredClaims) { c.Subject = "" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			if sub, ok := v.Verify(context.Background(), idp.sign(t, "repo:acme/app:pull_request", mutate)); ok {
				t.Fatalf("accepted invalid token with subject %q", sub)
			}
		})
	}

	hs := jwt.NewWithClaims(jwt.SigningMethodHS256, &jwt.RegisteredClaims{
		Issuer:    "https://issuer.test",
		Subject:   "repo:acme/app:pull_request",
		Audience:  jwt.ClaimStrings{"np.example.com"},
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Minute)),
	})
	hs.Header["kid"] = "k1"
	mac, err := hs.SignedString(idp.key.N.Bytes())
	if err != nil {
		t.Fatalf("sign HS256 test token: %v", err)
	}
	if _, ok := v.Verify(context.Background(), mac); ok {
		t.Fatal("accepted HS256 token")
	}
}

func TestAMatchNamesTheRuleSoALimitSurvivesANewGitRef(t *testing.T) {
	idp := newTestOIDCIssuer(t)
	v := NewOIDCVerifier("https://issuer.test", "np.example.com", idp.srv.URL, nil)
	auth := NewOIDCAuthorizer(v, []OIDCRule{
		mustParseOIDCRule(t, "insights:write:repo:acme/app:*"),
		mustParseOIDCRule(t, "gateway:use:repo:acme/app:*"),
		mustParseOIDCRule(t, "gateway:use:repo:acme/*"),
	})
	patterns := map[string]bool{}
	for _, sub := range []string{"repo:acme/app:ref:refs/heads/a", "repo:acme/app:ref:refs/heads/b"} {
		m, ok := auth.AuthenticateRule(t.Context(), "gateway", idp.sign(t, sub, nil))
		if !ok || m.Subject != sub || m.Role != "use" {
			t.Fatalf("match = %+v, %v", m, ok)
		}
		patterns[m.RulePattern] = true
	}
	if len(patterns) != 1 || !patterns["repo:acme/app:*"] {
		t.Errorf("two refs of one repository matched %v, want the one rule that let both in", patterns)
	}
	if m, ok := auth.AuthenticateRule(t.Context(), "gateway", idp.sign(t, "repo:evil/app:x", nil)); ok || m != (OIDCMatch{}) {
		t.Errorf("a workload no rule names = %+v, %v", m, ok)
	}
}
