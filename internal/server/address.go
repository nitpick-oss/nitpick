package server

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// ClientAddress is who a request is from, for a limit counted by address. Every such limit
// uses it, so one client is one key in all of them.
//
// With trustForwardedFor it is the last entry of X-Forwarded-For, the one the nearest
// proxy added; earlier entries are what the client claimed. Set it only where a proxy
// writes the header. An entry that is not an address falls back to the connection's.
//
// An IPv6 address is reduced to its /64, which is the least one customer is given: counted
// singly, a client would have 2^64 keys. An IPv4 address mapped into IPv6 is the IPv4 one.
func ClientAddress(r *http.Request, trustForwardedFor bool) string {
	if trustForwardedFor {
		// A proxy may add its entry as a header line of its own, after the client's.
		if lines := r.Header.Values("X-Forwarded-For"); len(lines) > 0 {
			last := lines[len(lines)-1]
			if a, ok := addressKey(last[strings.LastIndex(last, ",")+1:]); ok {
				return a
			}
		}
	}
	if a, ok := addressKey(r.RemoteAddr); ok {
		return a
	}
	return r.RemoteAddr
}

func addressKey(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if host, _, err := net.SplitHostPort(raw); err == nil {
		raw = host
	}
	addr, err := netip.ParseAddr(strings.TrimSuffix(strings.TrimPrefix(raw, "["), "]"))
	if err != nil {
		return "", false
	}
	addr = addr.Unmap().WithZone("")
	if addr.Is4() {
		return addr.String(), true
	}
	return netip.PrefixFrom(addr, 64).Masked().String(), true
}
