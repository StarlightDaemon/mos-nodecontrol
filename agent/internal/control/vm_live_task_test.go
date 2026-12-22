package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmguard"
	"github.com/google/uuid"
)

type liveControls struct {
	a, b, c     testPeer
	o           migration.LiveOrder
	plan        migration.LivePlan
	session     string
	p           *livePlatform
	opened, ran atomic.Int32
}

func liveHosts(t *testing.T, source bool, who string) *liveControls {
	t.Helper()
	x := &liveControls{a: newPeer(t, 1), b: newPeer(t, 2), c: newPeer(t, 3)}
	pair(t, x.a, x.b)
	pair(t, x.a, x.c)
	s := x.a.s
	x.session, _, _ = keepOnHost(t, x.a)
	must(t, s.Write.UseSession(x.session))
	intent := migration.LivePlan{Transaction: uuid.NewString(), Workload: uuid.NewString(), Source: x.a.id.NodeID, Destination: x.b.id.NodeID, Epoch: 2, Layout: [32]byte{21}, Bytes: 4096}
	if !source {
		intent.Source, intent.Destination = intent.Destination, intent.Source
	}
	actor := map[string]string{"local": x.a.id.NodeID, "peer": x.b.id.NodeID, "dashboard": x.c.id.NodeID}[who]
	x.o = migration.LiveOrder{Proposal: migration.LiveProposal{Request: uuid.NewString(), Initiator: actor, Intent: intent}, From: [32]byte{7}, To: [32]byte{19}}
	var err error
	x.plan, err = x.o.Plan()
	must(t, err)
	x.p = &livePlatform{
		approved: func(ctx context.Context, dir, request, principal string) (migration.LiveProposal, error) {
			if dir != s.Config.StateDir || request != x.o.Proposal.Request || len(principal) != 64 {
				return migration.LiveProposal{}, tasks.ErrLiveVM
			}
			return x.o.Proposal, ctx.Err()
		},
		eligible: func(ctx context.Context, p migration.LiveProposal, sending bool) error {
			if p != x.o.Proposal || source != sending {
				return tasks.ErrLiveVM
			}
			return ctx.Err()
		},
		open: func(ctx context.Context, dir string, p migration.LiveProposal, sending bool) (vmguard.LiveAgreement, error) {
			x.opened.Add(1)
			return vmguard.LiveAgreement{}, errors.New("private native failure marker")
		},
		transfer: func(context.Context, vmguard.LiveOperation, vmguard.LiveConnector) error {
			x.ran.Add(1)
			return tasks.ErrLiveVMNotStarted
		},
		observe: func(context.Context, migration.LivePlan, bool, migration.LiveRecovery) error {
			x.ran.Add(1)
			return tasks.ErrLiveVM
		},
	}
	s.liveVM = x.p
	// newPeer opens its task database asynchronously. Every test using
	// this local controller needs a mounted queue before its first read
	// or submission. Never retry an approval or a worker operation.
	waitFor(t, func() bool { _, err := s.Jobs.Busy(); return err == nil })
	return x
}

func (x *liveControls) job(t *testing.T) tasks.LiveVM {
	t.Helper()
	p := x.o.Proposal
	j, err := x.a.s.localLiveJob(t.Context(), p.Request, p.Initiator, x.plan)
	must(t, err)
	j.Task = uuid.NewString()
	return j
}

func TestLiveVMControlAuthorizesOnlyLocalAccount(t *testing.T) {
	for _, source := range []bool{true, false} {
		for _, who := range []string{"local", "peer", "dashboard"} {
			t.Run(fmt.Sprintf("%t-%s", source, who), func(t *testing.T) {
				ctx := t.Context()
				x := liveHosts(t, source, who)
				s, j := x.a.s, x.job(t)
				if (who == "local") != (j.AccessReview == "") || j.Principal == "" {
					t.Fatal("wrong controller binding")
				}
				live := true
				auth, err := s.liveAuthority(ctx, j, func(context.Context) bool { return live })
				must(t, err)
				q := auth.request
				check := func() error { return q.Active(ctx, j.Task, j.Principal, x.o) }
				must(t, check())
				bad := x.o
				bad.To[2]++
				if q.Active(ctx, j.Task, j.Principal, bad) == nil || q.Active(ctx, j.Task, "other administrator", x.o) == nil || q.Active(ctx, uuid.NewString(), j.Principal, x.o) == nil {
					t.Fatal("substituted task")
				}
				access, err := federation.AccessFor(s.Config.StateDir, x.c.id.NodeID)
				must(t, err)
				for _, foreign := range []context.Context{context.WithValue(ctx, callerAccessKey{}, access), context.WithValue(ctx, initiatingPeerKey{}, access.NodeID)} {
					if _, err := s.localLiveJob(foreign, j.Request, j.Initiator, j.Plan); err == nil || q.Active(foreign, j.Task, j.Principal, x.o) == nil {
						t.Fatal("peer acquired local approval")
					}
					if s.retryLiveVM(foreign, j.Request, j.Initiator, j.Plan, j.Task, "now") == nil {
						t.Fatal("peer requested recovery")
					}
				}
				live = false
				if check() == nil {
					t.Fatal("worker no longer active")
				}
				live = true
				must(t, s.setMaintenance(true))
				if (check() == nil) != source {
					t.Fatal("incorrect maintenance decision")
				}
				must(t, s.setMaintenance(false))
				must(t, check())
				s.Write.Forget()
				must(t, s.Write.UseSession(x.session))
				if check() == nil {
					t.Fatal("old review survived lock then unlock")
				}
				fresh, err := s.liveAuthority(ctx, j, nil)
				must(t, err)
				must(t, fresh.current(ctx))
				if who == "dashboard" {
					allowLink(t, x.a, x.c, access.Allow)
					if _, err := s.liveAuthority(ctx, j, nil); err == nil {
						t.Fatal("saved dashboard grant revived")
					}
				} else {
					peer, err := federation.AccessFor(s.Config.StateDir, x.b.id.NodeID)
					must(t, err)
					allowLink(t, x.a, x.b, peer.Allow)
				}
				if fresh.current(ctx) == nil {
					t.Fatal("grant change ignored")
				}
				if x.ran.Load() != 0 || x.opened.Load() != 0 {
					t.Fatal("authority check reached transfer")
				}
			})
		}
	}
}

func TestLiveVMControlDeclinesUntrustedTasks(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	x := liveHosts(t, true, "dashboard")
	s, j := x.a.s, x.job(t)
	none := vmguard.LiveAgreement{}
	if _, err := s.pendingLiveVM(ctx, none, x.o); err == nil {
		t.Fatal("unconfirmed agreement")
	}
	if _, err := s.confirmLiveVM(ctx, liveTicket{}); err == nil {
		t.Fatal("empty ticket")
	}
	body, err := json.Marshal(liveTicket{job: j})
	must(t, err)
	if string(body) != "{}" || strings.Contains(fmt.Sprintf("%#v", liveTicket{job: j}), j.Principal) {
		t.Fatal("ticket escaped")
	}
	for _, op := range []string{tasks.MoveLiveVM, tasks.ReconcileLiveVM} {
		req := httptest.NewRequest(http.MethodPost, "/control", strings.NewReader(`{"node":"local","operation":"`+op+`","key":"`+uuid.NewString()+`"}`))
		out := httptest.NewRecorder()
		s.Local(out, req)
		if out.Code == 200 {
			t.Fatal("public command selected private operation")
		}
		if s.Execute(ctx, tasks.Task{ID: j.Task, Operation: op}, "{}", func(int, string) error { return nil }) != tasks.ErrLiveVMNotStarted {
			t.Fatal("unverified worker")
		}
	}
	if x.ran.Load() != 0 || x.opened.Load() != 0 {
		t.Fatal("unverified request reached the host")
	}
	_, err = s.Jobs.HoldLiveVM(ctx, j)
	must(t, err)
	j.Revision = [32]byte{16}
	task, err := s.Jobs.EnqueueLiveVM(ctx, j)
	must(t, err)
	for {
		status, ok, err := s.liveStatus(ctx, j.Request, j.Initiator, j.Plan)
		if err != nil || !ok || status.ID != task.ID {
			t.Fatal("unknown request")
		}
		if status.State == "failed" {
			break
		}
		if ctx.Err() != nil || status.State != "queued" && status.State != "running" {
			t.Fatal("unverified task disposition", status.State)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if x.opened.Load() != 1 || x.ran.Load() != 0 {
		t.Fatal("reached native call")
	}
	if s.retryLiveVM(ctx, j.Request, j.Initiator, j.Plan, task.ID, task.Updated) == nil {
		t.Fatal("retried routine refusal")
	}
}

func TestLiveVMControlRechecksHostAndRequest(t *testing.T) {
	for _, what := range []string{"principal", "intent", "eligibility", "during-check", "static", "replaced", "cancelled", "node", "settings", "disabled"} {
		t.Run(what, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			x := liveHosts(t, false, "dashboard")
			s, j := x.a.s, x.job(t)
			held, err := s.liveAuthority(ctx, j, nil)
			must(t, err)
			must(t, held.current(ctx))
			switch what {
			case "principal":
				other := j
				other.Principal = strings.Repeat("1", 64)
				if _, err := s.liveAuthority(ctx, other, nil); err == nil {
					t.Fatal("wrong local account")
				}
				return
			case "intent":
				x.o.Proposal.Intent.Bytes *= 2
			case "eligibility":
				x.p.eligible = func(context.Context, migration.LiveProposal, bool) error { return errors.New("private host data") }
			case "during-check":
				x.p.eligible = func(context.Context, migration.LiveProposal, bool) error {
					s.Write.Forget()
					return s.Write.UseSession(x.session)
				}
			case "static":
				s.Write.Forget()
				must(t, s.Write.Unlock("test"))
				if _, err := s.localLiveJob(ctx, j.Request, j.Initiator, j.Plan); err == nil {
					t.Fatal("accepted static credential")
				}
			case "replaced":
				duplicate := *x.p
				s.liveVM = &duplicate
			case "cancelled":
				cancel()
			case "node":
				s.NodeID = func() string { return x.b.id.NodeID }
			case "settings":
				old := s.Config.StateDir
				s.Config.StateDir = old + "/unavailable"
				defer func() { s.Config.StateDir = old }()
			case "disabled":
				s.liveVM = nil
				if _, err := s.localLiveJob(ctx, j.Request, j.Initiator, j.Plan); err == nil {
					t.Fatal("implicit platform")
				}
			}
			if held.current(t.Context()) != tasks.ErrLiveVM {
				t.Fatal("stale authority")
			}
			if x.ran.Load() != 0 || x.opened.Load() != 0 {
				t.Fatal("unexpected native action")
			}
		})
	}
}

func TestLiveVMControlHeldTaskRequiresLocalDecision(t *testing.T) {
	for _, source := range []bool{true, false} {
		t.Run(fmt.Sprint(source), func(t *testing.T) {
			x := liveHosts(t, source, "dashboard")
			s, j := x.a.s, x.job(t)
			ctx := t.Context()
			held, err := s.Jobs.HoldLiveVM(ctx, j)
			must(t, err)
			access, err := federation.AccessFor(s.Config.StateDir, j.Initiator)
			must(t, err)
			foreign := context.WithValue(ctx, callerAccessKey{}, access)
			release := func(now context.Context, at string) error {
				_, err := s.releaseLiveHold(now, j.Request, j.Initiator, j.Plan, j.Task, at)
				return err
			}
			close := func(now context.Context, at string) error {
				return s.closeLiveHold(now, j.Request, j.Initiator, j.Plan, j.Task, at)
			}
			if !s.holdingLiveVM(j, held.Updated)(ctx) || s.holdingLiveVM(j, "stale")(ctx) {
				t.Fatal("wrong reservation")
			}
			if close(foreign, held.Updated) == nil || release(foreign, held.Updated) == nil || close(ctx, "stale") == nil || release(ctx, "stale") == nil || x.opened.Load() != 0 {
				t.Fatal("untrusted resolution")
			}
			if release(ctx, held.Updated) == nil || x.opened.Load() != 1 || x.ran.Load() != 0 {
				t.Fatal("accepted absent protected decision")
			}
			status, known, err := s.liveStatus(ctx, j.Request, j.Initiator, j.Plan)
			if err != nil || !known || status.State != "confirming" || status.Updated != held.Updated {
				t.Fatal("lost confirmation after unavailable host")
			}
			s.Write.Forget()
			if release(ctx, held.Updated) == nil || close(ctx, held.Updated) == nil {
				t.Fatal("locked controls")
			}
			must(t, s.Write.UseSession(x.session))
			allowLink(t, x.a, x.c, federation.Permissions{})
			if release(ctx, held.Updated) == nil || x.opened.Load() != 1 {
				t.Fatal("lost initiator was trusted")
			}
			must(t, close(ctx, held.Updated))
			if close(ctx, held.Updated) == nil || s.holdingLiveVM(j, held.Updated)(ctx) {
				t.Fatal("closed twice")
			}
			status, known, err = s.Jobs.FindLiveVM(ctx, j)
			if err != nil || !known || status.State != "cancelled" || x.ran.Load() != 0 {
				t.Fatal("lost cancellation")
			}
			j.Revision = [32]byte{2}
			if _, err := s.Jobs.EnqueueLiveVM(ctx, j); err == nil {
				t.Fatal("late response queued a cancelled job")
			}
		})
	}
}
