package gateway

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/golang-jwt/jwt/v4"

	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
	"github.com/nitpick-oss/nitpick/internal/server"
)

type testGatewayIDP struct {
	key *rsa.PrivateKey
	srv *httptest.Server
}

func newTestGatewayIDP(t *testing.T) *testGatewayIDP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	idp := &testGatewayIDP{key: key}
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

func (p *testGatewayIDP) sign(t *testing.T, subject, audience string) string {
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

func mustGatewayOIDCRule(t *testing.T, raw string) server.OIDCRule {
	t.Helper()
	r, err := server.ParseOIDCRule(raw)
	if err != nil {
		t.Fatalf("ParseOIDCRule(%q): %v", raw, err)
	}
	return r
}

func TestGatewayOIDCAuthenticatesCallsTracksSpendAndIsolatesComponents(t *testing.T) {
	databasetest.Each(t, models(), func(st *databasetest.Sub) {
		t := st.T
		idp := newTestGatewayIDP(t)
		verifier := server.NewOIDCVerifier("https://issuer.test", "np.example.com", idp.srv.URL, nil)
		auth := server.NewOIDCAuthorizer(verifier, []server.OIDCRule{
			mustGatewayOIDCRule(t, "notary:authoritative:repo:acme/only-notary:*"),
			mustGatewayOIDCRule(t, "insights:write:repo:acme/only-insights:*"),
			mustGatewayOIDCRule(t, "gateway:use:repo:acme/app:*"),
		})

		r := newRig(t, st.DB)
		comp := NewComponent(r.store, r.acc).WithOIDC(auth)
		srv, err := server.New(server.Config{
			DB: r.db, Components: []server.Component{comp}, Rules: r.acc, Audit: r.acc,
		})
		if err != nil {
			t.Fatal(err)
		}
		ts := httptest.NewServer(srv)
		t.Cleanup(ts.Close)

		up := newUpstream(t, chatAnswer(100, 50, ""))
		price := &Card{Input: 1.0, Output: 2.0}
		p, err := r.store.CreateProvider(bg, NewProvider{Name: "local", Kind: KindCustom, BaseURL: up.URL + "/v1", APIKey: liveKey, AllowPrivate: true}, "root")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.store.CreateModel(bg, NewModel{ProviderID: p.ID, Alias: gatewayModel, UpstreamModel: "fake-model", Enabled: true, Price: price}, "root"); err != nil {
			t.Fatal(err)
		}

		goodTok := idp.sign(t, "repo:acme/app:pull_request", "np.example.com")
		notaryOnlyTok := idp.sign(t, "repo:acme/only-notary:pull_request", "np.example.com")
		insightsOnlyTok := idp.sign(t, "repo:acme/only-insights:pull_request", "np.example.com")
		wrongAudTok := idp.sign(t, "repo:acme/app:pull_request", "other-audience")

		call := func(method, path, token, body string) (int, string) {
			t.Helper()
			req, err := http.NewRequestWithContext(bg, method, ts.URL+path, strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			if token != "" {
				req.Header.Set("Authorization", "Bearer "+token)
			}
			if body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			raw, _ := io.ReadAll(resp.Body)
			return resp.StatusCode, string(raw)
		}

		// Cross-component isolation: notary and insights rules must never grant gateway access.
		for name, tok := range map[string]string{
			"notary rule only":   notaryOnlyTok,
			"insights rule only": insightsOnlyTok,
			"wrong audience":     wrongAudTok,
		} {
			if code, body := call("GET", "/v1/gateway/models", tok, ""); code != http.StatusUnauthorized {
				t.Errorf("%s GET /models = %d (%s), want 401", name, code, body)
			}
		}

		// Authorized OIDC caller lists models, checks standing, and runs chat completions.
		if code, body := call("GET", "/v1/gateway/models", goodTok, ""); code != http.StatusOK || !strings.Contains(body, gatewayModel) {
			t.Fatalf("GET /models = %d (%s)", code, body)
		}
		if code, body := call("GET", "/v1/gateway/standing", goodTok, ""); code != http.StatusOK || !strings.Contains(body, "oidc:repo:acme/app:pull_request") {
			t.Fatalf("GET /standing = %d (%s)", code, body)
		}

		chatBody := `{"model":"` + gatewayModel + `","messages":[{"role":"user","content":"hi"}],"max_tokens":10}`
		if code, body := call("POST", "/v1/gateway/chat/completions", goodTok, chatBody); code != http.StatusOK {
			t.Fatalf("POST /chat/completions = %d (%s)", code, body)
		}
		if up.count() != 1 {
			t.Fatalf("upstream hits = %d, want 1", up.count())
		}

		// Default budget caps must apply to OIDC callers just like static tokens.
		if _, err := r.store.SetBudget(bg, ScopeDefault, "", WindowDay, 1, "root"); err != nil {
			t.Fatal(err)
		}
		if code, body := call("POST", "/v1/gateway/chat/completions", goodTok, chatBody); code != StatusOverBudget {
			t.Fatalf("over-budget OIDC call = %d (%s), want %d", code, body, StatusOverBudget)
		}
	})
}

func TestGatewayOIDCSubjectClampsLongClaimsWithoutCollisions(t *testing.T) {
	short := "repo:acme/app:pull_request"
	if got := oidcSubject(short); got != "oidc:"+short {
		t.Fatalf("short subject = %q, want %q", got, "oidc:"+short)
	}

	prefix := "repo:acme/app:ref:refs/heads/" + strings.Repeat("a", 210)
	longA := prefix + "-one"
	longB := prefix + "-two"
	gotA := oidcSubject(longA)
	gotB := oidcSubject(longB)
	if len(gotA) > maxGatewaySubjectLen || len(gotB) > maxGatewaySubjectLen {
		t.Fatalf("clamped lengths %d, %d exceed %d", len(gotA), len(gotB), maxGatewaySubjectLen)
	}
	if gotA == gotB {
		t.Fatalf("distinct long subjects collided: %q", gotA)
	}
	if !utf8.ValidString(gotA) || !utf8.ValidString(gotB) {
		t.Fatal("clamped subject produced invalid UTF-8")
	}

	// Verify multi-byte UTF-8 boundary is never split.
	utf8Sub := "repo:acme/app:ref:refs/heads/" + strings.Repeat("é", 120)
	gotUTF8 := oidcSubject(utf8Sub)
	if len(gotUTF8) > maxGatewaySubjectLen || !utf8.ValidString(gotUTF8) {
		t.Fatalf("clamped UTF-8 subject len=%d valid=%v", len(gotUTF8), utf8.ValidString(gotUTF8))
	}
}
