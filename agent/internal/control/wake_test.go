package control

import (
	"context"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// Wake-on-LAN (F-08, D-071): the MAC address travels only in the signed
// links answer, is kept root-only, and a packet goes out only for a linked
// server offline for a minute, at most one every 30 seconds.
func TestWakeLearnsTheMACAndSendsOnePacket(t *testing.T) {
	a, b, c := newPeer(t, 1), newPeer(t, 2), newPeer(t, 3)
	link(t, a, b)
	link(t, a, c)
	routeAll(a, b, c)
	// b's cluster interface is eth9 with a known address.
	dir := testutil.TempDir(t)
	must(t, os.MkdirAll(filepath.Join(dir, "eth9"), 0o700))
	testutil.WriteFile(t, filepath.Join(dir, "eth9", "address"), "02:00:00:00:00:B1\n")
	b.s.plan = &planHooks{net: dir}
	b.s.Federation.Address = func() string { return "10.0.0.6:9443" }
	b.s.Federation.Net = federation.Network{Interfaces: func() ([]federation.NetInterface, error) {
		return []federation.NetInterface{{Name: "eth9", Index: 2, Prefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.6/24")}}}, nil
	}}
	if got := b.s.ownMAC(); got != "02:00:00:00:00:b1" {
		t.Fatalf("own MAC: %q", got)
	}
	// Learn wake addresses (and Ask linked servers) run the links request.
	if _, err := a.s.LinkHints(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := a.s.readMACs(); len(got) != 1 || got[b.id.NodeID] != "02:00:00:00:00:b1" {
		t.Fatalf("learned: %v", got)
	}
	info, err := os.Stat(filepath.Join(a.s.Config.StateDir, MACsFile))
	must(t, err)
	if info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("mode %v", info.Mode())
	}
	var sent []string
	away := 30 * time.Second
	a.s.Wake = func(_ context.Context, mac string) error { sent = append(sent, mac); return nil }
	a.s.Away = func(context.Context) (map[string]time.Duration, error) {
		return map[string]time.Duration{b.id.NodeID: away, c.id.NodeID: away}, nil
	}
	desk, record := adminDesk(t, a)
	call := func(node string) (int, string) {
		r := desk(desktopRequest{Action: "wake", ID: node})
		return r.Code, r.Body.String()
	}
	if code, body := call(b.id.NodeID); code == 200 || !strings.Contains(body, "less than a minute") {
		t.Fatalf("offline 30 s: %d %s", code, body)
	}
	away = 2 * time.Minute
	if code, body := call(b.id.NodeID); code != 200 || !strings.Contains(body, `"sent":true`) {
		t.Fatalf("wake: %d %s", code, body)
	}
	if code, body := call(b.id.NodeID); code == 200 || !strings.Contains(body, "less than 30 seconds ago") {
		t.Fatalf("second packet: %d %s", code, body)
	}
	if code, body := call(c.id.NodeID); code == 200 || !strings.Contains(body, "has not learned") {
		t.Fatalf("no MAC: %d %s", code, body)
	}
	if code, _ := call("not-linked"); code == 200 {
		t.Fatal("an unlinked server was woken")
	}
	if len(sent) != 1 || sent[0] != "02:00:00:00:00:b1" {
		t.Fatalf("sent: %v", sent)
	}
	if got := strings.Join(recorded(record), "\n"); !strings.Contains(got, "wake-sent:administrator:"+b.id.NodeID+":packet sent") {
		t.Fatalf("record: %s", got)
	}
	// The MAC address is not in the activity record, and only in the links answer.
	if strings.Contains(strings.Join(recorded(record), "\n"), "02:00") {
		t.Fatal("the MAC address reached the activity record")
	}
	// A server no longer linked is forgotten at the next write.
	must(t, federation.Revoke(a.s.Config.StateDir, b.id.Fingerprint))
	a.s.rememberMACs(map[string]string{c.id.NodeID: "02:00:00:00:00:c1"})
	if got := a.s.readMACs(); len(got) != 1 || got[c.id.NodeID] != "02:00:00:00:00:c1" {
		t.Fatalf("after removing b: %v", got)
	}
}
