package vmguard_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/control"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmguard"
)

type mockMOS string

func (m mockMOS) RoundTrip(r *http.Request) (*http.Response, error) {
	status := http.StatusForbidden
	if r.Header.Get("Authorization") == "Bearer "+string(m) && r.Method == http.MethodGet {
		status = http.StatusOK
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader("[]"))}, nil
}

type countedWire struct {
	net.Conn
	sent atomic.Int64
	stop context.CancelFunc
}

func (w *countedWire) Write(b []byte) (int, error) {
	if w.stop != nil && w.sent.Load()+int64(len(b)) > 400000 {
		w.stop()
		w.Conn.Close()
		return 0, net.ErrClosed
	}
	n, err := w.Conn.Write(b)
	w.sent.Add(int64(n))
	return n, err
}

func require(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func await(t *testing.T, fn func() bool) {
	t.Helper()
	for until := time.Now().Add(10 * time.Second); time.Now().Before(until); {
		if fn() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("task state timed out")
}

func queueNode(t *testing.T, f vmguard.QueueFixture, left bool, wire net.Conn) *control.Service {
	t.Helper()
	g := f.Order.Offer.Grant
	dir, native, node := f.Left, f.Send, g.Source
	if !left {
		dir, native, node = f.Right, f.Receive, g.Destination
	}
	claims, _ := json.Marshal(map[string]any{"role": "admin", "id": "example", "exp": time.Now().Add(time.Hour).Unix(), "nonce": time.Now().UnixNano()})
	session := "fixture." + base64.RawURLEncoding.EncodeToString(claims) + ".test"
	adapter := inventory.WithTransport("http://127.0.0.1/api/v1", mockMOS(session))
	require(t, adapter.UseSession(session))
	platform := &control.StoppedPlatform{Native: native,
		Current: func(ctx context.Context, o vmguard.StoppedOrder) error {
			if o != f.Order {
				return tasks.ErrVMTask
			}
			return ctx.Err()
		},
		Source:  func(context.Context, vmguard.StoppedOrder) (vmguard.StoppedSource, error) { return f.Source, nil },
		Target:  func(context.Context, vmguard.StoppedOrder) (vmguard.StoppedTarget, error) { return f.Target, nil },
		Connect: func(context.Context, vmguard.StoppedOrder) (net.Conn, error) { return wire, nil },
	}
	s := &control.Service{Config: dir, Write: adapter, Jobs: tasks.NewService(dir, nil), NodeID: func() string { return node }, StoppedVM: platform}
	s.Jobs.CanExecute = adapter.Available
	s.Jobs.Execute = s.Execute
	return s
}

// Simulate prior remote authentication and keep the real decision,
// task and execution checks on both sides.
func remoteQueue(t *testing.T, ctx context.Context, f vmguard.QueueFixture, s *control.Service, left bool) tasks.Task {
	t.Helper()
	o := f.Order
	proof, err := s.Write.AdministratorProof(ctx, o.Request)
	require(t, err)
	a, err := federation.AccessFor(s.Config.StateDir, o.Initiator)
	require(t, err)
	q := vmguard.StoppedRequest{StateDir: s.Config.StateDir, Principal: proof, Order: o, Authorize: s.StoppedVM.Current}
	var r vmguard.StoppedReview
	if left {
		r, err = f.Source.ReviewStopped(ctx, q)
	} else {
		r, err = f.Target.ReviewStopped(ctx, q)
	}
	require(t, err)
	rev, err := r.Confirm(ctx, q)
	require(t, err)
	j := tasks.StoppedVM{Node: s.NodeID(), Principal: proof, AccessReview: a.Review, Order: o, Revision: rev}
	task, err := s.Jobs.EnqueueStoppedVM(ctx, j)
	require(t, err)
	return task
}

func TestStoppedVMTaskAcrossWorkerRestart(t *testing.T) {
	for _, third := range []bool{false, true} {
		t.Run(fmt.Sprint("third=", third), func(t *testing.T) {
			f := vmguard.NewQueueFixture(t, third)
			var source, destination tasks.Task
			for attempt := range 2 {
				ctx, stop := context.WithCancel(t.Context())
				t.Cleanup(stop)
				a, b := net.Pipe()
				t.Cleanup(func() { a.Close(); b.Close() })
				wire := &countedWire{Conn: a}
				if attempt == 0 {
					wire.stop = stop
				}
				left := queueNode(t, f, true, wire)
				right := queueNode(t, f, false, b)
				var group sync.WaitGroup
				events := make(chan string, 2)
				for _, s := range []*control.Service{left, right} {
					s.Jobs.Notify = func(_ context.Context, id, op, state string) { events <- id + " " + state }
					group.Add(1)
					go func() { defer group.Done(); s.Jobs.Run(ctx) }()
				}
				done := make(chan struct{})
				go func() { group.Wait(); close(done) }()
				t.Cleanup(func() { stop(); a.Close(); b.Close(); <-done })
				if attempt == 0 {
					await(t, func() bool { _, l := left.Jobs.Busy(); _, r := right.Jobs.Busy(); return l == nil && r == nil })
					if third {
						source = remoteQueue(t, ctx, f, left, true)
					} else {
						review, err := left.ReviewStoppedVM(ctx, f.Order)
						require(t, err)
						source, err = left.ConfirmStoppedVM(ctx, f.Order, review)
						require(t, err)
						repeated, err := left.ConfirmStoppedVM(ctx, f.Order, review)
						require(t, err)
						if !source.Fresh || repeated.Fresh || repeated.ID != source.ID {
							t.Fatal("approval replay created another task")
						}
					}
					destination = remoteQueue(t, ctx, f, right, false)
					select {
					case <-done:
					case <-time.After(12 * time.Second):
						t.Fatal("worker interruption did not occur")
					}
					if len(events) > 0 {
						t.Fatal("interruption recorded as completion")
					}
					f.Verify(t, false)
				} else {
					seen := map[string]bool{}
					for range 2 {
						select {
						case event := <-events:
							seen[event] = true
						case <-time.After(12 * time.Second):
							t.Fatal("recovered tasks did not finish")
						}
					}
					if !seen[source.ID+" succeeded"] || !seen[destination.ID+" succeeded"] {
						t.Fatal("original task identities did not finish", seen)
					}
					if wire.sent.Load() >= f.Order.Offer.Manifest.Length-100000 {
						t.Fatal("worker copied disk again")
					}
					stop()
					<-done
					f.Verify(t, true)
				}
			}
		})
	}
}
