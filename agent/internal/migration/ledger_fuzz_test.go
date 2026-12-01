package migration

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

// Exercise the disk-backed ledger with reordered protocol messages, stale
// grants, restarts and native-operation failures. Only source-issued grants
// enter the delivery queue, matching the authenticated peer protocol.
func FuzzLedgerRecovery(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4, 128, 129, 130, 131, 132, 7})
	f.Add([]byte{16, 5, 0, 17, 1, 2, 5, 3, 7, 6, 4})
	f.Fuzz(func(t *testing.T, schedule []byte) {
		if len(schedule) > 64 {
			return
		}
		nodes := [2]Ledger{newLedger(t), newLedger(t)}
		workload := uuid.NewString()
		if err := nodes[0].Adopt(workload); err != nil {
			t.Fatal(err)
		}
		var epochs [2]uint64
		var issued []Grant
		for step, event := range schedule {
			side := int(event >> 7)
			source, dest := nodes[side], nodes[1-side]
			phase, epoch, g, err := source.Status(workload)
			if err != nil {
				t.Fatal(err)
			}
			if phase == "owner" {
				g = Grant{Transaction: uuid.NewString(), Workload: workload, Source: source.Node,
					Destination: dest.Node, Epoch: epoch + 1}
			}
			g.Digest = strings.Repeat("17", 32)
			runtime := &fakeRuntime{fail: event&16 != 0}
			switch event & 7 {
			case 0:
				_ = source.Fence(g, runtime)
			case 1:
				if phase == "fenced" {
					_ = dest.Prepare(g, runtime)
				}
			case 2:
				other, _, prepared, err := dest.Status(workload)
				if err != nil {
					t.Fatal(err)
				}
				if other == "prepared" && prepared == g {
					if sent, err := source.Relinquish(dest.Node, g); err == nil {
						issued = append(issued, sent)
					}
				}
			case 3, 7:
				if len(issued) > 0 {
					index := len(issued) - 1
					if event&7 == 7 {
						index = int(event>>3) % len(issued)
					}
					sent := issued[index]
					_ = dest.Accept(sent.Source, sent)
				}
			case 4:
				other, _, received, err := dest.Status(workload)
				if err != nil {
					t.Fatal(err)
				}
				if other == "owner" && received == g {
					_ = source.ConfirmActivation(g)
				}
			case 5:
				nodes[side] = Ledger{Dir: source.Dir, Node: source.Node}
			case 6:
				if len(issued) > 0 && dest.Accept(dest.Node, issued[len(issued)-1]) == nil {
					t.Fatal("accepted grant from wrong node")
				}
			}
			if nodes[0].MayStart(workload) && nodes[1].MayStart(workload) {
				t.Fatalf("two execution owners at step %d", step)
			}
			for i, node := range nodes {
				_, current, _, err := node.Status(workload)
				if err != nil || current < epochs[i] {
					t.Fatalf("epoch regression at step %d: %d, %v", step, current, err)
				}
				epochs[i] = current
			}
		}
	})
}
