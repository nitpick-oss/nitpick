package gateway

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"

	"github.com/nitpick-oss/nitpick/internal/server/gateway/privateip"
)

// Kind names what a provider speaks and prices like. The gateway talks to every kind
// through an OpenAI-compatible endpoint, so a kind is not a different protocol: it picks
// the SDK's price catalog entry and the quirks of the upstream (OpenRouter reports the
// cost it billed, for one).
type Kind string

// The kinds an administrator may register. "custom" is any other OpenAI-compatible
// endpoint, and has no entry in the SDK's catalog, so its models need a price.
const (
	KindOpenAI     Kind = "openai"
	KindOpenRouter Kind = "openrouter"
	KindDeepSeek   Kind = "deepseek"
	KindGroq       Kind = "groq"
	KindTogether   Kind = "togetherai"
	KindFireworks  Kind = "fireworks"
	KindMistral    Kind = "mistral"
	KindCerebras   Kind = "cerebras"
	KindPerplexity Kind = "perplexity"
	KindZAI        Kind = "zai"
	KindOllama     Kind = "ollama"
	KindCustom     Kind = "custom"
)

// suggested are the base URLs the hub offers to fill in. They are suggestions and never a
// default: a request that names no base URL is refused, because a wrong guess would send an
// administrator's key to a host they did not choose. Each was read from the SDK's own source,
// or from nitpick's OpenRouter provider, and not from memory.
var suggested = map[Kind]string{
	KindOpenAI:     "https://api.openai.com/v1",
	KindOpenRouter: "https://openrouter.ai/api/v1",
	KindDeepSeek:   "https://api.deepseek.com/v1",
	KindGroq:       "https://api.groq.com/openai/v1",
	KindTogether:   "https://api.together.xyz/v1",
	KindFireworks:  "https://api.fireworks.ai/inference/v1",
	KindMistral:    "https://api.mistral.ai/v1",
	KindCerebras:   "https://api.cerebras.ai/v1",
	KindPerplexity: "https://api.perplexity.ai",
	KindZAI:        "https://api.z.ai/api/paas/v4",
	KindOllama:     "http://localhost:11434/v1",
}

// Kinds lists the kinds in the order the hub shows them.
func Kinds() []Kind {
	return []Kind{KindOpenAI, KindOpenRouter, KindDeepSeek, KindGroq, KindTogether, KindFireworks,
		KindMistral, KindCerebras, KindPerplexity, KindZAI, KindOllama, KindCustom}
}

// ValidKind reports whether k is one the gateway knows.
func ValidKind(k Kind) bool {
	for _, v := range Kinds() {
		if v == k {
			return true
		}
	}
	return false
}

// SuggestedBaseURL is the URL the hub pre-fills for a kind, or "" for custom.
func SuggestedBaseURL(k Kind) string { return suggested[k] }

// internalSuffixes are names that resolve inside a network and not on the internet.
var internalSuffixes = []string{".localhost", ".local", ".internal", ".lan", ".home.arpa", ".svc", ".cluster.local"}

// PrivateIP reports whether an address is one a public provider never has. The dial-time
// check uses it as well as the registration check, because a host name can resolve to a
// private address after it was accepted.
func PrivateIP(ip net.IP) bool { return privateip.Is(ip) }

var errBaseURL = errors.New("the base URL must be an https address such as https://api.example.com/v1")

// ValidateBaseURL checks a provider's base URL and returns it in the form it is stored:
// lower-case scheme and host, no trailing slash. A provider marked private may be plain http
// and may sit on a private address, which is how an in-cluster model server is reached.
// Any other provider must be https and must not name a private address, a local name, or an
// internal domain. The check is by name and literal address; resolving a name to a private
// address is stopped where the connection is made.
func ValidateBaseURL(raw string, allowPrivate bool) (string, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" || strings.ContainsAny(raw, " \t\r\n") {
		return "", errBaseURL
	}
	switch {
	case u.User != nil:
		return "", errors.New("the base URL must not carry a user name or password; the key is kept separately")
	case u.RawQuery != "" || u.Fragment != "":
		return "", errors.New("the base URL must not have a query or a fragment")
	case u.Scheme != "https" && u.Scheme != "http":
		return "", errBaseURL
	}
	host := strings.ToLower(u.Hostname())
	if !allowPrivate {
		if u.Scheme != "https" {
			return "", errors.New("a provider that is not marked private must use https")
		}
		if host == "localhost" {
			return "", fmt.Errorf("%s is this machine: mark the provider private to use it", host)
		}
		for _, suf := range internalSuffixes {
			if strings.HasSuffix(host, suf) {
				return "", fmt.Errorf("%s is an internal name: mark the provider private to use it", host)
			}
		}
		if ip := net.ParseIP(host); ip != nil && PrivateIP(ip) {
			return "", fmt.Errorf("%s is a private address: mark the provider private to use it", host)
		}
	}
	u.Scheme, u.Host = strings.ToLower(u.Scheme), strings.ToLower(u.Host)
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	return u.String(), nil
}

// sameOrigin reports whether two stored base URLs reach the same server: scheme, host and
// port, with the port a scheme implies counted as written.
func sameOrigin(a, b string) bool {
	ua, erra := url.Parse(a)
	ub, errb := url.Parse(b)
	if erra != nil || errb != nil {
		return false
	}
	port := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		if strings.EqualFold(u.Scheme, "https") {
			return "443"
		}
		return "80"
	}
	return strings.EqualFold(ua.Scheme, ub.Scheme) && strings.EqualFold(ua.Hostname(), ub.Hostname()) && port(ua) == port(ub)
}
