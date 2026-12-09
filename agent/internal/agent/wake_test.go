package agent

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Wake-on-LAN (D-071): the packet is built right and goes to the cluster
// interface's broadcast address; the network process's route takes only a
// MAC address. No packet is ever sent by these tests.
func TestWakePacketAndRoute(t *testing.T) {
	mac, _ := net.ParseMAC("02:00:00:00:00:b1")
	p := magicPacket(mac)
	if len(p) != 102 || !bytes.Equal(p[:6], []byte{255, 255, 255, 255, 255, 255}) || !bytes.Equal(p[96:], mac) {
		t.Fatalf("packet: %x", p)
	}
	var sentTo net.IP
	var sentMAC net.HardwareAddr
	saved := sendMagic
	sendMagic = func(_ context.Context, b net.IP, m net.HardwareAddr) error { sentTo, sentMAC = b, m; return nil }
	t.Cleanup(func() { sendMagic = saved })
	if err := wakeVia(context.Background(), "lo", "02:00:00:00:00:b1"); err != nil {
		t.Fatal(err)
	}
	if sentTo.String() != "127.255.255.255" || sentMAC.String() != "02:00:00:00:00:b1" {
		t.Fatalf("sent to %v for %v", sentTo, sentMAC)
	}
	for _, bad := range [][2]string{{"lo", "02:00:00:00:00"}, {"", "02:00:00:00:00:b1"}, {"../x", "02:00:00:00:00:b1"}} {
		if err := wakeVia(context.Background(), bad[0], bad[1]); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	h := serveWake(fakeWaker{})
	for _, body := range []string{`{}`, `{"mac":"x"}`, `{"mac":"02:00:00:00:00:b1","cmd":"x"}`} {
		r := httptest.NewRecorder()
		h(r, httptest.NewRequest("POST", "/wake", strings.NewReader(body)))
		if r.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d", body, r.Code)
		}
	}
	r := httptest.NewRecorder()
	h(r, httptest.NewRequest("POST", "/wake", strings.NewReader(`{"mac":"02:00:00:00:00:b1"}`)))
	if r.Code != http.StatusOK {
		t.Fatalf("good request: %d %s", r.Code, r.Body)
	}
}

type fakeWaker struct{ network }

func (fakeWaker) Wake(context.Context, string) error { return nil }
