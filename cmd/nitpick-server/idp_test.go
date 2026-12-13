package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// idpFiles writes a signing key and returns its path and a client secret's hash.
func idpFiles(t *testing.T) (keyPath, secretHash string) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalECPrivateKey(k)
	keyPath = writeFile(t, t.TempDir(), "idp.pem", string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})), 0o600)
	sum := sha256.Sum256([]byte("a-client-secret"))
	return keyPath, hex.EncodeToString(sum[:])
}

func idpBlock(key, hash string, extra string) string {
	return "idp:\n  issuer: https://np.example.com\n  key_files: [" + key + "]\n" + extra +
		"  clients:\n    - id: investigation\n      secret_hash: " + hash + "\n      redirect_uris: [https://np.example.com/investigation/cb]\n      role: insights\n"
}

const idpRoles = "roles:\n  - {role: insights, provider: password, user: alice}\n"

func TestTheIdPStartsAndPublishesItsDiscoveryAndKeys(t *testing.T) {
	key, hash := idpFiles(t)
	o := deviceConfig(t, "components: [insights, idp]\n"+deviceAuth+idpRoles+idpBlock(key, hash, "  email_domain: example.com\n"))
	handler, closeStore, err := build(context.Background(), o, quiet)
	if err != nil {
		t.Fatalf("a valid idp configuration was refused: %v", err)
	}
	defer closeStore()
	for path, want := range map[string]string{
		"/.well-known/openid-configuration": `"issuer":"https://np.example.com"`,
		"/oauth/jwks":                       `"kty":"EC"`,
		"/healthz":                          "idp",
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("GET %s = %d %s, want it to hold %s", path, rec.Code, rec.Body.String(), want)
		}
	}
	// The authorize route sends a visitor with no session to sign in, and the page it
	// names is one the login accepts as a return address.
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet,
		"/ui/oauth/authorize?response_type=code&client_id=investigation&redirect_uri=https%3A%2F%2Fnp.example.com%2Finvestigation%2Fcb&scope=openid&code_challenge=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa&code_challenge_method=S256", nil))
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || !strings.HasPrefix(loc, "/auth/login?next=%2Fui%2Foauth%2Fauthorize") {
		t.Errorf("authorize with no session = %d to %q", rec.Code, loc)
	}
}

func TestAnIdPThatCouldNotSignAnyoneInIsRefusedAtStartAndNamesWhy(t *testing.T) {
	key, hash := idpFiles(t)
	bad := writeFile(t, t.TempDir(), "bad.pem", "not a key", 0o600)
	for name, tc := range map[string]struct{ config, want string }{
		"no sign-in at all":      {"components: [insights, idp]\n" + idpBlock(key, hash, ""), "sign-in"},
		"a role no rule grants":  {"components: [insights, idp]\n" + deviceAuth + "roles:\n  - {role: admin, provider: password, user: alice}\n" + idpBlock(key, hash, ""), "no role rule grants"},
		"a deny is not a grant":  {"components: [insights, idp]\n" + deviceAuth + "roles:\n  - {role: insights, provider: password, user: alice, deny: true}\n" + idpBlock(key, hash, ""), "no role rule grants"},
		"an unreadable key":      {"components: [insights, idp]\n" + deviceAuth + idpRoles + idpBlock(bad, hash, ""), "signing key"},
		"a hash that is no hash": {"components: [insights, idp]\n" + deviceAuth + idpRoles + idpBlock(key, "plaintext-secret", ""), "secret_hash"},
	} {
		t.Run(name, func(t *testing.T) {
			_, closeStore, err := build(context.Background(), deviceConfig(t, tc.config), quiet)
			if err == nil {
				closeStore()
				t.Fatal("an idp nobody could sign in to was started")
			}
			if !strings.Contains(err.Error(), "idp") || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to name idp and %q", err, tc.want)
			}
		})
	}
}

func TestIdPSettingsForAComponentThatIsOffOrIncompleteAreErrors(t *testing.T) {
	key, hash := idpFiles(t)
	for name, body := range map[string]string{
		"settings with the component off": "components: [insights]\n" + idpBlock(key, hash, ""),
		"on with no clients":              "components: [insights, idp]\nidp:\n  issuer: https://np.example.com\n  key_files: [" + key + "]\n",
		"on with no issuer":               "components: [insights, idp]\nidp:\n  key_files: [" + key + "]\n  clients:\n    - {id: a, secret_hash: " + hash + ", redirect_uris: [https://a.example.com/cb], role: insights}\n",
		"on with no key":                  "components: [insights, idp]\nidp:\n  issuer: https://np.example.com\n  clients:\n    - {id: a, secret_hash: " + hash + ", redirect_uris: [https://a.example.com/cb], role: insights}\n",
		"an unknown key":                  "components: [insights, idp]\n" + idpBlock(key, hash, "  scopes: [openid]\n"),
	} {
		path := writeFile(t, t.TempDir(), "server.yaml", body, 0o600)
		if _, err := loadConfig(path); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	path := writeFile(t, t.TempDir(), "server.yaml", "components: [insights, idp]\n"+idpBlock(key, hash, ""), 0o600)
	if cfg, err := loadConfig(path); err != nil || len(cfg.IDP.Clients) != 1 {
		t.Errorf("a valid idp block: %+v %v", cfg, err)
	}
}

func TestAClientsNameAndLaunchURLAreReadFromTheFileAndCheckedAtStart(t *testing.T) {
	key, hash := idpFiles(t)
	withLink := func(url string) string {
		return "components: [insights, idp]\n" + deviceAuth + idpRoles + idpBlock(key, hash, "") +
			"      name: Investigation\n      launch_url: " + url + "\n"
	}
	_, closeStore, err := build(context.Background(), deviceConfig(t, withLink("https://np.example.com/investigation/start")), quiet)
	if err != nil {
		t.Fatalf("a client with a name and a launch_url on its own host was refused: %v", err)
	}
	closeStore()
	if _, _, err := build(context.Background(), deviceConfig(t, withLink("https://elsewhere.example.net/start")), quiet); err == nil || !strings.Contains(err.Error(), "launch_url") {
		t.Errorf("a launch_url on another host was accepted or unnamed: %v", err)
	}
}
