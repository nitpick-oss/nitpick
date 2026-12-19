package insights

import (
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

	"github.com/nitpick-oss/nitpick/internal/server"
)

type testInsightsIDP struct {
	key *rsa.PrivateKey
	srv *httptest.Server
}

func newTestInsightsIDP(t *testing.T) *testInsightsIDP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	idp := &testInsightsIDP{key: key}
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

func (p *testInsightsIDP) sign(t *testing.T, subject, audience string) string {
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

func mustInsightsOIDCRule(t *testing.T, raw string) server.OIDCRule {
	t.Helper()
	r, err := server.ParseOIDCRule(raw)
	if err != nil {
		t.Fatalf("ParseOIDCRule(%q): %v", raw, err)
	}
	return r
}

func TestInsightsOIDCEnforcesWriteReadAndComponentIsolation(t *testing.T) {
	idp := newTestInsightsIDP(t)
	verifier := server.NewOIDCVerifier("https://issuer.test", "np.example.com", idp.srv.URL, nil)
	auth := server.NewOIDCAuthorizer(verifier, []server.OIDCRule{
		mustInsightsOIDCRule(t, "notary:authoritative:repo:acme/only-notary:*"),
		mustInsightsOIDCRule(t, "gateway:use:repo:acme/only-gateway:*"),
		mustInsightsOIDCRule(t, "insights:write:repo:acme/api:*"),
		mustInsightsOIDCRule(t, "insights:read:repo:acme/reader:*"),
	})

	store, db := openServerStore(t)
	c := NewComponent(store, nil, nil).WithOIDC(auth)
	c.now = func() time.Time { return t0 }
	h, err := server.New(server.Config{DB: db, Components: []server.Component{c}})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)

	writerTok := idp.sign(t, "repo:acme/api:pull_request", "np.example.com")
	readerTok := idp.sign(t, "repo:acme/reader:pull_request", "np.example.com")
	notaryOnlyTok := idp.sign(t, "repo:acme/only-notary:pull_request", "np.example.com")
	gatewayOnlyTok := idp.sign(t, "repo:acme/only-gateway:pull_request", "np.example.com")
	wrongAudTok := idp.sign(t, "repo:acme/api:pull_request", "other-audience")

	if got, body := do(t, "POST", ts.URL+"/v1/reviews", writerTok, goodSubmission); got != http.StatusCreated {
		t.Fatalf("insights:write POST = %d (%s), want 201", got, body)
	}
	if got, body := do(t, "GET", ts.URL+"/v1/reviews", writerTok, ""); got != http.StatusOK {
		t.Fatalf("insights:write GET = %d (%s), want 200", got, body)
	}
	if got, body := do(t, "GET", ts.URL+"/v1/reviews", readerTok, ""); got != http.StatusOK {
		t.Fatalf("insights:read GET = %d (%s), want 200", got, body)
	}
	if got, body := do(t, "POST", ts.URL+"/v1/reviews", readerTok, goodSubmission); got != http.StatusForbidden {
		t.Fatalf("insights:read POST = %d (%s), want 403", got, body)
	}
	// Cross-component isolation: notary and gateway rules must never admit to insights.
	for name, tok := range map[string]string{
		"notary rule only":  notaryOnlyTok,
		"gateway rule only": gatewayOnlyTok,
		"wrong audience":    wrongAudTok,
	} {
		if got, body := do(t, "POST", ts.URL+"/v1/reviews", tok, goodSubmission); got != http.StatusUnauthorized {
			t.Errorf("%s POST = %d (%s), want 401", name, got, body)
		}
		if got, body := do(t, "GET", ts.URL+"/v1/reviews", tok, ""); got != http.StatusUnauthorized {
			t.Errorf("%s GET = %d (%s), want 401", name, got, body)
		}
	}
}
