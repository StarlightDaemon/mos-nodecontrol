package control

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
	"github.com/google/uuid"
)

// A real move to a server: remote maintenance is refused while it receives
// its data and accepted once the move is done (CANDFIX round 2, R-01). The
// archive's .incoming file is deleted once its receipt is written (OL-073);
// remote maintenance never read it.
func TestRemoteMaintenanceAfterAMoveHere(t *testing.T) {
	x := newRemoteBox(t)
	a, b := x.a, x.b
	workload := uuid.NewString()
	fixture(t, a, b, workload)
	fixture(t, b, a, workload)
	for _, n := range []testPeer{a, b} {
		must(t, os.MkdirAll(n.s.ledger().Dir, 0o700))
	}
	must(t, a.s.ledger().Adopt(workload))
	a.s.native = func(r runtimeAdapter, op string, g migration.Grant, out any) error {
		switch op {
		case "source-check", "quarantine":
		case "export":
			return os.WriteFile(filepath.Join(r.dir.Path(), stageKey(g)+".archive"), []byte("offline fixture"), 0o600)
		default:
			return errors.New("unexpected source operation " + op)
		}
		return nil
	}
	receiving, release := make(chan struct{}), make(chan struct{})
	var started atomic.Int32
	b.s.native = func(r runtimeAdapter, op string, g migration.Grant, out any) error {
		switch op {
		case "target-check":
			*out.(*migration.Target) = migration.Target{Architecture: "amd64", CPU: []string{}, Memory: 1000, Space: 16384, Filesystem: "ext4", Pool: "pool", Mounted: true, Names: []string{}, MACs: []string{}, Networks: []string{"guestnet"}}
		case "prepare":
			// The archive is in .incoming, written by the real Prepare.
			if data, e := os.ReadFile(filepath.Join(r.dir.Path(), stageKey(g)+".incoming")); e != nil || string(data) != "offline fixture" {
				return errors.New("archive not received")
			}
			close(receiving)
			<-release
			// The receipt, as runtime.py writes it.
			return os.WriteFile(filepath.Join(r.dir.Path(), stageKey(g)+".prepared"), []byte(g.Digest), 0o600)
		case "activate":
			started.Add(1)
		default:
			return errors.New("unexpected destination operation " + op)
		}
		return nil
	}
	q := Command{Node: a.id.NodeID, Operation: "move", Workload: workload, Destination: b.id.NodeID, Key: uuid.NewString()}
	var task tasks.Task
	waitFor(t, func() bool { return b.s.rpc(context.Background(), a.id.NodeID, "command", q, &task) == nil })
	select {
	case <-receiving:
	case <-time.After(10 * time.Second):
		t.Fatal("the move did not reach prepare")
	}
	for _, action := range []string{remoteReboot, remoteHalt, remoteUpdate} {
		got, err := x.send(t, action)
		if err != nil || got.Accepted || !strings.Contains(got.Message, "a move or another workload change is in progress here") {
			close(release)
			t.Fatalf("%s while the move receives its data: %+v %v", action, got, err)
		}
	}
	close(release)
	waitFor(t, func() bool {
		return started.Load() == 1 && b.s.ledger().MayStart(workload) && !a.s.ledger().MayStart(workload)
	})
	waitFor(t, func() bool { phase, _, _, _ := b.s.ledger().Status(workload); return phase == "owner" })
	entries, err := os.ReadDir(filepath.Join(b.s.Config.PoolMountPath(), ".mos-nodecontrol", "transfers"))
	must(t, err)
	receipt := false
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".incoming") {
			t.Fatal("the received archive was kept after its receipt")
		}
		receipt = receipt || strings.HasSuffix(e.Name(), ".prepared")
	}
	if !receipt {
		t.Fatal("no receipt after the move, so this test proves nothing")
	}
	got, err := x.send(t, remoteReboot)
	if err != nil || !got.Accepted {
		t.Fatalf("restart after the move: %+v %v\n%s", got, err, x.records())
	}
	x.idle(t)
	if !contains(x.mos.seen(), "POST /api/v1/system/power/reboot {}") {
		t.Fatalf("not handed to MOS: %v\n%s", x.mos.seen(), x.records())
	}
}

// MOS's update check can take long; a MOS backup that starts while it runs,
// after every other check passed, still stops the update (R-02).
func TestRemoteUpdateSeesABackupStartedDuringTheUpdateCheck(t *testing.T) {
	x := newRemoteBox(t)
	var checks atomic.Int32
	x.mu.Lock()
	x.onCheck = func() {
		if checks.Add(1) == 2 { // the check after the wait
			x.mu.Lock()
			x.lxc = `[{"name":"guest","state":"RUNNING","active_operation":"backup"}]`
			x.mu.Unlock()
		}
	}
	x.mu.Unlock()
	got, err := x.send(t, remoteUpdate)
	if err != nil || !got.Accepted {
		t.Fatalf("update: %+v %v", got, err)
	}
	x.idle(t)
	if checks.Load() != 2 {
		t.Fatalf("update checks: %d", checks.Load())
	}
	if contains(x.mos.seen(), `POST /api/v1/mos/plugins/update {"plugin":"nodecontrol"}`) || !strings.Contains(x.records(), "update not carried out: MOS is running a backup of container guest") {
		t.Fatalf("updated although a backup started:\n%v\n%s", x.mos.seen(), x.records())
	}
}
