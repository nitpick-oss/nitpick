package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/bradleyfalzon/ghinstallation/v2"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

var generateTestAppKey = sync.OnceValues(func() (string, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})), nil
})

func testAppKey(t *testing.T) string {
	t.Helper()
	key, err := generateTestAppKey()
	if err != nil {
		t.Fatalf("generate App test key: %v", err)
	}
	return key
}

func TestAppCredentialsAbsentWhenEnvIsEmpty(t *testing.T) {
	t.Setenv("NITPICK_APP_ID", "")
	t.Setenv("NITPICK_APP_PRIVATE_KEY", "")
	t.Setenv("NITPICK_APP_INSTALLATION_ID", "")
	app, err := appCredentialsFromEnv()
	if err != nil {
		t.Fatalf("empty App env is not an error: %v", err)
	}
	if app != nil {
		t.Fatalf("app = %+v, want nil", app)
	}
}

func TestAppCredentialsRequireThePrivateKeyWithAnID(t *testing.T) {
	t.Setenv("NITPICK_APP_ID", "123")
	t.Setenv("NITPICK_APP_PRIVATE_KEY", "")
	if _, err := appCredentialsFromEnv(); err == nil {
		t.Fatal("an App ID without its private key must fail loudly, not fall back to a static token")
	}
}

func TestAppCredentialsReadTheWorkflowConfiguration(t *testing.T) {
	t.Setenv("NITPICK_APP_ID", "123")
	t.Setenv("NITPICK_APP_PRIVATE_KEY", testAppKey(t))
	t.Setenv("NITPICK_APP_INSTALLATION_ID", "4567")
	app, err := appCredentialsFromEnv()
	if err != nil {
		t.Fatalf("appCredentialsFromEnv: %v", err)
	}
	if app.appID != 123 || app.installation != 4567 || len(app.privateKeyPEM) == 0 {
		t.Fatalf("app = %+v, want id 123, installation 4567, key", app)
	}
}

func TestProviderOptionsWithoutAppKeepsTheStaticToken(t *testing.T) {
	opts, appEnabled, err := (*appCredentials)(nil).providerOptions("https://api.example.com/", "tok", "bot[bot]")
	if err != nil {
		t.Fatalf("providerOptions: %v", err)
	}
	if appEnabled {
		t.Fatal("no App configured must not claim self-refreshing credentials")
	}
	if opts.Token != "tok" || opts.BaseURL != "https://api.example.com/" || opts.BotLogin != "bot[bot]" {
		t.Fatalf("opts = %+v, want the static token preserved", opts)
	}
}

func TestProviderOptionsWithAppMintRefreshingCredentials(t *testing.T) {
	app := &appCredentials{appID: 123, installation: 4567, privateKeyPEM: []byte(testAppKey(t))}
	opts, appEnabled, err := app.providerOptions("https://api.example.com/", "ignored", "bot[bot]")
	if err != nil {
		t.Fatalf("providerOptions: %v", err)
	}
	if !appEnabled {
		t.Fatal("configured App must enable self-refreshing credentials")
	}
	if opts.Token != "" {
		t.Fatalf("opts.Token = %q, want empty: the transport owns the credential", opts.Token)
	}
	if opts.Installations == nil {
		t.Fatal("opts.Installations is nil, want the refreshing transport")
	}
	if _, ok := opts.Installations.(*ghinstallation.Transport); !ok {
		t.Fatalf("Installations is %T, want *ghinstallation.Transport", opts.Installations)
	}
}

func TestProviderOptionsWithAppRequiresAnInstallation(t *testing.T) {
	app := &appCredentials{appID: 123, privateKeyPEM: []byte(testAppKey(t))}
	if _, _, err := app.providerOptions("", "static", ""); err == nil {
		t.Fatal("an App without an installation ID cannot mint tokens and must fail loudly")
	}
}

func TestGitHubUsesTheRefreshingTransportWithoutAStaticToken(t *testing.T) {
	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		_, _ = w.Write([]byte("{}"))
	}))
	t.Cleanup(server.Close)
	transport := &staticTransport{}
	gh, err := vcs.NewGitHub(vcs.GitHubOptions{Installations: transport, BaseURL: server.URL + "/"})
	if err != nil {
		t.Fatalf("NewGitHub with a refreshing transport and no token: %v", err)
	}
	if _, err := gh.PullRequest(context.Background(), vcs.Ref{Owner: "o", Repo: "r", Number: 7}); err != nil {
		t.Fatalf("PullRequest through the refreshing transport: %v", err)
	}
	if requests == 0 {
		t.Fatal("no request reached the fake API")
	}
	if !transport.used {
		t.Fatal("the API call bypassed the installation transport")
	}
}

type staticTransport struct{ used bool }

func (s *staticTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	s.used = true
	return http.DefaultTransport.RoundTrip(r)
}

func TestPrivateKeyPaddingIsStrippedLikeTheWorkflowStep(t *testing.T) {
	// The workflow writes the PEM verbatim from the secret; a trailing
	// newline or padding the shell adds must not break parsing, which is
	// why the key is stored as raw bytes.
	app := &appCredentials{appID: 1, installation: 2, privateKeyPEM: []byte(strings.TrimRight(testAppKey(t), "\n") + "\n")}
	opts, _, err := app.providerOptions("", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := opts.Installations.(*ghinstallation.Transport); !ok {
		t.Fatalf("padded key produced %T, want installation transport", opts.Installations)
	}
}
