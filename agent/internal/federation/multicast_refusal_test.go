package federation

import (
	"net/netip"
	"testing"
)

// The one part of multicast.go that runs without a socket (OL-024): an IPv6
// cluster address is refused before anything is opened. Everything after it
// in that file is system calls on real sockets, which tests here may not
// open; the code above it (announcing, receiving, checking) is tested through
// the PacketConn seam with a fake in discovery_test.go.
func TestMulticastRefusesAnIPv6AddressBeforeOpeningAnything(t *testing.T) {
	// Index 0 is never a real interface: if the refusal came later, the
	// interface lookup would fail with another message.
	for _, a := range []string{"fd00::6", "::1", "::ffff:10.0.0.6"} {
		conn, err := openMulticast(NetInterface{Index: 0}, netip.MustParseAddr(a))
		if conn != nil || err == nil || err.Error() != "discovery needs an IPv4 cluster address" {
			t.Fatalf("%s: %v %v", a, conn, err)
		}
	}
	// A new Discovery opens its transport through the seam the other tests
	// replace with a fake.
	if NewDiscovery(nil).Open == nil {
		t.Fatal("a new Discovery has no way to open its transport")
	}
}
