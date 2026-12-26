package upgrade

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestUpgradeRefusesHTTPDowngradeRedirect(t *testing.T) {
	var requests atomic.Int32
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte("unused  nitpick_v2.0.0_linux_amd64\n"))
	}))
	defer plain.Close()

	secure := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+r.URL.Path, http.StatusFound)
	}))
	defer secure.Close()

	_, err := Run(t.Context(), Config{Current: "v1.0.0", Check: true, GOOS: "linux", GOARCH: "amd64", LatestBase: secure.URL, Client: secure.Client()})
	if err == nil || !strings.Contains(err.Error(), "refusing release redirect to a non-HTTPS URL") {
		t.Fatalf("expected transport policy to refuse the redirect, got %v", err)
	}
	if n := requests.Load(); n != 0 {
		t.Fatalf("plain HTTP destination received %d requests", n)
	}
}
