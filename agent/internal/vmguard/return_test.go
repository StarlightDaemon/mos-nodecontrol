package vmguard

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/google/uuid"
)

func TestStoppedReturnPreservesOriginalAndNewWrites(t *testing.T) {
	x := newStaging(t)
	r := x.verified(t)
	ready, err := x.prepare(t, r)
	must(t, err)
	dst := x.inspectFinal(t, ready)
	g, err := x.handover(t.Context(), x.offer)
	must(t, err)
	must(t, x.slot.AcceptStopped(t.Context(), x.receiver, x.owner.Node, x.intent, r, exclusive{a: x.dst.a}, g))

	run, err := dst.ReserveStart()
	must(t, err)
	must(t, dst.Recheck(run))
	update(t, x.dst.d.disk, 256, "written on second owner")
	must(t, dst.FinishRun(run, func(migration.VMRun) error { return nil }))

	back := pair{src: x.dst, dst: x.src, owner: x.receiver, receiver: x.owner, approved: ready, guard: dst,
		intent: migration.Grant{VM: true, KeepStopped: true, Epoch: 3, Workload: x.intent.Workload, Source: x.receiver.Node,
			Destination: x.owner.Node, Transaction: uuid.NewString()}}
	back.dst.a.RelativeDisk = filepath.Join(filepath.Dir(x.src.a.RelativeDisk), "return.raw")
	back.dst.d = parsed(t, strings.Replace(layout, "root.raw", "return.raw", 1))
	back.dst.d.disk = filepath.Join(back.dst.a.Pool, back.dst.a.RelativeDisk)
	offer, data := back.seal(t)
	y := staging{back, back.vacantSlot(t), offer, data}
	incoming := y.verified(t)
	prior := Retained{x.src.d, x.src.a, x.approved, g}
	prepare := func(old Retained) (Registration, error) {
		t.Helper()
		return y.slot.PrepareReturn(t.Context(), y.receiver, y.owner.Node, y.intent, incoming, exclusive{a: y.dst.a}, old)
	}
	reject := func(old Retained) {
		t.Helper()
		if got, err := prepare(old); err == nil || got != (Registration{}) {
			t.Fatal("accepted stale return")
		}
		if _, err := os.Lstat(y.dst.d.disk); !os.IsNotExist(err) {
			t.Fatal("installed before authorization")
		}
	}
	reject(prior)
	must(t, x.guard.ConfirmActivation(g))
	for _, alter := range []func(*Retained){
		func(v *Retained) { v.Grant.Digest = strings.Repeat("a", 64) },
		func(v *Retained) { v.Grant.Transaction = uuid.NewString() },
		func(v *Retained) { v.Registration = ready },
		func(v *Retained) { v.Definition = y.dst.d },
		func(v *Retained) { v.Approval.RuntimeUID++ },
	} {
		changed := prior
		alter(&changed)
		reject(changed)
	}
	busy := holdWriting(t, x.src.d.disk)
	reject(prior)
	must(t, busy.Close())
	if _, err := y.prepare(t, incoming); err == nil {
		t.Fatal("ordinary preparation replaced a retained registration")
	}
	reg, err := prepare(prior)
	must(t, err)
	y.slot, incoming, err = y.recover(t)
	must(t, err)
	replay, err := prepare(prior)
	must(t, err)
	must(t, reg.Check(replay))
	original, err := os.ReadFile(x.src.d.disk)
	must(t, err)
	latest, err := os.ReadFile(y.dst.d.disk)
	must(t, err)
	if !bytes.Equal(original, x.data) || !bytes.Equal(latest, y.data) || bytes.Equal(latest, original) || !bytes.HasPrefix(latest[256:], []byte("written on second owner")) {
		t.Fatal("return lost data or modified the retained file")
	}
	returned, err := reg.Guard(y.receiver, y.intent.Workload, y.dst.read(t))
	must(t, err)
	for _, v := range []migration.VMGuard{x.guard, dst, returned} {
		if _, err := v.ReserveStart(); err == nil {
			t.Fatal("started during return")
		}
	}
	g2, err := y.handover(t.Context(), offer)
	must(t, err)
	must(t, y.slot.AcceptStopped(t.Context(), y.receiver, y.owner.Node, y.intent, incoming, exclusive{a: y.dst.a}, g2))
	must(t, dst.ConfirmActivation(g2))
	if _, err := prepare(prior); err == nil {
		t.Fatal("replayed prepare against current owner")
	}
	for _, v := range []migration.VMGuard{x.guard, dst} {
		if _, err := v.ReserveStart(); err == nil {
			t.Fatal("old registration could start")
		}
	}
	run, err = returned.ReserveStart()
	must(t, err)
	if run.Epoch != 3 {
		t.Fatal("wrong owner generation")
	}
	must(t, returned.FinishRun(run, func(migration.VMRun) error { return nil }))
}

func TestLateDestinationChangeBlocksAcceptance(t *testing.T) {
	x := newStaging(t)
	r := x.verified(t)
	ready, err := x.prepare(t, r)
	must(t, err)
	dst := x.inspectFinal(t, ready)
	g, err := x.handover(t.Context(), x.offer)
	must(t, err)
	accept := func(peer string, grant migration.Grant, native NativeExclusion) {
		t.Helper()
		if x.slot.AcceptStopped(t.Context(), x.receiver, peer, x.intent, r, native, grant) == nil {
			t.Fatal("unsafe acceptance")
		}
		for _, v := range []migration.VMGuard{x.guard, dst} {
			if _, err := v.ReserveStart(); err == nil {
				t.Fatal("guest could start after refusal")
			}
		}
	}
	changed := g
	changed.Transaction = uuid.NewString()
	allowed := exclusive{a: x.dst.a}
	accept(x.owner.Node, g, nil)
	accept(x.receiver.Node, g, allowed)
	accept(x.owner.Node, changed, allowed)
	update(t, x.dst.d.disk, 81, "unverified")
	accept(x.owner.Node, g, allowed)
	if _, err := x.prepare(t, r); err == nil {
		t.Fatal("idempotent retry skipped disk verification")
	}
}
