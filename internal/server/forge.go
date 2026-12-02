package server

import (
	"fmt"
	"net/url"
	"strings"
)

// DefaultForgeURL is where pull request links point when the server is not told otherwise.
const DefaultForgeURL = "https://github.com"

// ForgeURL checks the address of the forge the pages link to, and returns it with no
// trailing slash. Empty is github.com.
//
// A review records a repository as owner/name and a pull request as pull/N, and not
// which host they are on, so the page builds its links from this. It reaches every
// signed-in browser as an address to follow, so only a plain web address is accepted:
// no other scheme, no credentials, and no query or fragment that a path would then be
// appended to. A path is kept, for a forge served under one.
func ForgeURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return DefaultForgeURL, nil
	}
	u, err := url.Parse(raw)
	switch {
	case err != nil:
		return "", fmt.Errorf("%q is not a web address: %w", raw, err)
	case u.Scheme != "https" && u.Scheme != "http":
		return "", fmt.Errorf("%q must start with https:// or http://", raw)
	case u.Host == "" || u.Hostname() == "":
		return "", fmt.Errorf("%q has no host", raw)
	case u.User != nil:
		return "", fmt.Errorf("%q must not hold a user name or password", raw)
	case u.RawQuery != "" || u.ForceQuery || u.Fragment != "":
		return "", fmt.Errorf("%q must not hold a query or a fragment", raw)
	}
	return u.Scheme + "://" + u.Host + strings.TrimRight(u.EscapedPath(), "/"), nil
}
