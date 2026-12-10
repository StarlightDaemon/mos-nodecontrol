package control

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/google/uuid"
)

// remoteBox is a receiver b with restart, shutdown and update allowed, one
// running container, and a MOS whose answers the test can change.
type remoteBox struct {
	a, b    testPeer
	mos     *fakeMOS
	mu      sync.Mutex
	lxc     string        // MOS's container list
	slow    time.Duration // how long MOS's update check takes
	onCheck func()        // runs while MOS's update check is answered
	onList  func()        // runs while MOS's container list is answered
	records func() string
}

func newRemoteBox(t *testing.T) *remoteBox {
	t.Helper()
	x := &remoteBox{lxc: `[{"name":"guest","state":"RUNNING","active_operation":null}]`}
	x.a, x.b = newPeer(t, 1), newPeer(t, 2)
	link(t, x.a, x.b)
	routeAll(x.a, x.b)
	routeAll(x.b, x.a)
	var recMu sync.Mutex
	var rec []string
	x.b.s.Audit = func(kind, actor, subject, detail string) {
		recMu.Lock()
		rec = append(rec, kind+":"+actor+":"+detail)
		recMu.Unlock()
	}
	x.records = func() string { recMu.Lock(); defer recMu.Unlock(); return strings.Join(rec, "\n") }
	x.mos = &fakeMOS{}
	answer := func(r *http.Request) (*http.Response, error) {
		var body []byte
		if r.Body != nil {
			body, _ = io.ReadAll(r.Body)
		}
		x.mu.Lock()
		lxc, slow, onCheck, onList := x.lxc, x.slow, x.onCheck, x.onList
		x.mu.Unlock()
		if onList != nil && r.Method == "GET" && r.URL.Path == "/api/v1/lxc/containers" {
			onList()
		}
		if onCheck != nil && r.URL.Path == "/api/v1/mos/plugins/updatecheck" {
			onCheck()
			x.mu.Lock()
			lxc = x.lxc
			x.mu.Unlock()
		}
		out := `[]` // every other list MOS is asked for is empty
		if r.Method != "GET" {
			out = `{}`
		}
		switch r.URL.Path {
		case "/api/v1/lxc/containers":
			out = lxc
		case "/api/v1/mos/plugins/updatecheck":
			select {
			case <-time.After(slow):
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
			out = `[{"plugin":"nodecontrol","installed":"0.9.19","available":"0.9.20"}]`
		}
		if r.Method != "GET" && r.URL.Path != "/api/v1/mos/plugins/updatecheck" {
			x.mos.mu.Lock()
			x.mos.calls = append(x.mos.calls, r.Method+" "+r.URL.Path+" "+strings.TrimSpace(string(body)))
			x.mos.mu.Unlock()
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(out))}, nil
	}
	x.b.s.Write = inventory.WithTransport("http://127.0.0.1/api/v1", browserMOS(answer))
	must(t, x.b.s.Write.Unlock("fixture"))
	x.b.s.Federation.Inventory = inventory.WithTransport("http://127.0.0.1/api/v1", browserMOS(answer))
	must(t, x.b.s.Federation.Inventory.Unlock("fixture"))
	x.b.s.procRoot = testutil.TempDir(t)
	x.b.s.remote.wait = time.Millisecond
	must(t, x.b.s.saveRemote(RemoteAllowed{Update: true, Restart: true, Shutdown: true}))
	waitFor(t, func() bool { _, err := x.b.s.Jobs.Busy(); return err == nil })
	return x
}

func (x *remoteBox) set(lxc string, slow time.Duration) {
	x.mu.Lock()
	x.lxc, x.slow = lxc, slow
	x.mu.Unlock()
}

func (x *remoteBox) send(t *testing.T, action string) (RemoteAnswer, error) {
	t.Helper()
	version := ""
	if action == remoteUpdate {
		version = "0.9.20"
	}
	return x.a.s.sendRemote(context.Background(), x.b.id.NodeID, action, version, 1)
}

func (x *remoteBox) idle(t *testing.T) {
	t.Helper()
	waitFor(t, func() bool { return x.b.s.remotePending() == "" })
}

// Each reason a restart, shutdown or update is refused (candidate review
// M-01): a MOS operation on any container (its list or its command-line
// tool), an unfinished move, a move receiving its data, a queued task.
func TestRemoteMaintenanceRefusals(t *testing.T) {
	x := newRemoteBox(t)
	refused := func(why string) {
		t.Helper()
		for _, action := range []string{remoteReboot, remoteHalt, remoteUpdate} {
			got, err := x.send(t, action)
			if err != nil || got.Accepted || !strings.Contains(got.Message, why) {
				t.Fatalf("%s: %+v %v (want %q)", action, got, err, why)
			}
		}
	}
	x.set(`[{"name":"guest","state":"RUNNING","active_operation":null},{"name":"other","state":"STOPPED","active_operation":"restore"}]`, 0)
	refused("MOS is running a restore of container other")
	x.set(`not json`, 0)
	refused("MOS's container list cannot be read")
	x.set(`[{"name":"guest","state":"RUNNING","active_operation":null}]`, 0)
	must(t, os.MkdirAll(filepath.Join(x.b.s.procRoot, "9"), 0o700))
	must(t, os.WriteFile(filepath.Join(x.b.s.procRoot, "9", "cmdline"), []byte("node\x00/usr/local/bin/mos-api_cli\x00lxc:backup\x00other\x00"), 0o600))
	refused("MOS is running lxc:backup for container other")
	must(t, os.RemoveAll(filepath.Join(x.b.s.procRoot, "9")))
	// A move of a workload here stopped half way.
	id := uuid.NewString()
	fixture(t, x.b, x.a, id)
	must(t, os.Mkdir(x.b.s.ledger().Dir, 0o700))
	must(t, x.b.s.ledger().Adopt(id))
	g := migration.Grant{Transaction: uuid.NewString(), Workload: id, Source: x.b.id.NodeID, Destination: x.a.id.NodeID, Epoch: 2}
	must(t, x.b.s.ledger().Fence(g, noRuntime{}))
	refused("a move of guest is unfinished here")
	must(t, os.Remove(filepath.Join(x.b.s.Config.StateDir, "profiles.json")))
	// A move or another workload change running here (a move to this
	// server receiving its data among them; remote_move_test.go goes
	// through a real one).
	x.b.s.runtimeMu.Lock()
	refused("a move or another workload change is in progress here")
	x.b.s.runtimeMu.Unlock()
	// A queued task.
	x.b.s.Jobs.CanExecute = func() bool { return false }
	if _, err := x.b.s.Jobs.Enqueue("console", uuid.NewString(), "status", "{}"); err != nil {
		t.Fatal(err)
	}
	refused("a task is queued or running here")
	if len(x.mos.seen()) != 0 {
		t.Fatalf("MOS was asked: %v", x.mos.seen())
	}
}

// Everything is checked again right before MOS is asked: an action turned
// off, or a MOS backup started, during the 10 seconds stops it; one action
// at a time is accepted (candidate review M-01, M-08).
func TestRemoteMaintenanceChecksAgainBeforeActing(t *testing.T) {
	x := newRemoteBox(t)
	x.b.s.remote.wait = 300 * time.Millisecond
	got, err := x.send(t, remoteReboot)
	if err != nil || !got.Accepted {
		t.Fatalf("restart: %+v %v", got, err)
	}
	// A second action while the first waits.
	if got, err := x.send(t, remoteHalt); err != nil || got.Accepted || !strings.Contains(got.Message, "this server accepted a restart a moment ago and has not started it yet") {
		t.Fatalf("second action: %+v %v", got, err)
	}
	x.set(`[{"name":"guest","state":"RUNNING","active_operation":"backup"}]`, 0)
	x.idle(t)
	if len(x.mos.seen()) != 0 || !strings.Contains(x.records(), "restart not carried out: MOS is running a backup of container guest") {
		t.Fatalf("acted after a backup started:\n%v\n%s", x.mos.seen(), x.records())
	}
	x.set(`[{"name":"guest","state":"RUNNING","active_operation":null}]`, 0)
	if got, err := x.send(t, remoteHalt); err != nil || !got.Accepted {
		t.Fatalf("shutdown: %+v %v", got, err)
	}
	must(t, x.b.s.saveRemote(RemoteAllowed{}))
	x.idle(t)
	if len(x.mos.seen()) != 0 || !strings.Contains(x.records(), "shutdown not carried out: this server takes no shutdown from linked servers") {
		t.Fatalf("acted after the action was turned off:\n%v\n%s", x.mos.seen(), x.records())
	}
	// With nothing in the way it is handed to MOS.
	must(t, x.b.s.saveRemote(RemoteAllowed{Restart: true}))
	if got, err := x.send(t, remoteReboot); err != nil || !got.Accepted {
		t.Fatalf("restart: %+v %v", got, err)
	}
	x.idle(t)
	if !contains(x.mos.seen(), "POST /api/v1/system/power/reboot {}") {
		t.Fatalf("not handed to MOS: %v", x.mos.seen())
	}
}

// A slow MOS update check: the receiver answers within the sender's wait
// and checks again before updating; a receiver that does not answer in time
// is recorded on the sender as "may still be carried out", not "not sent".
func TestRemoteUpdateWithASlowUpdateCheck(t *testing.T) {
	x := newRemoteBox(t)
	x.b.s.remote.quick = 50 * time.Millisecond
	x.set(`[{"name":"guest","state":"RUNNING","active_operation":null}]`, 200*time.Millisecond)
	got, err := x.send(t, remoteUpdate)
	if err != nil || !got.Accepted || !strings.Contains(got.Message, "update check is slow") {
		t.Fatalf("slow check: %+v %v", got, err)
	}
	x.idle(t)
	if !contains(x.mos.seen(), `POST /api/v1/mos/plugins/update {"plugin":"nodecontrol"}`) {
		t.Fatalf("not updated after the second check: %v", x.mos.seen())
	}
	// The sender gives up first.
	var recMu sync.Mutex
	var sent []string
	x.a.s.Audit = func(kind, actor, subject, detail string) { recMu.Lock(); sent = append(sent, detail); recMu.Unlock() }
	x.a.s.remote.sendLimit = 500 * time.Millisecond
	x.b.s.remote.quick = 5 * time.Second
	x.set(`[{"name":"guest","state":"RUNNING","active_operation":null}]`, 3*time.Second)
	before := len(x.mos.seen())
	if _, err := x.send(t, remoteUpdate); err == nil || !strings.Contains(err.Error(), "it may still update MOS NodeControl") {
		t.Fatalf("no answer: %v", err)
	}
	recMu.Lock()
	last := sent[len(sent)-1]
	recMu.Unlock()
	if last != "update sent, no answer: it may still be carried out" {
		t.Fatalf("sender's record: %q", last)
	}
	// The receiver saw the sender stop waiting and did nothing.
	// (After the wait the check is not cut short by the sender: an update
	// check that runs out of time then says so; remoteCheck's own branch.)
	waitFor(t, func() bool {
		return strings.Contains(x.records(), "update refused: the sending server stopped waiting")
	})
	time.Sleep(50 * time.Millisecond)
	if len(x.mos.seen()) != before {
		t.Fatalf("updated although the sender stopped waiting: %v", x.mos.seen())
	}
}
