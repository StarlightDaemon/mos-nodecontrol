package control

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// Remote maintenance (OL-057, D-069): off until an administrator on the
// receiving server turns each action on; signed, single-use, checked on the
// receiver, recorded on both servers, and handed to MOS's own routes.

type fakeMOS struct {
	mu    sync.Mutex
	calls []string
}

func (f *fakeMOS) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func remoteHost(t *testing.T, n testPeer) *fakeMOS {
	f := &fakeMOS{}
	n.s.Write = inventory.WithTransport("http://127.0.0.1/api/v1", browserMOS(func(r *http.Request) (*http.Response, error) {
		var body []byte
		if r.Body != nil {
			body, _ = io.ReadAll(r.Body)
		}
		f.mu.Lock()
		f.calls = append(f.calls, r.Method+" "+r.URL.Path+" "+strings.TrimSpace(string(body)))
		f.mu.Unlock()
		answer := `{}`
		if r.Method == "GET" && r.URL.Path == "/api/v1/lxc/containers" {
			answer = `[]` // MOS works on no container
		}
		if r.URL.Path == "/api/v1/mos/plugins/updatecheck" {
			answer = `[{"plugin":"other","installed":"1.0","available":"2.0"},{"plugin":"nodecontrol","installed":"0.9.19","available":"0.9.20"}]`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(answer))}, nil
	}))
	must(t, n.s.Write.Unlock("fixture"))
	n.s.remote.wait = time.Millisecond
	return f
}

func TestRemoteMaintenanceIsOffSignedCheckedAndRecorded(t *testing.T) {
	a, b := newPeer(t, 1), newPeer(t, 2)
	link(t, a, b)
	routeAll(a, b)
	routeAll(b, a)
	deskA, recordA := adminDesk(t, a)
	deskB, recordB := adminDesk(t, b)
	// adminDesk's MOS answers "[]" for the workload list: one running container instead.
	b.s.Federation.Inventory = inventory.WithTransport("http://127.0.0.1/api/v1", browserMOS(func(r *http.Request) (*http.Response, error) {
		body := "[]"
		if r.URL.Path == "/api/v1/lxc/containers" {
			body = `[{"name":"guest","state":"RUNNING"}]`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	}))
	must(t, b.s.Federation.Inventory.Unlock("fixture"))
	mosB := remoteHost(t, b)
	send := func(action, version string, running int) RemoteAnswer {
		t.Helper()
		r := deskA(desktopRequest{Action: "remote-send", Remote: &RemoteSend{Node: b.id.NodeID, Action: action, Version: version, Running: running}})
		if r.Code != 200 {
			t.Fatalf("remote-send %s: %d %s", action, r.Code, r.Body)
		}
		var out RemoteAnswer
		must(t, json.Unmarshal(r.Body.Bytes(), &out))
		return out
	}
	// Off by default.
	if got := send("restart", "", 1); got.Accepted || !strings.Contains(got.Message, "this server takes no restart from linked servers; an administrator allows it under Manage → This server → Maintenance from linked servers") {
		t.Fatalf("off by default: %+v", got)
	}
	// An administrator on b turns restart and update on.
	if r := deskB(desktopRequest{Action: "remote-allow", Allow: &RemoteAllowed{Update: true, Restart: true}}); r.Code != 200 {
		t.Fatalf("remote-allow: %s", r.Body)
	}
	if got := b.s.remoteAllowed(); !got.Update || !got.Restart || got.Shutdown {
		t.Fatalf("allowed: %+v", got)
	}
	// The count of running workloads must match what the sending page showed.
	if got := send("restart", "", 0); got.Accepted || !strings.Contains(got.Message, "1 workloads run here now, not 0") {
		t.Fatalf("count: %+v", got)
	}
	// Shutdown stays off.
	if got := send("shutdown", "", 1); got.Accepted {
		t.Fatalf("shutdown: %+v", got)
	}
	// Update: only the exact version MOS's check offers.
	if got := send("update", "0.9.21", 1); got.Accepted || !strings.Contains(got.Message, "offers 0.9.20, not 0.9.21") {
		t.Fatalf("wrong version: %+v", got)
	}
	if got := send("update", "0.9.20", 1); !got.Accepted {
		t.Fatalf("update: %+v", got)
	}
	waitFor(t, func() bool { return contains(mosB.seen(), `POST /api/v1/mos/plugins/update {"plugin":"nodecontrol"}`) })
	waitFor(t, func() bool { return b.s.remotePending() == "" })
	if got := send("restart", "", 1); !got.Accepted || !strings.Contains(got.Message, "accepted; the restart starts in 10 seconds if every check still passes then") {
		t.Fatalf("restart: %+v", got)
	}
	waitFor(t, func() bool { return contains(mosB.seen(), "POST /api/v1/system/power/reboot {}") })
	waitFor(t, func() bool { return b.s.remotePending() == "" })
	// A MOS version this plugin does not support: b takes no control
	// request at all, so no restart.
	release, _ := os.ReadFile(b.s.Config.MOSReleasePath)
	testutil.WriteFile(t, b.s.Config.MOSReleasePath, `{"version":"0.1.0","channel":"stable"}`)
	if r := deskA(desktopRequest{Action: "remote-send", Remote: &RemoteSend{Node: b.id.NodeID, Action: "restart", Running: 1}}); r.Code == 200 || !strings.Contains(r.Body.String(), "supported MOS") {
		t.Fatalf("unsupported MOS: %d %s", r.Code, r.Body)
	}
	testutil.WriteFile(t, b.s.Config.MOSReleasePath, string(release))
	// Workload controls off: nothing.
	b.s.Write.Forget()
	if got := send("update", "0.9.20", 1); got.Accepted || !strings.Contains(got.Message, "workload controls are off") {
		t.Fatalf("controls off: %+v", got)
	}
	waitFor(t, func() bool { return len(recorded(recordB)) >= 9 })
	gotB := strings.Join(recorded(recordB), "\n")
	for _, want := range []string{
		"remote-allowed:administrator::update on, restart on, shutdown off",
		"remote-received:peer:" + a.id.NodeID + ":restart refused: this server takes no restart from linked servers",
		"remote-received:peer:" + a.id.NodeID + ":update to 0.9.20 accepted",
		"remote-received:server:" + a.id.NodeID + ":update handed to MOS",
		"remote-received:server:" + a.id.NodeID + ":restart handed to MOS",
	} {
		if !strings.Contains(gotB, want) {
			t.Fatalf("b's record lacks %q:\n%s", want, gotB)
		}
	}
	gotA := strings.Join(recorded(recordA), "\n")
	if !strings.Contains(gotA, "remote-sent:administrator:"+b.id.NodeID+":update accepted") || !strings.Contains(gotA, "remote-sent:administrator:"+b.id.NodeID+":shutdown refused") {
		t.Fatalf("a's record:\n%s", gotA)
	}
}

func TestRemoteTicketsAreSingleUseSignedAndBound(t *testing.T) {
	a, b, c := newPeer(t, 1), newPeer(t, 2), newPeer(t, 3)
	link(t, a, b)
	link(t, c, b)
	routeAll(a, b)
	routeAll(c, b)
	remoteHost(t, b)
	must(t, b.s.saveRemote(RemoteAllowed{Restart: true}))
	for _, path := range []string{"maintenance-ticket", "maintenance"} {
		if code, _, _ := deliver(b, a.id.NodeID, path, []byte(`{}`), ""); code != http.StatusForbidden {
			t.Fatalf("%s unsigned: %d", path, code)
		}
	}
	var tk ticketAnswer
	must(t, a.s.rpc(context.Background(), b.id.NodeID, "maintenance-ticket", struct{}{}, &tk))
	// c cannot use a's ticket.
	var out RemoteAnswer
	must(t, c.s.rpc(context.Background(), b.id.NodeID, "maintenance", RemoteRequest{Action: "restart", Ticket: tk.Ticket}, &out))
	if out.Accepted || !strings.Contains(out.Message, "request number is unknown") {
		t.Fatalf("another server's ticket: %+v", out)
	}
	// Used once (by c's attempt), it is gone for a too.
	must(t, a.s.rpc(context.Background(), b.id.NodeID, "maintenance", RemoteRequest{Action: "restart", Ticket: tk.Ticket}, &out))
	if out.Accepted {
		t.Fatal("a used ticket was taken")
	}
	// An old ticket is refused.
	must(t, a.s.rpc(context.Background(), b.id.NodeID, "maintenance-ticket", struct{}{}, &tk))
	b.s.remote.mu.Lock()
	old := b.s.remote.tickets[tk.Ticket]
	old.expires = time.Now().Add(-time.Second)
	b.s.remote.tickets[tk.Ticket] = old
	b.s.remote.mu.Unlock()
	must(t, a.s.rpc(context.Background(), b.id.NodeID, "maintenance", RemoteRequest{Action: "restart", Ticket: tk.Ticket}, &out))
	if out.Accepted || !strings.Contains(out.Message, "older than 60 seconds") {
		t.Fatalf("old ticket: %+v", out)
	}
	// Free text is not an action.
	must(t, a.s.rpc(context.Background(), b.id.NodeID, "maintenance-ticket", struct{}{}, &tk))
	if err := a.s.rpc(context.Background(), b.id.NodeID, "maintenance", map[string]any{"action": "rm -rf /", "ticket": tk.Ticket}, &out); err == nil {
		t.Fatal("an unknown action was taken")
	}
	// At most two open tickets for each linked server, so one cannot keep
	// the others out (16 in all).
	for range ticketsEach {
		_ = a.s.rpc(context.Background(), b.id.NodeID, "maintenance-ticket", struct{}{}, &tk)
	}
	if err := a.s.rpc(context.Background(), b.id.NodeID, "maintenance-ticket", struct{}{}, &tk); err == nil {
		t.Fatal("more than two open tickets for one server")
	}
	must(t, c.s.rpc(context.Background(), b.id.NodeID, "maintenance-ticket", struct{}{}, &tk))
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for i := 0; i < 1000; i++ {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out")
}
