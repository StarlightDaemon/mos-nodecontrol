package vmguard

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"golang.org/x/sys/unix"
)

type exclusive struct {
	a           Approval
	unavailable bool
}

func (x exclusive) WithStopped(ctx context.Context, a Approval, fn func() error) error {
	if a != x.a || x.unavailable || ctx.Err() != nil {
		return errors.New("unconfirmed native exclusion")
	}
	return fn()
}

func (x staging) verified(t *testing.T) Staged {
	t.Helper()
	r, err := x.receive(t.Context(), x.source(t, 0, len(x.data)))
	must(t, err)
	return r
}

func (x staging) prepare(t *testing.T, r Staged) (Registration, error) {
	t.Helper()
	return x.slot.PrepareStopped(t.Context(), x.receiver, x.owner.Node, x.intent, r, exclusive{a: x.dst.a})
}

func (x staging) recover(t *testing.T) (Slot, Staged, error) {
	t.Helper()
	return x.dst.d.recoverInstalled(t.Context(), x.dst.a, x.receiver.Node, x.owner.Node, x.intent, x.offer, x.dst.s)
}

func (x staging) inspectFinal(t *testing.T, r Registration) migration.VMGuard {
	t.Helper()
	fresh := x.dst.read(t)
	must(t, r.Check(fresh))
	data, err := os.ReadFile(x.dst.d.disk)
	must(t, err)
	if !bytes.Equal(data, x.data) {
		t.Fatal("different bytes")
	}
	retained, err := os.ReadFile(x.dst.d.disk + ".retained")
	must(t, err)
	if !bytes.HasPrefix(retained, []byte("retained")) {
		t.Fatal("retained data overwritten")
	}
	if _, err := os.Lstat(x.path()); !os.IsNotExist(err) {
		t.Fatal("temporary name left")
	}
	dst, err := r.Guard(x.receiver, x.intent.Workload, fresh)
	must(t, err)
	return dst
}

func TestInstallNeverStartsOrOverwrites(t *testing.T) {
	x := newStaging(t)
	r := x.verified(t)
	for _, native := range []NativeExclusion{nil, exclusive{}, exclusive{x.dst.a, true}} {
		if result, err := x.slot.PrepareStopped(t.Context(), x.receiver, x.owner.Node, x.intent, r, native); err == nil || result != (Registration{}) {
			t.Fatal("missing exclusion")
		}
		x.inactive(t)
	}
	ready, err := x.prepare(t, r)
	must(t, err)
	dst := x.inspectFinal(t, ready)
	if _, err := dst.ReserveStart(); err == nil {
		t.Fatal("prepared receiver started")
	}
	if _, err := x.guard.ReserveStart(); err == nil {
		t.Fatal("fenced source started")
	}
	x.slot, r, err = x.recover(t)
	must(t, err)
	again, err := x.prepare(t, r)
	must(t, err)
	must(t, ready.Check(again))
	g, err := x.handover(t.Context(), x.offer)
	must(t, err)
	if _, err := dst.ReserveStart(); err == nil {
		t.Fatal("started before acceptance")
	}
	if err := x.slot.AcceptStopped(t.Context(), x.receiver, x.receiver.Node, x.intent, r, exclusive{a: x.dst.a}, g); err == nil {
		t.Fatal("wrong grant sender")
	}
	must(t, x.slot.AcceptStopped(t.Context(), x.receiver, x.owner.Node, x.intent, r, exclusive{a: x.dst.a}, g))
	must(t, x.guard.ConfirmActivation(g))
	if _, err := x.guard.ReserveStart(); err == nil {
		t.Fatal("former owner started")
	}
	if run, err := dst.Outstanding(); err != nil || run != (migration.VMRun{}) {
		t.Fatal("automatic activation")
	}
	if _, err := x.prepare(t, r); err == nil {
		t.Fatal("reinstalled an owned disk")
	}
	run, err := dst.ReserveStart()
	must(t, err)
	must(t, dst.Recheck(run))
}

func interruptInstall(t *testing.T, x staging, r Staged, step string) {
	t.Helper()
	dir, err := x.slot.holdDirectory()
	must(t, err)
	defer dir.Close()
	loc, err := x.slot.locate(t.Context(), dir, x.offer)
	must(t, err)
	defer loc.close()
	partial := installer{ctx: t.Context(), slot: x.slot, staged: r, dir: dir, loc: loc}
	must(t, x.slot.checkReceipt(dir, r, true))
	if step == "receipt" {
		return
	}
	must(t, partial.place())
	if step == "rename" {
		return
	}
	must(t, partial.unmark())
	if step == "unmark" {
		return
	}
	must(t, partial.allowDisk())
}

func TestInstallRecoveryAfterEachDurabilityBoundary(t *testing.T) {
	for _, step := range []string{"receipt", "rename", "unmark", "acl"} {
		t.Run(step, func(t *testing.T) {
			x := newStaging(t)
			r := x.verified(t)
			interruptInstall(t, x, r, step)
			if _, err := x.guard.ReserveStart(); err == nil {
				t.Fatal("former owner started")
			}
			if entries, err := os.ReadDir(x.receiver.Dir); err != nil || len(entries) != 0 {
				t.Fatal("receipt created authority")
			}
			slot, again, err := x.recover(t)
			must(t, err)
			if again != r {
				t.Fatal("receipt changed during recovery")
			}
			x.slot = slot
			reg, err := x.prepare(t, again)
			must(t, err)
			dst := x.inspectFinal(t, reg)
			if _, err := dst.ReserveStart(); err == nil {
				t.Fatal("recovery granted execution")
			}
		})
	}
}

func TestRecoveryNeverAdoptsAnExistingDisk(t *testing.T) {
	for _, kind := range []string{"lost-receipt", "receipt-link", "mode", "changed-disk", "extra-xattr", "copied-disk", "changed-offer", "changed-account", "damaged-marker", "two-names"} {
		t.Run(kind, func(t *testing.T) {
			x := newStaging(t)
			r := x.verified(t)
			interruptInstall(t, x, r, "rename")
			path := x.dst.d.disk
			note := filepath.Join(filepath.Dir(path), receiptName(x.intent))
			switch kind {
			case "lost-receipt":
				must(t, os.Rename(note, note+".old"))
			case "receipt-link":
				must(t, os.Link(note, note+".link"))
			case "mode":
				must(t, os.Chmod(path, 0644))
			case "changed-disk":
				update(t, path, 1, "changed")
			case "extra-xattr":
				must(t, unix.Setxattr(path, "user.more", []byte("more"), 0))
			case "copied-disk":
				must(t, os.Rename(path, path+".old"))
				must(t, os.WriteFile(path, x.data, 0600))
			case "changed-offer":
				x.offer.Grant.Digest = ""
			case "changed-account":
				x.dst.a.RuntimeUID++
			case "damaged-marker":
				must(t, unix.Setxattr(path, marker, []byte("bad"), 0))
			case "two-names":
				must(t, os.WriteFile(x.path(), []byte("unexpected"), 0600))
			}
			if _, got, err := x.recover(t); err == nil || got != (Staged{}) {
				t.Fatal("recovered an unverified disk")
			}
			if kind != "changed-offer" && kind != "changed-account" {
				if _, err := x.prepare(t, r); err == nil {
					t.Fatal("stale local receipt was sufficient")
				}
			}
			if _, err := x.guard.ReserveStart(); err == nil {
				t.Fatal("released after failure")
			}
		})
	}
}
