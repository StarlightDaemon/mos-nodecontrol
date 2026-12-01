package control

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// The browser uses the real CLI, Go challenge handler, peer registry,
// mutual TLS, task journal and worker. MOS and the browser window manager
// are the two test doubles. All process-to-process traffic uses Unix sockets.
func TestGraphicalCommandsThroughCLI(t *testing.T) {
	ctl := os.Getenv("NC_TEST_CTL")
	if ctl == "" {
		t.Skip("make test-operator builds and selects the CLI")
	}
	a, b := newPeer(t, 1), newPeer(t, 2)
	routePeer(a, b)
	routePeer(b, a)
	var restarts atomic.Int32
	var nodes []map[string]string
	for i, n := range []testPeer{a, b} {
		user := fmt.Sprintf("fixture-admin-%d", i)
		claims, err := json.Marshal(map[string]any{"id": i + 1, "username": user, "role": "admin", "exp": time.Now().Add(time.Hour).Unix()})
		must(t, err)
		session := "fixture." + wire.EncodeToString(claims) + ".fixture"
		transport := browserMOS(func(r *http.Request) (*http.Response, error) {
			code, body := http.StatusForbidden, ""
			if r.Header.Get("Authorization") == "Bearer "+session {
				code, body = 200, "[]"
				switch {
				case r.Method == "GET" && r.URL.Path == "/api/v1/lxc/containers":
					body = `[{"name":"guest","state":"RUNNING"}]`
				case r.Method == "GET" && (r.URL.Path == "/api/v1/docker/containers/json" || r.URL.Path == "/api/v1/docker/mos/compose/stacks"):
				case r.Method == "POST" && i == 1 && r.URL.Path == "/api/v1/lxc/containers/guest/restart":
					restarts.Add(1)
					code, body = 204, ""
				default:
					code = http.StatusNotFound
				}
			}
			return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		n.s.Config.PeerListen = n.address
		n.s.Federation.Inventory = inventory.WithTransport("http://127.0.0.1/api/v1", transport)
		n.s.Write = inventory.WithTransport("http://127.0.0.1/api/v1", transport)
		dir := testutil.RunDir(t)
		ln, err := net.Listen("unix", filepath.Join(dir, config.SocketName))
		must(t, err)
		mux := http.NewServeMux()
		mux.HandleFunc("GET /desktop/challenge", n.s.Challenge)
		mux.HandleFunc("POST /desktop", n.s.Desktop)
		mux.HandleFunc("POST /control", n.s.Local)
		server := &http.Server{Handler: mux}
		go server.Serve(ln)
		t.Cleanup(func() { server.Close() })
		nodes = append(nodes, map[string]string{"dir": dir, "id": n.id.NodeID, "pin": n.id.Fingerprint, "token": session})
	}
	data, err := json.Marshal(nodes)
	must(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "../../../page/tests/operator-bridge.mjs", ctl)
	cmd.Stdin = bytes.NewReader(data)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("operator bridge: %v\n%s", err, out)
	}
	t.Log(strings.TrimSpace(string(out)))
	for _, n := range []testPeer{a, b} {
		peers, err := federation.Peers(n.s.Config.StateDir)
		must(t, err)
		if len(peers) != 1 {
			t.Fatal("missing bilateral enrollment")
		}
	}
	if restarts.Load() != 1 {
		t.Fatal("unexpected count of MOS restarts", restarts.Load())
	}
}
