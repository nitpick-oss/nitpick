package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
)

// Server names the nitpick server a person signs in to with `nitpick login`. With it set
// and a credential stored, `review` uses that server's notary and reports to its
// insights without a flag. It is operator-only: a repository file naming the server
// would receive the tokens, so it is pruned like the other keys that point a credential
// somewhere.
type Server struct {
	// URL is the server's address, such as https://np.example.com. Plain http is
	// accepted only for a loopback address, because a token is sent with every request.
	URL string `yaml:"url"`

	// Gateway sends the model requests of every spec that names no credential or address of its
	// own through the server, which holds the provider keys and enforces the spend caps. It is
	// written by `nitpick login` when the server offers a gateway, and it needs server.url.
	Gateway bool `yaml:"gateway"`
}

// NormalizeServerURL reads a server address as a person writes it and returns the form
// the configuration and the credential store both key on: lower-case scheme and host, no
// trailing slash. A URL that carries a credential, a query or a fragment is refused,
// since none of them belongs in an address that is printed and stored.
func NormalizeServerURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("the server address is empty")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return "", fmt.Errorf("%q is not a server address; write it as https://host", raw)
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !loopback(u.Hostname()) {
			return "", fmt.Errorf("%q is plain http to a remote host, which would send tokens in the clear; use https", raw)
		}
	default:
		return "", fmt.Errorf("%q must start with https://", raw)
	}
	switch {
	case u.User != nil:
		return "", errors.New("the server address must not carry a user name or password")
	case u.RawQuery != "" || u.Fragment != "":
		return "", errors.New("the server address must not have a query or a fragment")
	}
	u.Scheme, u.Host = strings.ToLower(u.Scheme), strings.ToLower(u.Host)
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	return u.String(), nil
}

func loopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (s Server) validate() error {
	if s.URL == "" {
		if s.Gateway {
			return errors.New("server.gateway needs server.url, the server whose gateway carries the requests")
		}
		return nil
	}
	got, err := NormalizeServerURL(s.URL)
	if err != nil {
		return fmt.Errorf("server.url: %w", err)
	}
	if got != s.URL {
		// A value that is not written the way it is keyed would silently miss the
		// stored credential.
		return fmt.Errorf("server.url: write it as %s", got)
	}
	return nil
}
