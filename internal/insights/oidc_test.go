package insights

import (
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
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nitpick-oss/nitpick/internal/learnings"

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

func TestAWorkflowTokenCannotWriteAnotherRepositorysInsights(t *testing.T) {
	idp := newTestInsightsIDP(t)
	verifier := server.NewOIDCVerifier("https://issuer.test", "insights.test", idp.srv.URL, nil)
	auth := server.NewOIDCAuthorizer(verifier, []server.OIDCRule{mustInsightsOIDCRule(t, "insights:write:repo:acme/api:*")})
	store, db := openServerStore(t)
	c := NewComponent(store, nil, nil).WithOIDC(auth)
	c.now = func() time.Time { return t0 }
	h, err := server.New(server.Config{DB: db, Components: []server.Component{c}})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	tok := idp.sign(t, "repo:acme/api:pull_request", "insights.test")
	for _, tc := range []struct{ path, body string }{
		{"/v1/reviews", strings.Replace(goodSubmission, "acme/api", "acme/other", 1)},
		{"/v1/insights/inventory", `{"repo":"acme/other","packages":[]}`},
		{"/v1/insights/policies", `{"repo":"acme/other"}`},
		{"/v1/insights/relationships", `{"source_repo":"acme/other","edges":[]}`},
		{"/v1/insights/auto-learnings", `{"repo":"acme/other","entries":[]}`},
	} {
		if code, body := do(t, http.MethodPost, ts.URL+tc.path, tok, tc.body); code != http.StatusForbidden {
			t.Errorf("%s: got %d (%s), want 403", tc.path, code, body)
		}
	}
	rows, err := store.UpsertAutoLearnings(t.Context(), "acme/other", []learnings.AutoEntry{{Kind: learnings.AutoKindConvention, Class: "conventions"}}, 0, 0, t0)
	if err != nil || len(rows) != 1 {
		t.Fatalf("seed other repo: %+v, %v", rows, err)
	}
	if code, body := do(t, http.MethodPost, ts.URL+"/v1/insights/auto-learnings/"+rows[0].ID+"/revoke", tok, `{}`); code != http.StatusNotFound {
		t.Errorf("another repo's learning: got %d (%s), want 404", code, body)
	}
	cs := connect(t, ts, tok)
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "submit_review", Arguments: map[string]any{"repo": "acme/other", "report": map[string]any{"result": "ok", "complete": true, "findings": []Finding{}}}})
	if err != nil || !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "cannot write insights") {
		t.Fatalf("MCP scope check: %+v, %v", res, err)
	}
	if code, body := do(t, http.MethodPost, ts.URL+"/v1/reviews", tok, goodSubmission); code != http.StatusCreated {
		t.Errorf("own repo: got %d (%s), want 201", code, body)
	}
}
