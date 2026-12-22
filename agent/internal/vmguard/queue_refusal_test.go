package vmguard_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmguard"
)

func TestStoppedVMTaskBlockedBeforeOpeningRelay(t *testing.T) {
	for _, why := range []string{"withdrawn", "wrong-revision", "regranted", "session-locked", "host-changed", "lost-order", "lock-during-connect", "reopen-during-connect", "approval-withdrawn", "relay-error"} {
		t.Run(why, func(t *testing.T) {
			f := vmguard.NewQueueFixture(t, true)
			ctx, stop := context.WithCancel(t.Context())
			a, b := net.Pipe()
			defer b.Close()
			defer a.Close()
			left := queueNode(t, f, true, a)
			var reopen func() error
			if why == "reopen-during-connect" {
				left.Write, reopen = queueLogin(t)
				left.Jobs.CanExecute = left.Write.Available
			}
			o := f.Order
			var calls atomic.Int32
			left.StoppedVM.Connect = func(context.Context, vmguard.StoppedOrder) (net.Conn, error) {
				calls.Add(1)
				if why == "lock-during-connect" {
					left.Write.Forget()
					return a, nil
				}
				if why == "reopen-during-connect" {
					return a, reopen()
				}
				return a, errors.New("private transport marker")
			}
			if why == "host-changed" {
				left.StoppedVM.Current = func(context.Context, vmguard.StoppedOrder) error { return errors.New("private mapping marker") }
			}
			result := make(chan string, 1)
			left.Jobs.Notify = func(_ context.Context, id, op, state string) { result <- state }
			done := make(chan struct{})
			go func() { defer close(done); left.Jobs.Run(ctx) }()
			defer func() { stop(); a.Close(); <-done }()
			await(t, func() bool { _, err := left.Jobs.Busy(); return err == nil })
			proof, err := left.Write.AdministratorProof(ctx, o.Request)
			require(t, err)
			q := vmguard.StoppedRequest{Session: left.Write.AccessRevision(), StateDir: left.Config.StateDir, Principal: proof, Order: o, Authorize: func(ctx context.Context, _ vmguard.StoppedOrder) error { return ctx.Err() }}
			r, err := f.Source.ReviewStopped(ctx, q)
			require(t, err)
			revision, err := r.Confirm(ctx, q)
			require(t, err)
			grant, err := federation.AccessFor(left.Config.StateDir, o.Initiator)
			require(t, err)
			switch why {
			case "withdrawn":
				require(t, r.Withdraw(revision))
			case "wrong-revision":
				revision[0] ^= 1
			case "regranted":
				require(t, federation.SetAccess(left.Config.StateDir, grant))
			case "session-locked":
				left.Write.Forget()
			case "lost-order":
				f.WithholdOrder(t)
			case "approval-withdrawn":
				require(t, left.WithdrawStoppedProposal(ctx, o.Request))
			}
			job := tasks.StoppedVM{Node: left.NodeID(), Principal: proof, Order: o, AccessReview: grant.Review, Revision: revision}
			task, err := left.Jobs.EnqueueStoppedVM(ctx, job)
			require(t, err)
			mux := http.NewServeMux()
			left.Jobs.Register(mux)
			detail := func() tasks.Detail {
				t.Helper()
				out := httptest.NewRecorder()
				mux.ServeHTTP(out, httptest.NewRequest("GET", "/tasks/"+task.ID, nil))
				if out.Code != 200 {
					t.Fatal("task unavailable")
				}
				var d tasks.Detail
				require(t, json.Unmarshal(out.Body.Bytes(), &d))
				for _, item := range []string{"private transport", "private mapping", proof, grant.Review, o.Offer.Manifest.SHA256, "Revision"} {
					if strings.Contains(out.Body.String(), item) {
						t.Fatal("private information in visible history")
					}
				}
				return d
			}
			if why == "session-locked" {
				if d := detail(); d.State != "queued" {
					t.Fatal("worker ignored lock")
				}
				if _, err = left.Jobs.CancelQueued(task.ID, "local-console"); err != nil {
					t.Fatal(err)
				}
				if d := detail(); d.State != "cancelled" {
					t.Fatal("cancellation lost")
				}
			} else {
				select {
				case state := <-result:
					if state != "failed" || detail().State != "failed" {
						t.Fatal("unexpected result", state)
					}
				case <-time.After(6 * time.Second):
					t.Fatal("refusal timed out")
				}
			}
			expected := int32(0)
			if why == "relay-error" || why == "lock-during-connect" || why == "reopen-during-connect" {
				expected = 1
				if err := b.SetReadDeadline(time.Now().Add(time.Second)); err == nil {
					t.Fatal("relay left open")
				}
			}
			if calls.Load() != expected {
				t.Fatal("unexpected relay operation", calls.Load())
			}
			f.Fenced(t)
		})
	}
}
