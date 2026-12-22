package vmguard

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/google/uuid"
)

type reviewedPeers struct {
	x      *observationCase
	dst    fixture
	ledger migration.Ledger
	s      LiveSender
	d      LiveReceiver
	p      migration.LiveProposal
}

func knownLive(p migration.LiveProposal, source bool) LiveQualification {
	return func(ctx context.Context, now migration.LiveProposal, role bool) ([32]byte, error) {
		if ctx.Err() != nil || p != now || role != source {
			return [32]byte{}, ErrTransfer
		}
		return [32]byte{32}, nil
	}
}

func liveCheckPair(t *testing.T) reviewedPeers {
	t.Helper()
	return liveChecksOn(t, newObservation(t), uuid.NewString(), uuid.NewString())
}

func liveChecksOn(t *testing.T, x *observationCase, destination, initiator string) reviewedPeers {
	t.Helper()
	plan := observationPlan(t, x)
	plan.Destination = destination
	plan.Review = [32]byte{}
	p := migration.LiveProposal{Request: uuid.NewString(), Initiator: initiator, Intent: plan}
	s := LiveSender{x.h, x.b.g.Approval.Name, knownLive(p, true)}
	dst := newFixture(t)
	dir := filepath.Join(dst.a.Pool, "data", "authority")
	must(t, os.Mkdir(dir, 0700))
	h := launchHost{system: dst.s, boot: uuid.NewString(), pools: filepath.Dir(dst.a.Pool)}
	l := migration.Ledger{Dir: dir, Node: plan.Destination}
	d, err := h.liveReceiver(l, plan.Workload, 61002, fixtureDisk(t, dst), nil, migration.LiveRunning{}, exclusive{a: dst.a}, knownLive(p, false))
	must(t, err)
	return reviewedPeers{x, dst, l, s, d, p}
}

func (m reviewedPeers) order(t *testing.T, ctx context.Context) (migration.LiveOrder, migration.LivePlan) {
	t.Helper()
	a, err := m.s.Measure(ctx, m.p)
	must(t, err)
	b, err := m.d.Measure(ctx, m.p)
	must(t, err)
	o := migration.LiveOrder{Proposal: m.p, From: a, To: b}
	plan, err := o.Plan()
	must(t, err)
	return o, plan
}

func TestLiveSelectionProcessAndReplica(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	m := liveCheckPair(t)
	o, plan := m.order(t, ctx)
	again, current := m.order(t, ctx)
	if again != o || current != plan {
		t.Fatal("separate observations disagreed")
	}
	for _, v := range []any{m.s, m.d} {
		raw, err := json.Marshal(v)
		must(t, err)
		line := fmt.Sprintf("%v %#v", v, v)
		if string(raw) != "{}" || strings.Contains(line, m.dst.a.Name) || strings.Contains(line, m.dst.a.Pool) {
			t.Fatal("local VM data exposed")
		}
	}
	offer, err := m.s.offer(ctx, o, plan)
	must(t, err)
	slot, err := m.d.reserve(ctx, plan.Source, offer, o, plan)
	must(t, err)
	guard, err := m.d.disk.Registration.Guard(m.ledger, plan.Workload, m.dst.read(t))
	must(t, err)
	state, err := guard.RecoverLive(plan)
	must(t, err)
	if state.Slot != slot || slot == (migration.LiveSlot{}) {
		t.Fatal("lost the reviewed reservation")
	}
	if _, err := guard.ReserveStart(); err == nil {
		t.Fatal("reserved replica could start")
	}
	if _, err := m.s.offer(ctx, o, plan); err == nil {
		t.Fatal("replayed offer")
	}
	if _, err := m.d.reserve(ctx, plan.Source, offer, o, plan); err == nil {
		t.Fatal("replayed reservation")
	}
}

func TestLiveSelectionRechecksProcess(t *testing.T) {
	for _, change := range []string{"birth", "boot", "catalog", "replacement", "definition", "host", "grant", "unbounded", "expired", "exit"} {
		t.Run(change, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			m := liveCheckPair(t)
			o, plan := m.order(t, ctx)
			switch change {
			case "birth":
				m.s.host.identity = func(int, uint32, uint32) (uint64, error) { return 5000, nil }
			case "boot":
				m.s.host.host.boot = uuid.NewString()
			case "catalog", "replacement":
				path := m.x.b.file()
				must(t, os.Rename(path, path+".old"))
				if change == "replacement" {
					data, err := os.ReadFile(path + ".old")
					must(t, err)
					must(t, os.WriteFile(path, data, 0600))
				}
			case "definition":
				m.s.host.reader = queryFunc(func(context.Context, string, string, bool) (LocalState, error) {
					return LocalState{}, ErrObservation
				})
			case "host":
				m.s.qualify = func(context.Context, migration.LiveProposal, bool) ([32]byte, error) { return [32]byte{9}, nil }
			case "grant":
				m.s.qualify = nil
			case "unbounded":
				ctx = t.Context()
			case "expired":
				cancel()
			case "exit":
				m.x.exit(t)
			}
			if value, err := m.s.offer(ctx, o, plan); err == nil || value != (migration.LiveOffer{}) {
				t.Fatal("approved a different process")
			}
			if _, err := m.x.b.guard.RecoverLive(plan); err == nil {
				t.Fatal("failed check changed the source reservation")
			}
		})
	}
}

func TestLiveSelectionBeforeAndDuringWriter(t *testing.T) {
	for _, timing := range []string{"before", "during"} {
		t.Run(timing, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			m := liveCheckPair(t)
			path := m.dst.d.disk
			if timing == "before" {
				writer, err := os.OpenFile(path, os.O_WRONLY, 0)
				must(t, err)
				defer writer.Close()
			} else {
				n := 0
				m.d.qualify = func(context.Context, migration.LiveProposal, bool) ([32]byte, error) {
					n++
					if n == 2 {
						requestConflictingWriter(t, path)
					}
					return [32]byte{32}, nil
				}
			}
			if value, err := m.d.Measure(ctx, m.p); err == nil || value != ([32]byte{}) {
				t.Fatal("busy empty disk passed the review")
			}
		})
	}
}

func TestLiveSelectionRechecksReplica(t *testing.T) {
	for _, change := range []string{"authority", "disk", "withdrawn", "exclusion", "host", "gid", "boot", "late", "activity", "encryption", "new-data", "writer"} {
		t.Run(change, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			m := liveCheckPair(t)
			o, plan := m.order(t, ctx)
			offer, err := m.s.offer(ctx, o, plan)
			must(t, err)
			file := m.dst.d.disk
			switch change {
			case "authority":
				must(t, os.Rename(m.ledger.Dir, m.ledger.Dir+".old"))
				must(t, os.Mkdir(m.ledger.Dir, 0700))
			case "disk":
				must(t, os.Rename(file, file+".old"))
				rawFile(t, file, m.dst.a)
			case "withdrawn":
				m.d.qualify = nil
			case "exclusion":
				m.d.native = exclusive{m.dst.a, true}
			case "host":
				m.d.qualify = func(context.Context, migration.LiveProposal, bool) ([32]byte, error) {
					return [32]byte{5}, nil
				}
			case "gid", "boot":
				h := m.d.host
				gid := uint32(61002)
				if change == "boot" {
					h.boot = uuid.NewString()
				} else {
					gid++
				}
				m.d, err = h.liveReceiver(m.ledger, plan.Workload, gid, m.d.disk, nil, migration.LiveRunning{}, m.d.native, m.d.qualify)
				must(t, err)
			case "late":
				m.d.native = lateError{}
			case "activity", "writer":
				n := 0
				m.d.qualify = func(context.Context, migration.LiveProposal, bool) ([32]byte, error) {
					n++
					if n == 3 {
						if change == "writer" {
							requestConflictingWriter(t, file)
						} else {
							return [32]byte{}, ErrTransfer
						}
					}
					return [32]byte{32}, nil
				}
			case "encryption":
				m.d.disk.Approval.Encrypted = true
			case "new-data":
				update(t, file, 512, "other")
			}
			if slot, err := m.d.reserve(ctx, plan.Source, offer, o, plan); err == nil || slot != (migration.LiveSlot{}) {
				t.Fatal("failed receiver returned a slot")
			}
			g, err := m.ledger.BindVM(plan.Workload, m.d.disk.Registration.binding)
			must(t, err)
			state, err := g.RecoverLive(plan)
			if change == "late" {
				if err != nil || state.Slot == (migration.LiveSlot{}) {
					t.Fatal("late local failure lost the durable reservation")
				}
			} else if err == nil {
				t.Fatal("changed placement acquired a reservation")
			}
			if _, err := g.ReserveStart(); err == nil {
				t.Fatal("unconfirmed target allowed to start")
			}
		})
	}
}

func TestLiveSelectionWithdrawalUnderSourceLock(t *testing.T) {
	for _, n := range []int{2, 3, 4} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			m := liveCheckPair(t)
			o, plan := m.order(t, ctx)
			count := 0
			m.s.qualify = func(context.Context, migration.LiveProposal, bool) ([32]byte, error) {
				count++
				if count == n {
					return [32]byte{}, ErrObservation
				}
				return [32]byte{32}, nil
			}
			if offer, err := m.s.offer(ctx, o, plan); err == nil || offer != (migration.LiveOffer{}) {
				t.Fatal("lost source permission returned an offer")
			}
			state, err := m.x.b.guard.RecoverLive(plan)
			if n == 4 {
				if err != nil || state.Offer == (migration.LiveOffer{}) || state.DispatchRecorded {
					t.Fatal("cannot reconcile an unreported offer")
				}
			} else if err == nil {
				t.Fatal("source began an unverified move")
			}
		})
	}
}

func TestLiveSelectionDirectReturn(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	m := liveCheckPair(t)
	o, plan := m.order(t, ctx)
	offer, err := m.s.offer(ctx, o, plan)
	must(t, err)
	slot, err := m.d.reserve(ctx, plan.Source, offer, o, plan)
	must(t, err)
	receiver, err := m.d.disk.Registration.Guard(m.ledger, plan.Workload, m.dst.read(t))
	must(t, err)
	owner := m.x.b.guard
	native, image := [32]byte{83}, [32]byte{84}
	var dispatch migration.LiveStream
	must(t, owner.StartLiveCopy(plan.Destination, slot, verifiedReplica, func(value migration.LiveStream) error {
		dispatch = value
		return nil
	}))
	must(t, receiver.AdmitIncoming(plan.Source, dispatch, native, verifiedReplica))
	paused, err := receiver.CommitPause(slot, native, image, verifiedReplica)
	must(t, err)
	m.x.exit(t)
	grant, err := owner.RelinquishLive(plan.Destination, paused, image, verifiedReplica)
	must(t, err)
	must(t, receiver.AcceptLive(plan.Source, grant, native, verifiedReplica))
	must(t, receiver.ResumeLive(grant, native, verifiedReplica, verifiedReplica))
	active, err := receiver.VerifyLiveRunning(grant, native, verifiedReplica)
	must(t, err)
	back := m.p
	back.Intent.Transaction, back.Request = uuid.NewString(), uuid.NewString()
	back.Intent.Source, back.Intent.Destination = plan.Destination, plan.Source
	back.Intent.Epoch++
	back.Intent.Previous = active.Previous()
	b := m.x.b
	prior := fixtureDisk(t, b.f)
	fresh := b.f
	fresh.a.RelativeDisk = filepath.Join(filepath.Dir(fresh.a.RelativeDisk), "next.raw")
	fresh.d = parsed(t, strings.Replace(layout, "root.raw", "next.raw", 1))
	fresh.d.disk = filepath.Join(fresh.a.Pool, fresh.a.RelativeDisk)
	rawFile(t, fresh.d.disk, fresh.a)
	disk := fixtureDisk(t, fresh)
	dst, err := b.host.liveReceiver(b.l, plan.Workload, 61002, disk, &prior, active, exclusive{a: disk.Approval}, knownLive(back, false))
	must(t, err)
	prior = LiveDisk{} // modifying the caller's copy cannot change the reviewed selection
	if _, err := dst.Measure(ctx, back); err == nil {
		t.Fatal("unconfirmed return accepted")
	}
	must(t, owner.ConfirmLive(plan.Destination, active))
	w, err := receiver.WatchNative(native)
	must(t, err)
	from, err := w.MeasureLiveSource(back, image, verifiedReplica)
	must(t, err)
	to, err := dst.Measure(ctx, back)
	must(t, err)
	order := migration.LiveOrder{Proposal: back, From: from, To: to}
	approved, err := order.Plan()
	must(t, err)
	returnOffer, err := w.OfferReviewed(order, approved, image, verifiedReplica)
	must(t, err)
	writer, err := os.OpenFile(b.f.d.disk, os.O_WRONLY, 0)
	must(t, err)
	if _, err := dst.reserve(ctx, approved.Source, returnOffer, order, approved); err == nil {
		t.Fatal("busy retained disk accepted")
	}
	must(t, writer.Close())
	_, err = dst.reserve(ctx, approved.Source, returnOffer, order, approved)
	must(t, err)
	if err := b.call("prepare"); err == nil {
		t.Fatal("old catalog allowed a launch")
	}
}
