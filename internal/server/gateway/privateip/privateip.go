// Package privateip says which addresses a server must not connect out to when a person or
// a database named the host. It is apart from the gateway so that the notification sender,
// which the gateway's own imports reach, can hold its webhooks to the same list.
package privateip

import (
	"net"
	"net/netip"
)

// reserved are the ranges netip has no question for. The IPv6 ones that carry an IPv4
// address inside them are refused whole: a translator or relay on the network turns
// 64:ff9b::a9fe:a9fe into the cloud metadata address, which no check on the outer address
// would see.
var reserved = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),      // this network
	netip.MustParsePrefix("100.64.0.0/10"),  // shared address space, used inside carriers and clouds
	netip.MustParsePrefix("192.0.0.0/24"),   // protocol assignments; one cloud serves its metadata here
	netip.MustParsePrefix("198.18.0.0/15"),  // benchmarking
	netip.MustParsePrefix("240.0.0.0/4"),    // reserved, and broadcast
	netip.MustParsePrefix("::/96"),          // IPv4-compatible
	netip.MustParsePrefix("64:ff9b::/96"),   // NAT64
	netip.MustParsePrefix("64:ff9b:1::/48"), // NAT64, local use
	netip.MustParsePrefix("2001::/32"),      // Teredo
	netip.MustParsePrefix("2002::/16"),      // 6to4
	netip.MustParsePrefix("fec0::/10"),      // site-local
}

// Is reports whether ip is one a public service never has: loopback, private, link-local
// (which includes the cloud metadata address), multicast, unspecified or reserved. An
// address that cannot be read is one too.
func Is(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsMulticast() || addr.IsUnspecified() {
		return true
	}
	for _, p := range reserved {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}
