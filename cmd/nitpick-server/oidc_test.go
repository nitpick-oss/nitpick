package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v4"

	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
	"github.com/nitpick-oss/nitpick/internal/notary"
	"github.com/nitpick-oss/nitpick/internal/server"
)

type testServerIDP struct {
	key *rsa.PrivateKey
	srv *httptest.Server
}

func newTestServerIDP(t *testing.T) *testServerIDP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	idp := &testServerIDP{key: key}
	idp.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "kid": "k1",
			"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		}}})
	}))
	t.Cleanup(idp.srv.Close)
	return idp
}

func (p *testServerIDP) sign(t *testing.T, subject, audience string) string {
	t.Helper()
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, &jwt.RegisteredClaims{
		Issuer:    "https://issuer.test",
		Subject:   subject,
		Audience:  jwt.ClaimStrings{audience},
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(5 * time.Minute)),
	})
	tok.Header["kid"] = "k1"
	signed, err := tok.SignedString(p.key)
	if err != nil {
		t.Fatal(err)
	}
	return signed
}

func TestServerOIDCFromConfigFileAuthorizesNotaryInsightsAndGateway(t *testing.T) {
	idp := newTestServerIDP(t)
	keys := t.TempDir()
	master, _ := newKeyFile(t, keys, "master")

	yamlCfg := "components: [notary, insights, access, gateway]\n" +
		gatewayAuth +
		"gateway:\n  master_key_file: " + master + "\n" +
		"oidc:\n" +
		"  audience: np.example.com\n" +
		"  issuer: https://issuer.test\n" +
		"  jwks_url: " + idp.srv.URL + "\n" +
		"  allow:\n" +
		"    - notary:provisional:repo:acme/app:*\n" +
		"    - insights:write:repo:acme/app:*\n" +
		"    - gateway:use:repo:acme/app:*\n"

	o := gatewayOptions(t, yamlCfg)
	handler, closeStore, err := build(context.Background(), o, quiet)
	if err != nil {
		t.Fatalf("build server with file oidc: %v", err)
	}
	defer closeStore()

	goodTok := idp.sign(t, "repo:acme/app:pull_request", "np.example.com")
	otherTok := idp.sign(t, "repo:acme/other:pull_request", "np.example.com")

	check := func(method, path, tok, body string) int {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}

	// Notary accepts the authorized repo (404 = authenticated, record absent) and refuses another repo (401).
	if code := check(http.MethodGet, "/v1/records/"+strings.Repeat("a", 64), goodTok, ""); code != http.StatusNotFound {
		t.Errorf("notary authorized GET = %d, want 404", code)
	}
	if code := check(http.MethodGet, "/v1/records/"+strings.Repeat("a", 64), otherTok, ""); code != http.StatusUnauthorized {
		t.Errorf("notary unauthorized GET = %d, want 401", code)
	}

	// Insights accepts the authorized repo and refuses another repo.
	if code := check(http.MethodGet, "/v1/reviews", goodTok, ""); code != http.StatusOK {
		t.Errorf("insights authorized GET = %d, want 200", code)
	}
	if code := check(http.MethodGet, "/v1/reviews", otherTok, ""); code != http.StatusUnauthorized {
		t.Errorf("insights unauthorized GET = %d, want 401", code)
	}

	// Gateway accepts the authorized repo and refuses another repo.
	if code := check(http.MethodGet, "/v1/gateway/models", goodTok, ""); code != http.StatusOK {
		t.Errorf("gateway authorized GET /models = %d, want 200", code)
	}
	if code := check(http.MethodGet, "/v1/gateway/models", otherTok, ""); code != http.StatusUnauthorized {
		t.Errorf("gateway unauthorized GET /models = %d, want 401", code)
	}
}

func TestServerOIDCFromFlagsAllowsInsightsWithoutStaticTokens(t *testing.T) {
	idp := newTestServerIDP(t)
	o := &options{
		addr:         "x",
		databaseURL:  databasetest.URL(t),
		oidcAudience: "np.example.com",
		oidcIssuer:   "https://issuer.test",
		oidcJWKS:     idp.srv.URL,
		config:       writeFile(t, t.TempDir(), "server.yaml", "components: [insights]\n", 0o600),
	}
	if err := o.rules.Set("insights:write:repo:acme/app:*"); err != nil {
		t.Fatal(err)
	}
	handler, closeStore, err := build(context.Background(), o, quiet)
	if err != nil {
		t.Fatalf("build insights-only server with OIDC: %v", err)
	}
	defer closeStore()

	req := httptest.NewRequest(http.MethodGet, "/v1/reviews", nil)
	req.Header.Set("Authorization", "Bearer "+idp.sign(t, "repo:acme/app:pull_request", "np.example.com"))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("insights GET with OIDC = %d, want 200", rec.Code)
	}
}

func TestServerOIDCRefusesContradictoryAndDisabledComponentConfig(t *testing.T) {
	rule, err := server.ParseOIDCRule("gateway:use:repo:acme/app:*")
	if err != nil {
		t.Fatal(err)
	}
	insightsRule, err := server.ParseOIDCRule("insights:write:repo:acme/app:*")
	if err != nil {
		t.Fatal(err)
	}

	cases := map[string]struct {
		yaml   string
		mutate func(*options)
		want   string
	}{
		"file rule for disabled gateway": {
			yaml: "components: [notary]\noidc:\n  audience: np\n  allow:\n    - gateway:use:repo:acme/app:*\n",
			want: `component "gateway" is not in components`,
		},
		"file audience without allow": {
			yaml: "components: [notary]\noidc:\n  audience: np\n",
			want: "audience and allow go together",
		},
		"file empty oidc section": {
			yaml: "components: [notary]\noidc: {}\n",
			want: "audience and at least one allow rule are required",
		},
		"cli rule for disabled gateway": {
			yaml: "components: [notary]\n",
			mutate: func(o *options) {
				o.oidcAudience = "np"
				o.rules = oidcRules{rule}
			},
			want: `component "gateway" is not in components`,
		},
		"both file and cli oidc configured": {
			yaml: "components: [notary]\noidc:\n  audience: np\n  allow:\n    - notary:read:repo:acme/app:*\n",
			mutate: func(o *options) {
				o.oidcAudience = "np"
				o.rules = oidcRules{insightsRule}
			},
			want: "both the configuration file and command-line flags",
		},
		"file oidc and explicit cli oidc-issuer conflict": {
			yaml: "components: [notary]\noidc:\n  audience: np\n  allow:\n    - notary:read:repo:acme/app:*\n",
			mutate: func(o *options) {
				o.oidcIssuer = "https://other.issuer.test"
			},
			want: "both the configuration file and command-line flags",
		},
		"notary enabled with only insights oidc and no tokens": {
			yaml: "components: [notary, insights]\n",
			mutate: func(o *options) {
				o.oidcAudience = "np"
				o.rules = oidcRules{insightsRule}
			},
			want: "give at least one -token",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			o := &options{
				addr:        "x",
				databaseURL: databasetest.URL(t),
				oidcIssuer:  notary.GitHubIssuer,
				config:      writeFile(t, t.TempDir(), "server.yaml", tc.yaml, 0o600),
			}
			if tc.mutate != nil {
				tc.mutate(o)
			}
			_, closeStore, err := build(context.Background(), o, quiet)
			if closeStore != nil {
				closeStore()
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want one containing %q", err, tc.want)
			}
		})
	}
}
