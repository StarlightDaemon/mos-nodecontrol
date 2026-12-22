package migration

import (
	"github.com/google/uuid"
	"testing"
)

func TestProtectedVMOwnership(t *testing.T) {
	src, dst, g := vmMove(t)
	g.ProtectedVM = true
	if !g.Protected() || !g.intent().ValidVMIntent() {
		t.Fatal("invalid protected intent")
	}
	for _, tc := range []string{"lxc", "compose", "container", "running"} {
		t.Run(tc, func(t *testing.T) {
			h := g
			switch tc {
			case "lxc":
				h.ProtectedLXC = true
			case "compose":
				h.ProtectedCompose = true
			case "container":
				h.VM = false
			case "running":
				h.KeepStopped = false
			}
			if h.valid() || h.intent().ValidVMIntent() || src.accepts(h) {
				t.Fatal("wrong workload kind")
			}
		})
	}
	must(t, src.Adopt())
	must(t, src.CheckStoppedIntent(g.intent()))
	must(t, src.FenceInactive(g.intent(), diskOK))
	check := func(v VMGuard) {
		t.Helper()
		a, err := v.ledger.readRecord(v.id)
		must(t, err)
		if a.Version != 8 || !a.Transfer.ProtectedVM {
			t.Fatal("lost protected receipt")
		}
		bad := a
		bad.Transfer.ProtectedVM = false
		if bad.validFor(v.ledger.Node, v.id) {
			t.Fatal("removed protection bit")
		}
		for _, old := range []int{1, 2, 3, 4, 5, 6, 7} {
			bad = a
			bad.Version = old
			if bad.validFor(v.ledger.Node, v.id) {
				t.Fatal("old record version accepted")
			}
		}
	}
	check(src)
	must(t, dst.Prepare(g, &fakeRuntime{}))
	check(dst)
	_, err := src.Relinquish(g.Destination, g, diskOK)
	must(t, err)
	must(t, dst.Accept(g.Source, g, diskOK))
	must(t, src.ConfirmActivation(g))
	check(src)
	check(dst)
	back := g.intent()
	back.Source, back.Destination = g.Destination, g.Source
	back.Epoch++
	back.Transaction = uuid.NewString()
	back.ProtectedVM = false
	never := func() error { t.Fatal("called before prior protection checked"); return nil }
	rt := &fakeRuntime{}
	if dst.CheckStoppedIntent(back) == nil || dst.FenceInactive(back, never) == nil || dst.Fence(back, rt) == nil || rt.quarantined {
		t.Fatal("downgraded the return")
	}
	check(dst)
	back.ProtectedVM = true
	must(t, dst.CheckStoppedIntent(back))
	must(t, dst.FenceInactive(back, diskOK))
	check(dst)
	refuseVMStart(t, src)
	refuseVMStart(t, dst)
}
