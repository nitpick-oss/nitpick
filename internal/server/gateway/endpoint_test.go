package gateway

import (
	"net"
	"strings"
	"testing"
)

func TestABaseURLIsKeptInOneFormAndRefusedWhenItCouldReachAPrivateHost(t *testing.T) {
	ok := map[string]string{
		"https://api.openai.com/v1":       "https://api.openai.com/v1",
		"  HTTPS://API.Example.com/V1/  ": "https://api.example.com/V1",
		"https://example.com:8443/x//":    "https://example.com:8443/x",
		"https://8.8.8.8/v1":              "https://8.8.8.8/v1",
	}
	for in, want := range ok {
		if got, err := ValidateBaseURL(in, false); err != nil || got != want {
			t.Errorf("ValidateBaseURL(%q) = %q, %v, want %q", in, got, err, want)
		}
	}
	bad := map[string]string{
		"plain http":            "http://api.example.com/v1",
		"no scheme":             "api.example.com/v1",
		"ftp":                   "ftp://api.example.com",
		"no host":               "https://",
		"a user name":           "https://user@api.example.com",
		"a password":            "https://user:pw@api.example.com",
		"a query":               "https://api.example.com/v1?key=abc",
		"a fragment":            "https://api.example.com/v1#x",
		"a space":               "https://api.example.com/v 1",
		"localhost":             "https://localhost/v1",
		"a localhost subdomain": "https://app.localhost/v1",
		"an internal domain":    "https://models.internal/v1",
		"a .local name":         "https://box.local/v1",
		"a service name":        "https://ollama.llm.svc/v1",
		"a cluster name":        "https://ollama.llm.svc.cluster.local/v1",
		"loopback":              "https://127.0.0.1/v1",
		"loopback v6":           "https://[::1]/v1",
		"private 10":            "https://10.0.0.5/v1",
		"private 192":           "https://192.168.1.10/v1",
		"private 172":           "https://172.16.0.1/v1",
		"the metadata address":  "https://169.254.169.254/latest",
		"shared address space":  "https://100.64.0.1/v1",
		"unspecified":           "https://0.0.0.0/v1",
		"unique local v6":       "https://[fd00::1]/v1",
		"mapped private":        "https://[::ffff:10.0.0.1]/v1",
		"empty":                 "",
	}
	for name, in := range bad {
		if got, err := ValidateBaseURL(in, false); err == nil {
			t.Errorf("%s: %q was accepted as %q", name, in, got)
		}
	}
}

func TestAPrivateProviderMayBePlainHttpOnAPrivateHostAndStillNeedsASchemeAndHost(t *testing.T) {
	for _, in := range []string{"http://localhost:11434/v1", "http://10.0.0.5:8000/v1", "http://ollama.llm.svc:11434/v1/", "https://models.internal/v1"} {
		if _, err := ValidateBaseURL(in, true); err != nil {
			t.Errorf("a private provider's %q was refused: %v", in, err)
		}
	}
	for _, in := range []string{"", "http://", "ftp://x", "http://u:p@h/", "http://h/?k=v", "localhost:11434/v1"} {
		if got, err := ValidateBaseURL(in, true); err == nil {
			t.Errorf("a private provider's %q was accepted as %q", in, got)
		}
	}
}

func TestEveryAddressAPublicProviderNeverHasIsPrivate(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "127.255.255.255", "::1", "10.1.2.3", "172.16.0.1", "172.31.255.255", "192.168.0.1",
		"169.254.169.254", "169.254.0.1", "fe80::1", "fd00:ec2::254", "100.64.0.1", "100.127.255.255", "0.0.0.0", "0.1.2.3", "::",
		"224.0.0.1", "ff02::1", "::ffff:127.0.0.1", "::ffff:10.0.0.1"} {
		if ip := net.ParseIP(s); ip == nil || !PrivateIP(ip) {
			t.Errorf("%s was not reported private", s)
		}
	}
	for _, s := range []string{"8.8.8.8", "1.1.1.1", "104.18.0.1", "172.32.0.1", "172.15.255.255", "100.63.255.255", "100.128.0.1", "2606:4700::1111", "::ffff:8.8.8.8"} {
		if ip := net.ParseIP(s); ip == nil || PrivateIP(ip) {
			t.Errorf("%s was reported private", s)
		}
	}
	if !PrivateIP(nil) || !PrivateIP(net.IP{1, 2, 3}) {
		t.Error("an address that cannot be read was not treated as private")
	}
}

func TestEverySuggestedBaseURLIsOneTheCheckAccepts(t *testing.T) {
	seen := 0
	for _, k := range Kinds() {
		url := SuggestedBaseURL(k)
		if k == KindCustom {
			if url != "" {
				t.Errorf("custom has a suggestion %q", url)
			}
			continue
		}
		seen++
		if _, err := ValidateBaseURL(url, k == KindOllama); err != nil {
			t.Errorf("the suggestion for %s, %q, is refused: %v", k, url, err)
		}
		if k != KindOllama && !strings.HasPrefix(url, "https://") {
			t.Errorf("the suggestion for %s is not https: %s", k, url)
		}
	}
	if seen < 10 {
		t.Fatalf("only %d suggestions were checked", seen)
	}
}

func TestOnlyTheKindsTheGatewayKnowsAreValid(t *testing.T) {
	for _, k := range Kinds() {
		if !ValidKind(k) {
			t.Errorf("%s is listed and not valid", k)
		}
	}
	for _, k := range []Kind{"", "anthropic", "gemini", "OPENAI", "openai ", "azure"} {
		if ValidKind(k) {
			t.Errorf("%q was accepted as a kind", k)
		}
	}
}
