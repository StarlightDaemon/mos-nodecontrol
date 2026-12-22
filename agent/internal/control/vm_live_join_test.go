package control

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmguard"
	"github.com/google/uuid"
)

func TestLiveVMInitialReviewNeedsLocalConsent(t *testing.T) {
	for _, source := range []bool{true, false} {
		for _, actor := range []string{"local", "peer", "dashboard"} {
			t.Run(fmt.Sprintf("%t-%s", source, actor), func(t *testing.T) {
				x := liveHosts(t, source, actor)
				s, q := x.a.s, x.o.Proposal
				ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
				defer stop()
				x.p.relay = true
				session, check, err := s.initialLive(ctx, q.Request)
				must(t, err)
				if session.Task != "" || session.Plan.Review != ([32]byte{}) || session.Revision != ([32]byte{}) || session.Proposal() != q || session.Node != x.a.id.NodeID || session.Principal == "" || check.session != s.Write.AccessRevision() {
					t.Fatal("unexpected participant authority")
				}
				must(t, check.current(ctx))
				if _, err := s.liveAuthority(ctx, session, nil); err == nil {
					t.Fatal("participant received task authority")
				}
				session.Task = uuid.NewString()
				if _, err := s.liveAuthority(ctx, session, nil); err == nil {
					t.Fatal("unreviewed task acquired live authority")
				}
				if _, err := s.localLiveJob(ctx, q.Request, q.Initiator, q.Intent); err == nil {
					t.Fatal("unreviewed local task")
				}
				if _, err := s.reviewLiveVM(ctx, q.Request); err != tasks.ErrLiveVM || x.opened.Load() != 1 || x.ran.Load() != 0 {
					t.Fatal("native error or authority released")
				}
				if busy, err := s.Jobs.Busy(); err != nil || busy {
					t.Fatal("review submitted a task")
				}
				must(t, s.setMaintenance(true))
				if err := check.current(ctx); (err == nil) != source {
					t.Fatal("wrong maintenance direction")
				}
				must(t, s.setMaintenance(false))
				must(t, check.current(ctx))
				j := x.job(t)
				_, err = s.Jobs.HoldLiveVM(ctx, j)
				must(t, err)
				if check.current(ctx) == nil {
					t.Fatal("participant survived a competing hold")
				}
				if _, err := s.reviewLiveVM(ctx, q.Request); err != tasks.ErrLiveVM || x.opened.Load() != 1 || x.ran.Load() != 0 {
					t.Fatal("reopened existing request")
				}
			})
		}
	}
}

func TestLiveVMInitialReviewRefusesBeforeJoin(t *testing.T) {
	for _, mode := range []string{"no-host", "no-relay", "foreign", "remote", "cancelled", "empty", "other", "static", "wrong-intent", "unapproved", "reviewed", "ineligible", "host-changed", "relocked", "new-principal", "peer", "dashboard", "blocked", "busy", "no-observer", "no-transfer", "no-open", "no-approval", "no-qualification", "wrong-agreement"} {
		t.Run(mode, func(t *testing.T) {
			x := liveHosts(t, false, "dashboard")
			s, q := x.a.s, x.o.Proposal
			x.p.relay = true
			ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
			defer stop()
			request := q.Request
			var opened int32
			want := tasks.ErrLiveVM
			switch mode {
			case "no-host":
				s.liveVM = nil
			case "no-relay":
				x.p.relay = false
			case "foreign":
				ctx = context.WithValue(ctx, callerAccessKey{}, federation.LinkAccess{})
			case "remote":
				ctx = context.WithValue(ctx, initiatingPeerKey{}, q.Initiator)
			case "cancelled":
				stop()
			case "empty":
				request = ""
			case "other":
				request = uuid.NewString()
			case "static":
				s.Write.Forget()
				must(t, s.Write.Unlock("test"))
			case "wrong-intent":
				x.o.Proposal.Intent.Destination = uuid.NewString()
			case "unapproved":
				x.p.approved = func(context.Context, string, string, string) (migration.LiveProposal, error) {
					return q, errors.New("private decision")
				}
			case "reviewed":
				x.o.Proposal.Intent = x.plan
			case "ineligible":
				x.p.eligible = func(context.Context, migration.LiveProposal, bool) error { return errors.New("private reason") }
			case "host-changed", "relocked", "new-principal":
				x.p.approved = func(context.Context, string, string, string) (migration.LiveProposal, error) {
					switch mode {
					case "host-changed":
						copy := *x.p
						s.liveVM = &copy
					case "relocked":
						s.Write.Forget()
						must(t, s.Write.UseSession(x.session))
					case "new-principal":
						session, _, _ := keepOnHost(t, x.a)
						must(t, s.Write.UseSession(session))
					}
					return q, nil
				}
			case "peer":
				allowLink(t, x.a, x.b, federation.Permissions{Inventory: true})
			case "dashboard":
				allowLink(t, x.a, x.c, federation.Permissions{Inventory: true})
			case "blocked":
				must(t, s.setMaintenance(true))
			case "busy":
				s.vmGate.Lock()
				defer s.vmGate.Unlock()
				want = errVMInUse
			case "no-observer":
				x.p.observe = nil
			case "no-transfer":
				x.p.transfer = nil
			case "no-open":
				x.p.open = nil
			case "no-approval":
				x.p.approved = nil
			case "no-qualification":
				x.p.eligible = nil
			case "wrong-agreement":
				opened = 1
				x.p.open = func(context.Context, string, migration.LiveProposal, bool) (vmguard.LiveAgreement, error) {
					x.opened.Add(1)
					return vmguard.LiveAgreement{}, nil
				}
			}
			got, err := s.reviewLiveVM(ctx, request)
			if err != want || got.current != nil || got.job != (tasks.LiveVM{}) || x.ran.Load() != 0 || x.opened.Load() != opened {
				t.Fatal("invalid proposal advanced or disclosed a private error", err, x.opened.Load())
			}
			if busy, err := s.Jobs.Busy(); err != nil || busy {
				t.Fatal("rejected review started work")
			}
			s.vmWire.mu.Lock()
			defer s.vmWire.mu.Unlock()
			if s.vmWire.active != nil || len(s.vmWire.waiting) != 0 {
				t.Fatal("dangling worker")
			}
		})
	}
}
