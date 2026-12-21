package migration

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestVMHandoverLocksBothVerifications(t *testing.T) {
	src, dst, g := vmMove(t)
	rt := &fakeRuntime{}
	must(t, src.Adopt())
	must(t, src.Fence(g, rt))
	must(t, dst.Prepare(g, rt))
	changed := errors.New("evidence changed")
	for _, fn := range []func() error{nil, func() error {
		refuseVMStart(t, src)
		if src.WithFenced(g.intent(), diskOK) == nil {
			t.Fatal("ledger not locked")
		}
		return changed
	}} {
		if grant, err := src.Relinquish(g.Destination, g, fn); err == nil || grant != (Grant{}) {
			t.Fatal("released unverified source")
		}
		must(t, src.WithFenced(g.intent(), diskOK))
	}
	if _, err := src.ledger.Relinquish(g.Destination, g); err == nil {
		t.Fatal("container release crossed into VM")
	}
	grant, err := src.Relinquish(g.Destination, g, diskOK)
	must(t, err)
	again, err := src.Relinquish(g.Destination, g, func() error { t.Fatal("reverified an already committed grant"); return nil })
	must(t, err)
	if grant != g || again != g {
		t.Fatal("different grant")
	}
	if dst.ledger.Accept(g.Source, g) == nil {
		t.Fatal("container acceptance crossed into VM")
	}
	for _, fn := range []func() error{nil, func() error {
		refuseVMStart(t, dst)
		if _, err := dst.Outstanding(); err == nil {
			t.Fatal("unlocked destination")
		}
		return changed
	}} {
		if dst.Accept(g.Source, g, fn) == nil {
			t.Fatal("accepted unverified disk")
		}
		refuseVMStart(t, dst)
		refuseVMStart(t, src)
	}
	must(t, dst.Accept(g.Source, g, diskOK))
	run := startVM(t, dst)
	if dst.Accept(g.Source, g, func() error { t.Fatal("read active disk"); return nil }) == nil {
		t.Fatal("revalidated a running disk")
	}
	must(t, dst.FinishRun(run, func(VMRun) error { return nil }))
}

func TestVMReturnRequiresPriorAcknowledgedBinding(t *testing.T) {
	old, sender, prior := vmMove(t)
	fresh := testVM(t, old.ledger, old.id, 3)
	next := prior
	next.Source, next.Destination = prior.Destination, prior.Source
	next.Epoch++
	next.Transaction = uuid.NewString()
	next.Digest = strings.Repeat("ef", 32)
	reject := func(v, previous VMGuard, prev, g Grant) {
		t.Helper()
		rt := &fakeRuntime{}
		if v.PrepareReturn(previous, prev, g, rt) == nil || rt.prepared {
			t.Fatal("unsafe return")
		}
	}
	reject(fresh, old, prior, next)
	if files, err := os.ReadDir(old.ledger.Dir); err != nil || len(files) != 0 {
		t.Fatal("enrolled on a missing ledger")
	}
	must(t, old.Adopt())
	reject(fresh, old, prior, next)
	must(t, old.Fence(prior, &fakeRuntime{}))
	reject(fresh, old, prior, next)
	_, err := old.Relinquish(prior.Destination, prior, diskOK)
	must(t, err)
	reject(fresh, old, prior, next)
	must(t, old.ConfirmActivation(prior))
	reject(fresh, sender, prior, next)
	reject(fresh, fresh, prior, next)
	reject(fresh, testVM(t, old.ledger, old.id, 5), prior, next)
	reject(fresh, testVM(t, newLedger(t), old.id, 1), prior, next)
	for _, alter := range []func(*Grant){
		func(g *Grant) { g.Epoch++ }, func(g *Grant) { g.Source = uuid.NewString() },
		func(g *Grant) { g.Destination = uuid.NewString() }, func(g *Grant) { g.Transaction = prior.Transaction },
		func(g *Grant) { g.Workload = uuid.NewString() }, func(g *Grant) { g.KeepStopped = false },
	} {
		bad := next
		alter(&bad)
		reject(fresh, old, prior, bad)
	}
	wrong := prior
	wrong.Digest = strings.Repeat("bc", 32)
	reject(fresh, old, wrong, next)
	if old.Prepare(next, &fakeRuntime{}) == nil || fresh.Prepare(next, &fakeRuntime{}) == nil {
		t.Fatal("unreviewed rebind")
	}
	if fresh.PrepareReturn(old, prior, next, &fakeRuntime{fail: true}) == nil {
		t.Fatal("failed install committed")
	}
	must(t, old.ConfirmActivation(prior))
	must(t, fresh.PrepareReturn(old, prior, next, &fakeRuntime{}))
	must(t, fresh.PrepareReturn(old, prior, next, &fakeRuntime{fail: true}))
	reject(fresh, old, wrong, next)
	reject(fresh, testVM(t, old.ledger, old.id, 4), prior, next)
	if fresh.Prepare(next, &fakeRuntime{}) == nil {
		t.Fatal("detached return replay from its prior grant")
	}
	refuseVMStart(t, old)
	refuseVMStart(t, fresh)
	must(t, fresh.Accept(next.Source, next, diskOK))
	reject(fresh, old, prior, next)
	startVM(t, fresh)
	refuseVMStart(t, old)
}
