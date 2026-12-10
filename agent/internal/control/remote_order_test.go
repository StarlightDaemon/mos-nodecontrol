package control

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A move to this server that starts while MOS answers the last busy check
// is still seen: the runtime lock is tested after MOS's container list
// (CANDFIX round 3).
func TestRemoteActionSeesAMoveThatStartsDuringTheLastCheck(t *testing.T) {
	x := newRemoteBox(t)
	x.b.s.remote.wait = 300 * time.Millisecond
	var armed atomic.Bool
	var reads atomic.Int32
	var held atomic.Bool
	x.mu.Lock()
	x.onList = func() {
		// After the answer, a restart reads MOS's container list three
		// times: the busy check, the workload count, and the last busy
		// check. The move begins during the last one, after the lock was
		// first tested.
		if armed.Load() && reads.Add(1) == 3 && x.b.s.runtimeMu.TryLock() {
			held.Store(true)
		}
	}
	x.mu.Unlock()
	got, err := x.send(t, remoteReboot)
	if err != nil || !got.Accepted {
		t.Fatalf("restart: %+v %v", got, err)
	}
	armed.Store(true)
	x.idle(t)
	if held.Load() {
		x.b.s.runtimeMu.Unlock()
	} else {
		t.Fatalf("the move never began; MOS's list was read %d times", reads.Load())
	}
	if len(x.mos.seen()) != 0 || !strings.Contains(x.records(), "restart not carried out: a move or another workload change is in progress here") {
		t.Fatalf("restarted although a move began:\n%v\n%s", x.mos.seen(), x.records())
	}
}

// The setting and the workload-controls lock are read again after MOS's
// update check, which can take long (CANDFIX round 3).
func TestRemoteUpdateSeesASettingChangedDuringTheUpdateCheck(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(x *remoteBox)
		want   string
	}{
		{"turned off", func(x *remoteBox) { must(t, x.b.s.saveRemote(RemoteAllowed{})) },
			"update not carried out: this server takes no update of MOS NodeControl from linked servers"},
		{"controls locked", func(x *remoteBox) { x.b.s.Write.Forget() },
			"update not carried out: workload controls are off on this server"},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := newRemoteBox(t)
			var checks atomic.Int32
			x.mu.Lock()
			x.onCheck = func() {
				if checks.Add(1) == 2 { // the check after the wait
					c.change(x)
				}
			}
			x.mu.Unlock()
			got, err := x.send(t, remoteUpdate)
			if err != nil || !got.Accepted {
				t.Fatalf("update: %+v %v", got, err)
			}
			x.idle(t)
			if checks.Load() != 2 || len(x.mos.seen()) != 0 || !strings.Contains(x.records(), c.want) {
				t.Fatalf("checks %d, MOS %v:\n%s", checks.Load(), x.mos.seen(), x.records())
			}
		})
	}
}
