package federation

import (
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

func ip4(last byte) netip.Addr { return netip.AddrFrom4([4]byte{10, 0, 0, last}) }
func ep4(last byte) string     { return netip.AddrPortFrom(ip4(last), PeerPort).String() }
func lan(last byte) netip.Prefix {
	return netip.PrefixFrom(ip4(last), 24)
}

const routeHeader = "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n"

func fakeNetwork(t *testing.T, routes string, ifaces ...NetInterface) Network {
	t.Helper()
	path := filepath.Join(testutil.TempDir(t), "route")
	if err := os.WriteFile(path, []byte(routeHeader+routes), 0600); err != nil {
		t.Fatal(err)
	}
	return Network{Interfaces: func() ([]NetInterface, error) { return ifaces, nil }, RoutePath: path}
}

func TestAutomaticClusterAddress(t *testing.T) {
	bridge := netip.PrefixFrom(netip.AddrFrom4([4]byte{172, 17, 0, 1}), 16)
	lxc := netip.PrefixFrom(netip.AddrFrom4([4]byte{10, 0, 3, 1}), 24)
	public := netip.PrefixFrom(netip.AddrFrom4([4]byte{203, 0, 113, 9}), 24)
	eth := NetInterface{Name: "eth0", Index: 2, Prefixes: []netip.Prefix{lan(5)}}
	internal := []NetInterface{
		{Name: "docker0", Prefixes: []netip.Prefix{bridge}}, {Name: "lxcbr0", Prefixes: []netip.Prefix{lxc}},
		{Name: "br-0a1b2c3d4e5f", Prefixes: []netip.Prefix{bridge}}, {Name: "veth12ab", Prefixes: []netip.Prefix{bridge}},
		{Name: "virbr0", Prefixes: []netip.Prefix{bridge}}, {Name: "wg0", Prefixes: []netip.Prefix{lxc}},
		{Name: "tailscale0", Prefixes: []netip.Prefix{lxc}}, {Name: "ztabc", Prefixes: []netip.Prefix{lxc}},
		{Name: "cni0", Prefixes: []netip.Prefix{lxc}}, {Name: "flannel.1", Prefixes: []netip.Prefix{lxc}},
	}
	defaultVia := func(name, metric string) string {
		return name + "\t00000000\t0100000A\t0003\t0\t0\t" + metric + "\t00000000\t0\t0\t0\n"
	}
	onLink := "eth0\t0000000A\t00000000\t0001\t0\t0\t0\t00FFFFFF\t0\t0\t0\n"
	for name, tc := range map[string]struct {
		routes string
		ifaces []NetInterface
		want   string
	}{
		"one default route":       {defaultVia("eth0", "0") + onLink, append([]NetInterface{eth}, internal...), ep4(5)},
		"bridge named br0 is LAN": {defaultVia("br0", "0"), []NetInterface{{Name: "br0", Prefixes: []netip.Prefix{lan(7)}}}, ep4(7)},
		"lowest metric wins":      {defaultVia("eth1", "200") + defaultVia("eth0", "100"), []NetInterface{eth, {Name: "eth1", Prefixes: []netip.Prefix{lan(9)}}}, ep4(5)},
		"no default route":        {onLink, []NetInterface{eth}, ""},
		"route is down":           {"eth0\t00000000\t0100000A\t0002\t0\t0\t0\t00000000\t0\t0\t0\n", []NetInterface{eth}, ""},
		"equal metrics":           {defaultVia("eth0", "0") + defaultVia("eth1", "0"), []NetInterface{eth, {Name: "eth1", Prefixes: []netip.Prefix{lan(9)}}}, ""},
		"two addresses":           {defaultVia("eth0", "0"), []NetInterface{{Name: "eth0", Prefixes: []netip.Prefix{lan(5), lan(6)}}}, ""},
		"public address only":     {defaultVia("eth0", "0"), []NetInterface{{Name: "eth0", Prefixes: []netip.Prefix{public}}}, ""},
		"default via container":   {defaultVia("docker0", "0"), internal, ""},
	} {
		n := fakeNetwork(t, tc.routes, tc.ifaces...)
		got, err := n.DefaultEndpoint()
		if err != nil || got != tc.want {
			t.Errorf("%s: got %q, %v; want %q", name, got, err, tc.want)
		}
	}

	n := fakeNetwork(t, defaultVia("eth0", "0"), append([]NetInterface{eth}, internal...)...)
	choices, err := n.Endpoints()
	if err != nil || len(choices) != 1 || choices[0] != ep4(5) {
		t.Fatalf("container addresses offered: %v %v", choices, err)
	}
	dir := testutil.TempDir(t)
	if got, err := n.AutoSelect(dir, ""); err != nil || got != ep4(5) || ListenAddress(dir, "") != ep4(5) {
		t.Fatalf("auto select = %q, %v", got, err)
	}
	if got, err := n.AutoSelect(dir, ""); err != nil || got != "" {
		t.Fatalf("second auto select rewrote the address: %q, %v", got, err)
	}
	// A manual change stays possible until the first pairing, from filtered candidates only.
	two := fakeNetwork(t, "", append([]NetInterface{{Name: "eth0", Prefixes: []netip.Prefix{lan(5), lan(6)}}}, internal...)...)
	if err := two.SelectAddress(dir, ep4(6), ""); err != nil || ListenAddress(dir, "") != ep4(6) {
		t.Fatal("manual change refused", err)
	}
	if two.SelectAddress(dir, netip.AddrPortFrom(lxc.Addr(), PeerPort).String(), "") == nil {
		t.Fatal("container bridge address accepted")
	}
	// A saved address that left this server is replaced while there are no peers...
	moved := fakeNetwork(t, defaultVia("eth0", "0"), NetInterface{Name: "eth0", Prefixes: []netip.Prefix{lan(44)}})
	if got, err := moved.AutoSelect(dir, ""); err != nil || got != ep4(44) || ListenAddress(dir, "") != ep4(44) {
		t.Fatalf("address not renewed: %q, %v", got, err)
	}
	// ...but never once a peer relies on it.
	if err := SetPairingLock(dir, false); err != nil {
		t.Fatal(err)
	}
	if err := enrollPeer(dir, Peer{NodeID: "6f1c2c1e-8c0a-4f0e-9d3b-1a2b3c4d5e6f", Fingerprint: strings.Repeat("ab", 32), Endpoint: ep4(9)}); err != nil {
		t.Fatal(err)
	}
	if got, err := n.AutoSelect(dir, ""); err != nil || got != "" || ListenAddress(dir, "") != ep4(44) {
		t.Fatalf("address changed under a peer: %q, %v", got, err)
	}
	configured := testutil.TempDir(t)
	if got, _ := n.AutoSelect(configured, ep4(8)); got != "" {
		t.Fatal("auto select overrode a configured address")
	}
	if _, prefix, err := n.Subnet(ip4(5)); err != nil || prefix != netip.PrefixFrom(ip4(0), 24) {
		t.Fatalf("subnet = %v, %v", prefix, err)
	}
}
