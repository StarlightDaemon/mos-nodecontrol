package vmguard_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/control"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmguard"
	"github.com/google/uuid"
)

func localProposal(t *testing.T, s *control.Service, o vmguard.StoppedOrder) {
	t.Helper()
	require(t, s.RecordStoppedProposal(t.Context(), proposalFor(o)))
}

func proposalFor(o vmguard.StoppedOrder) vmguard.StoppedProposal {
	intent := o.Offer.Grant
	intent.Digest = ""
	return vmguard.StoppedProposal{Request: o.Request, Initiator: o.Initiator, Intent: intent}
}

func relayAgreement(t *testing.T, src, dst *control.Service, o vmguard.StoppedOrder, success bool) control.StoppedPlan {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	type result struct {
		plan control.StoppedPlan
		err  error
	}
	answers := make(chan result, 2)
	for _, s := range []*control.Service{src, dst} {
		go func() {
			plan, err := s.AgreeStoppedVM(ctx, o.Request)
			answers <- result{plan, err}
		}()
	}
	var plan control.StoppedPlan
	for range 2 {
		answer := <-answers
		if success {
			require(t, answer.err)
			if answer.plan != control.StoppedPlanFor(o) {
				t.Fatal("changed agreed plan")
			}
			plan = answer.plan
		} else if answer.plan != (control.StoppedPlan{}) || answer.err != tasks.ErrVMTask {
			t.Fatal("unexpected proposal outcome", answer.err)
		}
	}
	if ctx.Err() != nil {
		t.Fatal("relay did not close both directions")
	}
	return plan
}

func relayFence(t *testing.T, src, dst *control.Service, o vmguard.StoppedOrder, success bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	result := make(chan error, 2)
	for _, s := range []*control.Service{src, dst} {
		go func() { result <- s.FenceStoppedVM(ctx, proposalFor(o)) }()
	}
	for range 2 {
		if err := <-result; success && err != nil || !success && err != tasks.ErrVMTask {
			t.Fatal("unexpected fence outcome", err)
		}
	}
	if ctx.Err() != nil {
		t.Fatal("relay did not close the fence exchange")
	}
}

func TestVMProposalRelayToApprovedTask(t *testing.T) {
	for _, role := range []string{"source", "destination", "third"} {
		t.Run(role, func(t *testing.T) {
			f := vmguard.NewUnfencedFixture(t, role)
			g := f.Order.Offer.Grant
			var opens, joins, sent, received atomic.Int64
			var exposed atomic.Bool
			check := func(body []byte) {
				for _, secret := range []string{g.Workload, g.Transaction, g.Digest, f.Order.Request, f.Order.Offer.Manifest.SHA256, "private-disk-marker"} {
					if bytes.Contains(body, []byte(secret)) {
						exposed.Store(true)
					}
				}
			}
			dashboard, src, dst := relayNodes(t, f, func(node, actor string, w http.ResponseWriter, r *http.Request, next http.HandlerFunc) {
				if r.URL.Path == "/v1/control/vm-ready" {
					joins.Add(1)
					data, err := io.ReadAll(io.LimitReader(r.Body, 161))
					if err != nil || len(data) > 160 || r.Header.Get(control.SignatureHeader) == "" {
						exposed.Store(true)
					}
					check(data)
					r.Body = io.NopCloser(bytes.NewReader(data))
				}
				if strings.HasPrefix(r.URL.Path, streamPrefix) {
					opens.Add(1)
					check([]byte(r.URL.String()))
					if r.Method != http.MethodGet || r.Header.Get(control.SignatureHeader) == "" || r.URL.RawQuery != "" ||
						!(node == g.Source && actor == g.Destination || node == g.Destination && actor == g.Source) {
						exposed.Store(true)
					}
					count := &sent
					if node == g.Destination {
						count = &received
					}
					w = vmMonitor{w, func(data []byte) []byte {
						count.Add(int64(len(data)))
						check(data)
						return data
					}}
				}
				next(w, r)
			})
			for _, s := range []*control.Service{src, dst} {
				if _, err := s.StoppedVM.Resolve(t.Context(), f.Order.Request); err == nil {
					t.Fatal("order already present")
				}
				localProposal(t, s, f.Order)
			}
			ctx, stop := context.WithCancel(t.Context())
			events, done := relayWorkers(t, ctx, stop, src, dst)
			f.Unfenced(t)
			relayFence(t, src, dst, f.Order, true)
			f.Fenced(t)
			if opens.Load() != 2 || joins.Load() != 2 || sent.Load() <= 0 || sent.Load() > 64<<10 || received.Load() <= 0 || received.Load() > 64<<10 || exposed.Load() {
				t.Fatal("unbounded or exposed fence", joins.Load(), opens.Load(), sent.Load(), received.Load())
			}
			for _, s := range []*control.Service{src, dst} {
				if _, err := s.StoppedVM.Resolve(t.Context(), f.Order.Request); err == nil || len(queueState(t, s)) != 0 {
					t.Fatal("fence published a plan or a task")
				}
			}
			if f.Partial() != 0 {
				t.Fatal("copied while fencing")
			}
			first, second := sent.Load(), received.Load()
			plan := relayAgreement(t, src, dst, f.Order, true)
			f.Fenced(t)
			if opens.Load() != 4 || joins.Load() != 4 || sent.Load() <= first || sent.Load()-first > 64<<10 ||
				received.Load() <= second || received.Load()-second > 64<<10 || exposed.Load() {
				t.Fatal("unbounded or exposed agreement", joins.Load(), opens.Load(), sent.Load(), received.Load())
			}
			for _, s := range []*control.Service{src, dst} {
				if len(queueState(t, s)) != 0 {
					t.Fatal("agreement submitted a job")
				}
				resolved, err := s.StoppedVM.Resolve(t.Context(), plan.Request)
				require(t, err)
				if resolved != f.Order {
					t.Fatal("wrong stored order")
				}
			}
			review, err := dashboard.ReviewStoppedPlan(t.Context(), plan)
			require(t, err)
			f.Fenced(t)
			jobs, err := dashboard.ConfirmStoppedPlan(t.Context(), review)
			require(t, err)
			relayEvents(t, events, jobs, "succeeded")
			stop()
			<-done
			if opens.Load() != 6 || joins.Load() != 6 || sent.Load() < f.Order.Offer.Manifest.Length || exposed.Load() {
				t.Fatal("transfer did not use independent protected streams")
			}
			f.Verify(t, true)
		})
	}
}

func TestVMProposalLocalCheckBeforeJoining(t *testing.T) {
	for _, what := range []string{"no approval", "not enrolled", "locked", "maintenance", "missing relay", "other account", "stale request", "unknown host", "live", "empty"} {
		t.Run(what, func(t *testing.T) {
			f := vmguard.NewProposalFixture(t, "third")
			var joins atomic.Int64
			_, _, dst := relayNodes(t, f, func(_, _ string, w http.ResponseWriter, r *http.Request, next http.HandlerFunc) {
				joins.Add(1)
				next(w, r)
			})
			q := f.Order
			request := q.Request
			switch what {
			case "no approval":
			case "not enrolled":
				q.Offer.Grant.Workload = uuid.NewString()
			case "locked":
				localProposal(t, dst, q)
				dst.Write.Forget()
			case "maintenance":
				localProposal(t, dst, q)
				require(t, os.WriteFile(filepath.Join(dst.Config.StateDir, "maintenance"), nil, 0600))
			case "missing relay":
				dst.StoppedVM.Relay = false
			case "other account":
				localProposal(t, dst, q)
				dst.Write, _ = queueLoginFor(t, "different")
			case "stale request":
				request = uuid.NewString()
			case "unknown host":
				q.Offer.Grant.Destination = uuid.NewString()
			case "live":
				q.Offer.Grant.KeepStopped = false
			case "empty":
				request = ""
			}
			switch what {
			case "not enrolled", "unknown host", "live", "maintenance", "locked":
				if dst.RecordStoppedProposal(t.Context(), proposalFor(q)) != tasks.ErrVMTask {
					t.Fatal("recorded an unauthorized local proposal")
				}
			case "stale request", "empty", "missing relay":
				localProposal(t, dst, q)
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			plan, err := dst.AgreeStoppedVM(ctx, request)
			if err != tasks.ErrVMTask || plan != (control.StoppedPlan{}) || joins.Load() != 0 || ctx.Err() != nil {
				t.Fatal("unsafe proposal admission", err)
			}
			f.Fenced(t)
		})
	}
}

func TestVMProposalWithdrawalBeforeReview(t *testing.T) {
	for _, at := range []string{"source", "destination", "new intent"} {
		t.Run(at, func(t *testing.T) {
			f := vmguard.NewProposalFixture(t, "third")
			dashboard, src, dst := relayNodes(t, f, nil)
			localProposal(t, src, f.Order)
			localProposal(t, dst, f.Order)
			ctx, stop := context.WithCancel(t.Context())
			_, done := relayWorkers(t, ctx, stop, src, dst)
			plan := relayAgreement(t, src, dst, f.Order, true)
			switch at {
			case "source":
				require(t, src.WithdrawStoppedProposal(ctx, f.Order.Request))
			case "destination":
				require(t, dst.WithdrawStoppedProposal(ctx, f.Order.Request))
			case "new intent":
				require(t, dst.WithdrawStoppedProposal(ctx, f.Order.Request))
				other := f.Order
				other.Offer.Grant.Transaction = uuid.NewString()
				if dst.RecordStoppedProposal(ctx, proposalFor(other)) == nil {
					t.Fatal("replaced withdrawn request")
				}
			}
			if _, err := dashboard.ReviewStoppedPlan(t.Context(), plan); err == nil {
				t.Fatal("an old order bypassed withdrawal")
			}
			f.Fenced(t)
			if len(queueState(t, src))+len(queueState(t, dst)) != 0 {
				t.Fatal("unexpected task")
			}
			stop()
			<-done
		})
	}
}

func TestVMProposalReviewEndsOnLock(t *testing.T) {
	for _, role := range []string{"dashboard", "source", "destination"} {
		t.Run(role, func(t *testing.T) {
			f := vmguard.NewQueueFixture(t, true)
			c, src, dst := pendingPair(t, f, nil)
			node := map[string]*control.Service{"dashboard": c, "source": src, "destination": dst}[role]
			adapter, reopen := queueLogin(t)
			node.Write = adapter
			plan := control.StoppedPlanFor(f.Order)
			approval, err := c.ReviewStoppedPlan(t.Context(), plan)
			require(t, err)
			require(t, reopen())
			accepted, err := c.ConfirmStoppedPlan(t.Context(), approval)
			if err == nil || accepted != (control.StoppedTasks{}) || len(queueState(t, src))+len(queueState(t, dst)) != 0 {
				t.Fatal("control lock did not withdraw the old review")
			}
			// Reopening the same account can request a fresh review. A cached
			// ticket from the previous interval must not poison the retry.
			fresh, err := c.ReviewStoppedPlan(t.Context(), plan)
			require(t, err)
			accepted, err = c.ConfirmStoppedPlan(t.Context(), fresh)
			require(t, err)
			if accepted.Source == "" || accepted.Destination == "" || len(queueState(t, src)) != 1 || len(queueState(t, dst)) != 1 {
				t.Fatal("fresh review missing")
			}
			f.Fenced(t)
		})
	}
}

func TestVMProposalRelayLockDuringJoin(t *testing.T) {
	for _, role := range []string{"source", "destination"} {
		t.Run(role, func(t *testing.T) {
			f := vmguard.NewProposalFixture(t, "third")
			adapter, reopen := queueLogin(t)
			var changed atomic.Bool
			_, src, dst := relayNodes(t, f, func(_, _ string, w http.ResponseWriter, r *http.Request, next http.HandlerFunc) {
				if r.URL.Path == "/v1/control/vm-ready" && !changed.Swap(true) {
					if err := reopen(); err != nil {
						t.Error(err)
					}
				}
				next(w, r)
			})
			if role == "source" {
				src.Write = adapter
			} else {
				dst.Write = adapter
			}
			localProposal(t, src, f.Order)
			localProposal(t, dst, f.Order)
			relayAgreement(t, src, dst, f.Order, false)
			if !changed.Load() {
				t.Fatal("did not reach the signed join")
			}
			for _, s := range []*control.Service{src, dst} {
				if _, err := s.StoppedVM.Resolve(t.Context(), f.Order.Request); err == nil {
					t.Fatal("published across a control lock")
				}
			}
			f.Fenced(t)
			relayAgreement(t, src, dst, f.Order, true)
		})
	}
}

func TestVMProposalWithdrawDuringRelayJoin(t *testing.T) {
	for _, fence := range []bool{true, false} {
		stage := "agreement"
		if fence {
			stage = "fence"
		}
		for _, role := range []string{"source", "destination"} {
			t.Run(stage+"/"+role, func(t *testing.T) {
				var f vmguard.QueueFixture
				if fence {
					f = vmguard.NewUnfencedFixture(t, "third")
				} else {
					f = vmguard.NewProposalFixture(t, "third")
				}
				var local atomic.Pointer[control.Service]
				var changed atomic.Bool
				_, src, dst := relayNodes(t, f, func(_, actor string, w http.ResponseWriter, r *http.Request, next http.HandlerFunc) {
					s := local.Load()
					if s != nil && actor == s.NodeID() && r.URL.Path == "/v1/control/vm-ready" && !changed.Swap(true) {
						if err := s.WithdrawStoppedProposal(t.Context(), f.Order.Request); err != nil {
							t.Error("withdrawal blocked by active join", err)
						}
					}
					next(w, r)
				})
				if role == "source" {
					local.Store(src)
				} else {
					local.Store(dst)
				}
				localProposal(t, src, f.Order)
				localProposal(t, dst, f.Order)
				if fence {
					relayFence(t, src, dst, f.Order, false)
				} else {
					relayAgreement(t, src, dst, f.Order, false)
				}
				if !changed.Load() {
					t.Fatal("did not reach the signed join")
				}
				for _, s := range []*control.Service{src, dst} {
					if _, err := s.StoppedVM.Resolve(t.Context(), f.Order.Request); err == nil {
						t.Fatal("published after withdrawal")
					}
				}
				if local.Load().RecordStoppedProposal(t.Context(), proposalFor(f.Order)) != tasks.ErrVMTask {
					t.Fatal("withdrawn proposal reactivated")
				}
				if fence {
					f.Unfenced(t)
				} else {
					f.Fenced(t)
				}
			})
		}
	}
}

func TestVMProposalFenceRefusesBeforeJoin(t *testing.T) {
	f := vmguard.NewUnfencedFixture(t, "third")
	var joins atomic.Int64
	_, src, dst := relayNodes(t, f, func(_, _ string, w http.ResponseWriter, r *http.Request, next http.HandlerFunc) {
		joins.Add(1)
		next(w, r)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	q := proposalFor(f.Order)
	for _, s := range []*control.Service{src, dst} {
		if s.FenceStoppedVM(ctx, q) != tasks.ErrVMTask {
			t.Fatal("missing approval")
		}
		localProposal(t, s, f.Order)
		other := q
		other.Intent.Transaction = uuid.NewString()
		if s.FenceStoppedVM(ctx, other) != tasks.ErrVMTask {
			t.Fatal("accepted changed local decision")
		}
	}
	if _, err := src.AgreeStoppedVM(ctx, q.Request); err != tasks.ErrVMTask {
		t.Fatal("accepted measurement before fencing")
	}
	require(t, os.WriteFile(filepath.Join(dst.Config.StateDir, "maintenance"), nil, 0600))
	if dst.FenceStoppedVM(ctx, q) != tasks.ErrVMTask {
		t.Fatal("accepted maintenance")
	}
	src.Write.Forget()
	if src.FenceStoppedVM(ctx, q) != tasks.ErrVMTask || joins.Load() != 0 || ctx.Err() != nil {
		t.Fatal("locked controls or unsafe relay contact")
	}
	f.Unfenced(t)
}

func TestVMProposalFenceCompatibility(t *testing.T) {
	for _, when := range []string{"before join", "after join"} {
		t.Run(when, func(t *testing.T) {
			f := vmguard.NewUnfencedFixture(t, "third")
			var joins, rejected atomic.Int64
			check := f.Preflight
			f.Preflight = func(ctx context.Context, q vmguard.StoppedProposal) error {
				if when == "before join" || joins.Load() == 2 {
					rejected.Add(1)
					return os.ErrPermission
				}
				return check(ctx, q)
			}
			_, src, dst := relayNodes(t, f, func(_, _ string, w http.ResponseWriter, r *http.Request, next http.HandlerFunc) {
				if r.URL.Path == "/v1/control/vm-ready" {
					joins.Add(1)
				}
				next(w, r)
			})
			localProposal(t, src, f.Order)
			localProposal(t, dst, f.Order)
			relayFence(t, src, dst, f.Order, false)
			if rejected.Load() == 0 || (when == "before join") != (joins.Load() == 0) {
				t.Fatal("host compatibility check at wrong phase")
			}
			f.Unfenced(t)
		})
	}
}
