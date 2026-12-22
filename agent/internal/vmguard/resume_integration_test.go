package vmguard_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/control"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmguard"
	"github.com/google/uuid"
)

// Withdraw inside the real worker after a durable transition but before
// its next encrypted acknowledgement. Recovery must work from independent
// local catalogs after the workers and both signed proxies are rebuilt.
func TestWithdrawnVMRecoversMeasuredOrder(t *testing.T) {
	for _, at := range []struct {
		phase, source, destination string
		sender                     bool
	}{
		{"prepared", "fenced", "prepared", false},
		{"relinquished", "relinquished", "prepared", true},
		{"owner", "relinquished", "owner", false},
		{"transferred", "transferred", "owner", true},
	} {
		t.Run(at.phase, func(t *testing.T) {
			f := vmguard.NewQueueFixture(t, true)
			var first control.StoppedTasks
			if !t.Run("withdraw", func(t *testing.T) {
				dashboard, src, dst := relayNodes(t, f, nil)
				s := dst
				if at.sender {
					s = src
				}
				check := s.StoppedVM.Current
				var withdrawn atomic.Bool
				s.StoppedVM.Current = func(ctx context.Context, o vmguard.StoppedOrder) error {
					if f.Phase(at.sender) == at.phase {
						if s.WithdrawStoppedProposal(ctx, o.Request) == nil {
							withdrawn.Store(true)
						}
						return tasks.ErrVMTask
					}
					return check(ctx, o)
				}
				ctx, stop := context.WithCancel(t.Context())
				events, done := relayWorkers(t, ctx, stop, src, dst)
				first = relayConfirm(t, dashboard, f)
				relayEvents(t, events, first, "failed")
				stop()
				<-done
				if !withdrawn.Load() {
					t.Fatal("missing local withdrawal")
				}
				f.Positions(t, at.source, at.destination)
			}) {
				return
			}
			var sent atomic.Int64
			dashboard, src, dst := relayNodes(t, f, func(node, actor string, w http.ResponseWriter, r *http.Request, next http.HandlerFunc) {
				if strings.HasPrefix(r.URL.Path, streamPrefix) {
					w = vmMonitor{w, func(p []byte) []byte { sent.Add(int64(len(p))); return p }}
				}
				next(w, r)
			})
			ctx, stop := context.WithCancel(t.Context())
			events, done := relayWorkers(t, ctx, stop, src, dst)
			old := control.StoppedPlanFor(f.Order)
			next := f.Order
			next.Request = uuid.NewString()
			want := control.StoppedPlanFor(next)
			if want.Reference == old.Reference {
				t.Fatal("same reference")
			}
			for i, s := range []*control.Service{src, dst} {
				require(t, s.WithdrawStoppedProposal(ctx, old.Request))
				for range 2 {
					got, err := s.RecoverStoppedProposal(ctx, old, next.Request)
					require(t, err)
					if got != want {
						t.Fatal("substituted order")
					}
				}
				if i == 0 {
					if _, err := dashboard.ReviewStoppedPlan(ctx, want); err == nil {
						t.Fatal("unilateral recovery")
					}
				}
				if len(queueState(t, s)) != 1 {
					t.Fatal("reapproval created a job")
				}
				if s.RecordStoppedProposal(ctx, proposalFor(f.Order)) == nil {
					t.Fatal("revived withdrawn request")
				}
			}
			if _, err := dashboard.ReviewStoppedPlan(ctx, old); err == nil {
				t.Fatal("old plan revived")
			}
			f.Positions(t, at.source, at.destination)
			if sent.Load() != 0 {
				t.Fatal("reapproval opened a disk connection")
			}
			review, err := dashboard.ReviewStoppedPlan(ctx, want)
			require(t, err)
			jobs, err := dashboard.ConfirmStoppedPlan(ctx, review)
			require(t, err)
			if jobs.Source == first.Source || jobs.Destination == first.Destination {
				t.Fatal("reused previous task")
			}
			relayEvents(t, events, jobs, "succeeded")
			if sent.Load() == 0 || sent.Load() >= f.Order.Offer.Manifest.Length/2 {
				t.Fatal("unexpected replay size", sent.Load())
			}
			for _, s := range []*control.Service{src, dst} {
				if rows := queueState(t, s); len(rows) != 2 || rows[0].State == rows[1].State {
					t.Fatal("lost task history")
				}
			}
			stop()
			<-done
			f.Verify(t, true)
		})
	}
}

// With no measurement to recover, both sides must propose and measure
// again. The ledger still fixes the exact fenced intent through restart.
func TestWithdrawnVMBeforeMeasurement(t *testing.T) {
	f := vmguard.NewUnfencedFixture(t, "source")
	old := f.Order
	if !t.Run("fence", func(t *testing.T) {
		_, src, dst := relayNodes(t, f, nil)
		ctx, stop := context.WithCancel(t.Context())
		_, done := relayWorkers(t, ctx, stop, src, dst)
		localProposal(t, src, old)
		localProposal(t, dst, old)
		relayFence(t, src, dst, old, true)
		for _, s := range []*control.Service{src, dst} {
			require(t, s.WithdrawStoppedProposal(ctx, old.Request))
			if _, err := s.RecoverStoppedProposal(ctx, control.StoppedPlanFor(old), uuid.NewString()); err == nil {
				t.Fatal("recovered without saved measurement")
			}
		}
		stop()
		<-done
		f.Fenced(t)
	}) {
		return
	}
	f.Order.Request = uuid.NewString()
	check := f.Preflight
	f.Preflight = func(ctx context.Context, q vmguard.StoppedProposal) error {
		if q != proposalFor(f.Order) {
			return tasks.ErrVMTask
		}
		return check(ctx, proposalFor(old))
	}
	dashboard, src, dst := relayNodes(t, f, nil)
	ctx, stop := context.WithCancel(t.Context())
	events, done := relayWorkers(t, ctx, stop, src, dst)
	changed := proposalFor(f.Order)
	changed.Intent.Transaction = uuid.NewString()
	if src.RecordStoppedProposal(ctx, changed) == nil {
		t.Fatal("changed the fenced transaction")
	}
	for _, s := range []*control.Service{src, dst} {
		if s.RecordStoppedProposal(ctx, proposalFor(old)) == nil {
			t.Fatal("reopened withdrawn request")
		}
		localProposal(t, s, f.Order)
	}
	relayFence(t, src, dst, f.Order, true)
	relayAgreement(t, src, dst, f.Order, true)
	f.Fenced(t)
	accepted := relayConfirm(t, dashboard, f)
	relayEvents(t, events, accepted, "succeeded")
	stop()
	<-done
	f.Verify(t, true)
}

func TestVMRecoveryRequiresCurrentLocalReview(t *testing.T) {
	for _, why := range []string{"same request", "old reference", "other server", "open approval", "locked", "maintenance", "incompatible", "lock during check"} {
		t.Run(why, func(t *testing.T) {
			f := vmguard.NewQueueFixture(t, true)
			s := queueNode(t, f, false, nil)
			old := control.StoppedPlanFor(f.Order)
			ctx := t.Context()
			if why != "open approval" {
				require(t, s.WithdrawStoppedProposal(ctx, old.Request))
			}
			id := uuid.NewString()
			switch why {
			case "same request":
				id = old.Request
			case "old reference":
				old.Reference = strings.Repeat("e", 64)
			case "other server":
				old.Source = uuid.NewString()
			case "locked":
				s.Write.Forget()
			case "maintenance":
				require(t, os.WriteFile(filepath.Join(s.Config.StateDir, "maintenance"), nil, 0600))
			case "incompatible":
				s.StoppedVM.Current = func(context.Context, vmguard.StoppedOrder) error { return tasks.ErrVMTask }
			case "lock during check":
				s.StoppedVM.Current = func(context.Context, vmguard.StoppedOrder) error { s.Write.Forget(); return nil }
			}
			if got, err := s.RecoverStoppedProposal(ctx, old, id); err != tasks.ErrVMTask || got != (control.StoppedPlan{}) {
				t.Fatal("unverified recovery")
			}
			if id != old.Request {
				if _, err := s.StoppedVM.Resolve(ctx, id); err == nil {
					t.Fatal("created replacement after failed review")
				}
			}
			f.Fenced(t)
		})
	}
}
