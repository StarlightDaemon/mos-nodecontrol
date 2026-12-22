package vmguard

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
)

func TestStoppedRouteResumesPrivatePartialDisk(t *testing.T) {
	for _, change := range []string{"intact", "corrupt", "revoke", "changed-source"} {
		t.Run(change, func(t *testing.T) {
			x := newRoute(t)
			x.interrupt(t, false, 400000)
			x.positions(t, "fenced", "")
			partial, err := os.ReadFile(x.path())
			must(t, err)
			if len(partial) < 200000 || len(partial) > 400000 || !bytes.Equal(partial, x.data[:len(partial)]) {
				t.Fatalf("unexpected retained prefix length %d", len(partial))
			}
			if _, err := os.Lstat(x.dst.d.disk); !os.IsNotExist(err) {
				t.Fatal("partial was installed")
			}
			switch change {
			case "corrupt":
				update(t, x.path(), 89, "local write")
				x.run(t, false)
				x.positions(t, "fenced", "")
				st, err := os.Stat(x.path())
				must(t, err)
				if st.Size() != 0 {
					t.Fatal("invalid prefix reused")
				}
				x.run(t, true)
			case "revoke":
				must(t, federation.SuspendRemote(x.send.StateDir))
				x.run(t, false)
				fresh := allowMove(t, x.send.StateDir, x.send.Access.NodeID)
				x.run(t, false)
				x.positions(t, "fenced", "")
				x.send.Access = fresh
				x.run(t, true)
			case "changed-source":
				update(t, x.src.d.disk, 23, "later change")
				x.run(t, false)
				x.positions(t, "fenced", "")
				same, err := os.ReadFile(x.path())
				must(t, err)
				if !bytes.Equal(partial, same) {
					t.Fatal("stale offer reused")
				}
				return
			default:
				if x.run(t, true) >= len(x.data)-len(partial)/2 {
					t.Fatal("restarted disk instead of resuming")
				}
			}
			x.positions(t, "transferred", "owner")
			got, err := os.ReadFile(x.dst.d.disk)
			must(t, err)
			if !bytes.Equal(got, x.data) {
				t.Fatal("corrupt destination")
			}
		})
	}
}

// Simulate loss of authority immediately after a durable step and before
// the corresponding reply. The blocked write closes the wire on both ends.
func pauseAt(l migration.Ledger, phase string) func(context.Context, DiskOffer) error {
	return func(ctx context.Context, offer DiskOffer) error {
		current, _, err := l.Observation(offer.Grant.Workload)
		if err != nil || current == phase {
			return errors.New("private placement failure")
		}
		return ctx.Err()
	}
}

func TestStoppedRouteRecoversWithoutCopyAfterEachDurableStep(t *testing.T) {
	for _, test := range []struct {
		at, source, dest string
		sender           bool
	}{
		{"prepared", "fenced", "prepared", false},
		{"relinquished", "relinquished", "prepared", true},
		{"owner", "relinquished", "owner", false},
		{"transferred", "transferred", "owner", true},
	} {
		t.Run(test.at, func(t *testing.T) {
			x := newRoute(t)
			stopped := x
			if test.sender {
				stopped.send.Current = pauseAt(x.owner, test.at)
			} else {
				stopped.receiveReview.Current = pauseAt(x.receiver, test.at)
			}
			stopped.run(t, false)
			x.positions(t, test.source, test.dest)
			fresh := x.dst.read(t)
			dst := x.inspectFinal(t, fresh)
			if test.dest == "prepared" {
				if _, err := dst.ReserveStart(); err == nil {
					t.Fatal("uncommitted destination start")
				}
			}
			slot, _, err := x.recover(t)
			must(t, err)
			x.target.Slot = slot
			if x.run(t, true) > len(x.data)/2 {
				t.Fatal("second copy on recovery")
			}
			x.positions(t, "transferred", "owner")
			_, err = dst.ReserveStart()
			must(t, err)
		})
	}
}

func TestStoppedRouteRefusesDamagedRecovery(t *testing.T) {
	for _, change := range []string{"receipt", "disk", "ledger", "access", "native"} {
		t.Run(change, func(t *testing.T) {
			x := newRoute(t)
			paused := x
			paused.send.Current = pauseAt(x.owner, "relinquished")
			paused.run(t, false)
			x.positions(t, "relinquished", "prepared")
			switch change {
			case "receipt":
				update(t, filepath.Join(filepath.Dir(x.dst.d.disk), receiptName(x.offer.Grant)), 0, "not-a-receipt")
			case "disk":
				update(t, x.dst.d.disk, 81, "late write")
			case "ledger":
				path := filepath.Join(x.receiver.Dir, x.intent.Workload+".json")
				must(t, os.Rename(path, path+".before"))
			case "access":
				must(t, federation.SuspendRemote(x.receiveReview.StateDir))
			case "native":
				x.receiving = exclusive{x.dst.a, true}
			}
			x.run(t, false)
			if _, err := x.guard.ReserveStart(); err == nil {
				t.Fatal("former owner could start")
			}
			if change != "ledger" {
				x.positions(t, "relinquished", "prepared")
			}
		})
	}
}
