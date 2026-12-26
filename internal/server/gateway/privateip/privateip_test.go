package privateip

import (
	"net"
	"testing"
)

func TestPrivateIPRejectsNAT64And6to4Addresses(t *testing.T) {
	for _, s := range []string{
		"64:ff9b::a9fe:a9fe", "64:ff9b::808:808", "64:ff9b:1::a00:1", "2002:a9fe:a9fe::1", "2001:0:a9fe:a9fe::1", "::a9fe:a9fe",
		"198.18.0.1", "198.19.255.255", "240.0.0.1", "255.255.255.255", "100.64.0.1", "100.127.255.255", "192.0.0.192",
		"::ffff:198.18.0.1", "::ffff:169.254.169.254", "::ffff:100.64.0.1", "fec0::1",
	} {
		if ip := net.ParseIP(s); ip == nil || !Is(ip) {
			t.Errorf("%s may be connected to", s)
		}
	}
	for _, s := range []string{"8.8.8.8", "198.17.255.255", "198.20.0.1", "239.255.255.255", "192.0.1.1", "2606:4700::1111", "2001:4860:4860::8888", "64:ff9a::1", "2003::1", "::ffff:8.8.8.8"} {
		private := s == "239.255.255.255" // multicast, the range below the reserved one
		if ip := net.ParseIP(s); ip == nil || Is(ip) != private {
			t.Errorf("%s: Is = %v, want %v", s, !private, private)
		}
	}
	if !Is(nil) || !Is(net.IP{1, 2, 3}) {
		t.Error("an address that cannot be read may be connected to")
	}
}
