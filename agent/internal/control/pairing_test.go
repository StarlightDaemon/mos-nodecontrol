package control

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// fromListener reports every caller as coming from one fixed address, the
// way a TCP connection from the other test node would.
type fromListener struct {
	net.Listener
	from net.Addr
}
type fromConn struct {
	net.Conn
	from net.Addr
}

func (c fromConn) RemoteAddr() net.Addr { return c.from }
func (l fromListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return fromConn{c, l.from}, nil
}

// The page's pairing actions: each needs the MOS administrator session, one
// "pair" on one node and one "pair-approve" on the other enroll both.
func TestDesktopPairingActions(t *testing.T) {
	a, b := newPeer(t, 5), newPeer(t, 6)
	claims, _ := json.Marshal(map[string]any{"id": "test-admin", "role": "admin", "exp": time.Now().Add(time.Hour).Unix()})
	session := "fixture." + wire.EncodeToString(claims) + ".valid"
	sockets := map[string]string{}
	var reloaded atomic.Int32
	for _, pairOf := range [][2]testPeer{{a, b}, {b, a}} {
		n, other := pairOf[0], pairOf[1]
		transport := browserMOS(func(req *http.Request) (*http.Response, error) {
			code := 403
			if req.Header.Get("Authorization") == "Bearer "+session {
				code = 200
			}
			return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader("[]"))}, nil
		})
		view := n.s.Federation
		view.Inventory = inventory.WithTransport("http://127.0.0.1/api/v1", transport)
		view.Address = func() string { return n.address }
		view.Pair, view.Discovery = federation.NewPairing(view), federation.NewDiscovery(view)
		view.Pair.PollInterval = 10 * time.Millisecond
		view.Pair.Reload = func() { reloaded.Add(1) }
		view.UseDialer(func(ctx context.Context, _, addr string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sockets[addr])
		})
		cert, e := federation.NewTLS(n.s.Config.StateDir, "")
		must(t, e)
		sock := filepath.Join(testutil.TempDir(t), "p")
		ln, e := net.Listen("unix", sock)
		must(t, e)
		sockets[n.address] = sock
		server := &http.Server{Handler: view.PeerHandler()}
		go server.Serve(tls.NewListener(fromListener{ln, net.TCPAddrFromAddrPort(netip.MustParseAddrPort(other.address))}, cert))
		ctx, cancel := context.WithCancel(context.Background())
		view.Pair.Start(ctx)
		t.Cleanup(func() { cancel(); server.Close(); view.Pair.Wait() })
	}
	invoke := func(n testPeer, req desktopRequest) *httptest.ResponseRecorder {
		if req.Token == "" {
			req.Token = session
		}
		return callDesk(t, n.s, encryptRequest(t, n.s, req))
	}
	for _, action := range []string{"pair", "pair-selected", "pair-approve", "pair-decline", "pair-cancel", "scan"} {
		if r := invoke(a, desktopRequest{Action: action, Token: session + "x", Address: b.address}); r.Code != 403 {
			t.Fatalf("%s without an administrator session: %d", action, r.Code)
		}
	}
	if r := invoke(a, desktopRequest{Action: "pair", Address: "nas-b.example"}); r.Code == 200 || !strings.Contains(r.Body.String(), "LAN address") {
		t.Fatal("pair by host name:", r.Body.String())
	}
	if r := invoke(a, desktopRequest{Action: "scan"}); r.Code == 200 || !strings.Contains(r.Body.String(), "Pair by address") {
		t.Fatal("scan without an IPv4 cluster address:", r.Body.String())
	}
	var out federation.OutgoingView
	r := invoke(a, desktopRequest{Action: "pair", Address: b.address})
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &out) != nil || len(out.Code) != 7 || out.Fingerprint != b.id.Fingerprint {
		t.Fatal("pair:", r.Code, r.Body.String())
	}
	state := b.s.Federation.State("0.9.9")
	if len(state.Requests) != 1 || state.Requests[0].Code != out.Code || state.Requests[0].ID != out.ID {
		t.Fatalf("receiver state: %+v", state.Requests)
	}
	// Decline, then ask again and cancel, then ask again and approve.
	if r := invoke(b, desktopRequest{Action: "pair-decline", ID: out.ID}); r.Code != 200 {
		t.Fatal(r.Body.String())
	}
	r = invoke(a, desktopRequest{Action: "pair", Pin: b.id.Fingerprint, Endpoint: b.address})
	must(t, json.Unmarshal(r.Body.Bytes(), &out))
	if r := invoke(a, desktopRequest{Action: "pair-cancel", ID: out.ID}); r.Code != 200 {
		t.Fatal(r.Body.String())
	}
	if r := invoke(b, desktopRequest{Action: "pair-approve", ID: out.ID}); r.Code == 200 || !strings.Contains(r.Body.String(), "no longer waiting") {
		t.Fatal("approved a cancelled request:", r.Body.String())
	}
	r = invoke(a, desktopRequest{Action: "pair", Pin: b.id.Fingerprint, Endpoint: b.address})
	must(t, json.Unmarshal(r.Body.Bytes(), &out))
	if r := invoke(b, desktopRequest{Action: "pair-approve", ID: out.ID}); r.Code != 200 {
		t.Fatal(r.Body.String())
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		pa, _ := federation.Peers(a.s.Config.StateDir)
		pb, _ := federation.Peers(b.s.Config.StateDir)
		if pa[b.id.Fingerprint].NodeID == b.id.NodeID && pb[a.id.Fingerprint].NodeID == a.id.NodeID {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the two nodes did not enroll each other")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if reloaded.Load() == 0 {
		t.Fatal("pairing did not reload peers")
	}
	// Changing the cluster address is refused once a peer exists.
	if r := invoke(a, desktopRequest{Action: "address", Address: "[fd00::99]:9443"}); r.Code == 200 {
		t.Fatal("address changed after pairing")
	}
}
