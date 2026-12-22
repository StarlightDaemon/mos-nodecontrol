package vmguard

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

func fixtureDisk(t *testing.T, f fixture) LiveDisk {
	t.Helper()
	return LiveDisk{f.d, f.a, f.read(t)}
}

func liveFixtures(t *testing.T) (pair, LiveDisk, migration.LivePlan, migration.LiveOffer, migration.VMWatch) {
	t.Helper()
	return liveStorageFixtures(t, false, false)
}

func liveStorageFixtures(t *testing.T, source, destination bool) (pair, LiveDisk, migration.LivePlan, migration.LiveOffer, migration.VMWatch) {
	t.Helper()
	left, right := newFixture(t), newFixture(t)
	if source {
		left.encrypted()
	}
	if destination {
		right.encrypted()
	}
	x := pairOn(t, left, right)
	rawFile(t, x.dst.d.disk, x.dst.a)
	dst := fixtureDisk(t, x.dst)
	shape, err := x.src.d.LiveLayout(x.src.a)
	must(t, err)
	plan := migration.LivePlan{Transaction: x.intent.Transaction, Workload: x.intent.Workload, Source: x.owner.Node, Destination: x.receiver.Node, Epoch: 2, Layout: shape, Bytes: x.src.a.Bytes, Review: [32]byte{7}}
	plan.SourceEncrypted, plan.DestinationEncrypted = source, destination
	native := [32]byte{11}
	must(t, x.guard.PrepareNative(native, verifiedReplica))
	must(t, x.guard.AdmitNative(native, verifiedReplica))
	w, err := x.guard.WatchNative(native)
	must(t, err)
	offer, err := w.OfferLive(plan, verifiedReplica)
	must(t, err)
	return x, dst, plan, offer, w
}

func verifiedReplica() error { return nil }

func TestLiveReplicaRefusesExistingDataAndFileSubstitution(t *testing.T) {
	for _, edit := range []string{"busy", "data", "alias", "replacement", "link", "permissions", "metadata", "withdrawn", "exclusion", "old-approval", "interrupted", "unchanged"} {
		t.Run(edit, func(t *testing.T) {
			x, d, p, o, _ := liveFixtures(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			path := d.Definition.disk
			switch edit {
			case "busy":
				f, err := os.Open(path)
				must(t, err)
				defer f.Close()
				must(t, unix.Flock(int(f.Fd()), unix.LOCK_SH|unix.LOCK_NB))
			case "data":
				update(t, path, int64(p.Bytes)-4, "last")
			case "alias":
				must(t, os.Link(path, path+".old"))
			case "replacement":
				must(t, os.Rename(path, path+".old"))
				rawFile(t, path, d.Approval)
			case "link":
				must(t, os.Rename(path, path+".old"))
				must(t, os.Symlink(path+".old", path))
			case "permissions":
				must(t, os.Chmod(path, 0666))
			case "metadata":
				must(t, unix.Setxattr(path, "user.marker", []byte{1}, 0))
			case "withdrawn":
				d.Registration = Registration{}
			case "old-approval":
				d.Approval.RuntimeUID++
			case "interrupted":
				cancel()
			}
			slot, err := d.reserveReplica(ctx, x.dst.s, x.receiver, x.owner.Node, o, p, exclusive{a: d.Approval, unavailable: edit == "exclusion"}, nil, migration.LiveRunning{})
			if edit != "unchanged" {
				if err == nil || slot != (migration.LiveSlot{}) {
					t.Fatal("unexpected replica reservation")
				}
				return
			}
			must(t, err)
			if slot == (migration.LiveSlot{}) {
				t.Fatal("missing slot")
			}
			raw, _ := json.Marshal(d)
			if line := fmt.Sprintf("%s %v %#v", raw, d, d); strings.Contains(line, d.Approval.Name) || strings.Contains(line, d.Approval.Pool) {
				t.Fatal("disk details exposed")
			}
			update(t, path, 0, "changed")
			if _, err = d.reserveReplica(ctx, x.dst.s, x.receiver, x.owner.Node, o, p, exclusive{a: d.Approval}, nil, migration.LiveRunning{}); err == nil {
				t.Fatal("claimed a nonempty retry")
			}
		})
	}
}

func TestLiveReturnPinsFreshAndRetainedFiles(t *testing.T) {
	checkLiveReturn(t, false)
}

func checkLiveReturn(t *testing.T, encrypted bool) {
	t.Helper()
	x, d, p, offer, watch := liveStorageFixtures(t, encrypted, encrypted)
	ctx := t.Context()
	target, err := d.Registration.Guard(x.receiver, p.Workload, x.dst.read(t))
	must(t, err)
	slot, err := d.reserveReplica(ctx, x.dst.s, x.receiver, p.Source, offer, p, exclusive{a: d.Approval}, nil, migration.LiveRunning{})
	must(t, err)
	// Simulate the native process and copy only inside the isolated fixture.
	native := [32]byte{33}
	image := [32]byte{44}
	var request migration.LiveStream
	must(t, x.guard.StartLiveCopy(p.Destination, slot, verifiedReplica, func(s migration.LiveStream) error { request = s; return nil }))
	must(t, target.AdmitIncoming(p.Source, request, native, verifiedReplica))
	update(t, x.dst.d.disk, 0, "replicated")
	paused, err := target.CommitPause(slot, native, image, verifiedReplica)
	must(t, err)
	must(t, watch.RecordExit(verifiedReplica))
	g, err := x.guard.RelinquishLive(p.Destination, paused, image, verifiedReplica)
	must(t, err)
	must(t, target.AcceptLive(p.Source, g, native, verifiedReplica))
	must(t, target.ResumeLive(g, native, verifiedReplica, verifiedReplica))
	active, err := target.VerifyLiveRunning(g, native, verifiedReplica)
	must(t, err)
	must(t, x.guard.ConfirmLive(p.Destination, active))
	before, err := os.ReadFile(x.src.d.disk)
	must(t, err)
	old := fixtureDisk(t, x.src)
	back := migration.LivePlan{Source: p.Destination, Destination: p.Source, Transaction: uuid.NewString(), Workload: p.Workload, Epoch: 3, Review: [32]byte{17}, Layout: p.Layout, Bytes: p.Bytes, Previous: active.Previous()}
	back.SourceEncrypted, back.DestinationEncrypted = encrypted, encrypted
	w, err := target.WatchNative(native)
	must(t, err)
	returnOffer, err := w.OfferLive(back, verifiedReplica)
	must(t, err)
	fresh := x.src
	fresh.a.RelativeDisk = filepath.Join(filepath.Dir(fresh.a.RelativeDisk), "new.raw")
	fresh.d = parsed(t, strings.Replace(layout, "root.raw", "new.raw", 1))
	fresh.d.disk = filepath.Join(fresh.a.Pool, fresh.a.RelativeDisk)
	reserve := func(replica LiveDisk, retained *LiveDisk) error {
		_, e := replica.reserveReplica(ctx, fresh.s, x.owner, back.Source, returnOffer, back, exclusive{a: replica.Approval}, retained, active)
		return e
	}
	if reserve(old, &old) == nil {
		t.Fatal("retained path reused")
	}
	rawFile(t, fresh.d.disk, fresh.a)
	replica := fixtureDisk(t, fresh)
	if reserve(replica, nil) == nil {
		t.Fatal("missing retained disk")
	}
	writer, err := os.OpenFile(x.src.d.disk, os.O_WRONLY, 0)
	must(t, err)
	if reserve(replica, &old) == nil {
		t.Fatal("retained disk has an independent writer")
	}
	must(t, writer.Close())
	checked := false
	err = replica.withReplica(ctx, fresh.s, x.owner, back, exclusive{a: replica.Approval}, &old, active,
		func(_, _ migration.VMGuard, check func() error) error {
			checked = true
			requestConflictingWriter(t, x.src.d.disk)
			return check()
		})
	if !checked || err == nil {
		t.Fatal("missed a writer arriving at the retained disk")
	}
	must(t, os.Rename(x.src.d.disk, x.src.d.disk+".original"))
	must(t, os.Link(fresh.d.disk, x.src.d.disk))
	if reserve(replica, &old) == nil {
		t.Fatal("hard linked target")
	}
	must(t, os.Remove(x.src.d.disk))
	rawFile(t, x.src.d.disk, x.src.a)
	if reserve(replica, &old) == nil {
		t.Fatal("replacement source")
	}
	must(t, os.Rename(x.src.d.disk+".original", x.src.d.disk))
	must(t, reserve(replica, &old))
	must(t, reserve(replica, &old))
	after, err := os.ReadFile(x.src.d.disk)
	must(t, err)
	if !bytes.Equal(before, after) {
		t.Fatal("retained data changed")
	}
}

func TestProtectedLiveReplicaReturn(t *testing.T) {
	checkLiveReturn(t, true)
}

func TestProtectedLiveStorage(t *testing.T) {
	for _, tc := range []string{"upgrade", "protected", "direct-destination", "unknown", "approval", "changed"} {
		t.Run(tc, func(t *testing.T) {
			x, d, p, o, _ := liveStorageFixtures(t, tc != "upgrade", true)
			sys := x.dst.s
			switch tc {
			case "direct-destination":
				d.Approval.Encrypted = false
				sys.protection = simulatedBacking(mos.DirectDevice)
			case "unknown":
				sys.protection = simulatedBacking(mos.UnknownProtection)
			case "approval":
				p.SourceEncrypted = false
			case "changed":
				calls := 0
				sys.protection = func(context.Context, string, string, *os.File) mos.Protection {
					calls++
					if calls > 1 {
						return mos.DirectDevice
					}
					return mos.ActiveLUKS2
				}
			}
			slot, err := d.reserveReplica(t.Context(), sys, x.receiver, x.owner.Node, o, p, exclusive{a: d.Approval}, nil, migration.LiveRunning{})
			ok := tc == "protected" || tc == "upgrade"
			if (err == nil) != ok || (slot != (migration.LiveSlot{})) != ok {
				t.Fatal("unexpected permission", err)
			}
			phase, _, _, e := x.receiver.Inspect(x.intent.Workload)
			if e != nil || !ok && phase != "" {
				t.Fatal("unapproved receiver")
			}
			if ok {
				sys.protection = simulatedBacking(mos.UnknownProtection)
				if _, err = d.reserveReplica(t.Context(), sys, x.receiver, x.owner.Node, o, p, exclusive{a: d.Approval}, nil, migration.LiveRunning{}); err == nil {
					t.Fatal("stale reservation reused")
				}
			}
		})
	}
}

// Exercise the lower-level ledger with prearranged test plans. Production
// reservations go through LiveReceiver and the exact reviewed order.
func (d LiveDisk) reserveReplica(ctx context.Context, sys localSystem, l migration.Ledger, source string, offer migration.LiveOffer, plan migration.LivePlan, native NativeExclusion, old *LiveDisk, previous migration.LiveRunning) (migration.LiveSlot, error) {
	if source != plan.Source {
		return migration.LiveSlot{}, ErrRegistration
	}
	var slot migration.LiveSlot
	err := d.withReplica(ctx, sys, l, plan, native, old, previous, func(target, prior migration.VMGuard, check func() error) error {
		var err error
		if old == nil {
			slot, err = target.ReserveLive(source, offer, plan, check)
		} else {
			slot, err = target.ReserveLiveReturn(prior, previous, source, offer, plan, check)
		}
		return err
	})
	if err != nil || slot == (migration.LiveSlot{}) {
		return migration.LiveSlot{}, ErrRegistration
	}
	return slot, nil
}
