package vmguard_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/control"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmguard"
	"github.com/google/uuid"
)

// Keep both workers paused to inspect the exact submission boundary.
// The restart test runs the same submissions with the real workers.
func pendingPair(t *testing.T, f vmguard.QueueFixture, relay signedRelay) (*control.Service, *control.Service, *control.Service) {
	t.Helper()
	left, right := queueNode(t, f, true, nil), queueNode(t, f, false, nil)
	for _, s := range []*control.Service{left, right} {
		s.Jobs.CanExecute = func() bool { return false }
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); s.Jobs.Run(ctx) }()
		t.Cleanup(func() { cancel(); <-done })
		await(t, func() bool { _, err := s.Jobs.Busy(); return err == nil })
	}
	return signedDashboard(t, f, left, right, relay), left, right
}

func queueState(t *testing.T, s *control.Service) []tasks.Task {
	t.Helper()
	mux := http.NewServeMux()
	s.Jobs.Register(mux)
	out := httptest.NewRecorder()
	mux.ServeHTTP(out, httptest.NewRequest("GET", "/tasks", nil))
	if out.Code != 200 {
		t.Fatal("missing task history")
	}
	var rows []tasks.Task
	require(t, json.Unmarshal(out.Body.Bytes(), &rows))
	return rows
}

func TestVMOrderLostAnswerFindsOnlyAcceptedTasks(t *testing.T) {
	for _, atSource := range []bool{false, true} {
		label := "destination"
		if atSource {
			label = "source"
		}
		t.Run(label, func(t *testing.T) {
			f := vmguard.NewQueueFixture(t, true)
			g := f.Order.Offer.Grant
			var lost, exposed, duplicated atomic.Bool
			var submitted atomic.Int32
			c, left, right := pendingPair(t, f, func(node string, next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, _ := io.ReadAll(r.Body)
					r.Body = io.NopCloser(bytes.NewReader(body))
					var envelope struct {
						Action string `json:"action"`
					}
					if r.URL.Path != "/v1/control/vm-order" || r.Header.Get(control.SignatureHeader) == "" || json.Unmarshal(body, &envelope) != nil {
						exposed.Store(true)
					}
					recorder := httptest.NewRecorder()
					again := r.Clone(r.Context())
					again.Body = io.NopCloser(bytes.NewReader(body))
					next.ServeHTTP(recorder, r)
					if recorder.Code == 200 && recorder.Header().Get(control.AnswerHeader) == "" {
						exposed.Store(true)
					}
					for _, s := range []string{f.Order.Offer.Manifest.SHA256, g.Digest, g.Workload, g.Transaction, "Principal", "StateDir", "AccessReview", "Revision", "Authorization", "test administrator"} {
						if bytes.Contains(body, []byte(s)) || strings.Contains(recorder.Body.String(), s) {
							exposed.Store(true)
						}
					}
					if envelope.Action == "confirm" {
						submitted.Add(1)
						dupe := httptest.NewRecorder()
						next.ServeHTTP(dupe, again)
						if dupe.Code == 200 {
							duplicated.Store(true)
						}
						if (node == g.Source) == atSource {
							lost.Store(true)
							// Hide the valid response after the job is durable. An unsigned
							// failure from a relay is not evidence that no job exists.
							http.Error(w, "private error marker", http.StatusBadGateway)
							return
						}
					}
					for k, values := range recorder.Header() {
						w.Header()[k] = values
					}
					w.WriteHeader(recorder.Code)
					_, _ = w.Write(recorder.Body.Bytes())
				})
			})
			plan := control.StoppedPlanFor(f.Order)
			ctx := t.Context()
			approval, err := c.ReviewStoppedPlan(ctx, plan)
			require(t, err)
			result, err := c.ConfirmStoppedPlan(ctx, approval)
			if !errors.Is(err, control.ErrVMSubmission) || !lost.Load() || strings.Contains(err.Error(), "marker") || result.Source != "" || (result.Destination != "") != atSource {
				t.Fatal("unknown acceptance reported incorrectly")
			}
			if _, err := c.ConfirmStoppedPlan(ctx, approval); err == nil {
				t.Fatal("issued approval twice")
			}
			found, err := c.LookupStoppedTasks(ctx, plan)
			if (err == nil) != atSource || found.Destination == "" || (found.Source != "") != atSource || atSource && found.Destination != result.Destination {
				t.Fatal("uncertain submission could not be reconciled", err)
			}
			a, b := queueState(t, left), queueState(t, right)
			if len(b) != 1 || b[0].ID != found.Destination || len(a) > 1 || (len(a) == 1) != atSource || atSource && a[0].ID != found.Source || int(submitted.Load()) != len(a)+len(b) || exposed.Load() || duplicated.Load() {
				t.Fatal("duplicate, unconfirmed source dispatch or private data exposed")
			}
		})
	}
}

func TestVMOrderRequiresUnchangedSignedReviewOnBothEndpoints(t *testing.T) {
	for _, why := range []string{"unsigned", "request", "reply", "dashboard-link", "receiving-link", "second-node", "locked", "placement", "controller", "reference", "no-runtime"} {
		t.Run(why, func(t *testing.T) {
			f := vmguard.NewQueueFixture(t, true)
			g := f.Order.Offer.Grant
			c, left, right := pendingPair(t, f, func(node string, next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if node == g.Source {
						switch why {
						case "unsigned":
							r.Header.Del(control.SignatureHeader)
						case "request":
							raw, _ := io.ReadAll(r.Body)
							r.Body = io.NopCloser(bytes.NewReader(bytes.ReplaceAll(raw, []byte(f.Order.Request), []byte(uuid.NewString()))))
						case "reply":
							rec := httptest.NewRecorder()
							next.ServeHTTP(rec, r)
							w.Header().Set(control.AnswerHeader, rec.Header().Get(control.AnswerHeader))
							w.WriteHeader(rec.Code)
							_, _ = w.Write(bytes.ReplaceAll(rec.Body.Bytes(), []byte(f.Order.Reference()), []byte(strings.Repeat("a", 64))))
							return
						}
					}
					next.ServeHTTP(w, r)
				})
			})
			plan := control.StoppedPlanFor(f.Order)
			if why == "reference" {
				plan.Reference = strings.Repeat("0", 64)
			}
			if why == "controller" {
				plan.Source = c.NodeID()
			}
			if why == "no-runtime" {
				left.StoppedVM = nil
			}
			ctx := t.Context()
			approval, err := c.ReviewStoppedPlan(ctx, plan)
			change := func(node *control.Service, actor string) {
				grant, err := federation.AccessFor(node.Config.StateDir, actor)
				require(t, err)
				require(t, federation.SetAccess(node.Config.StateDir, grant))
			}
			switch why {
			case "dashboard-link":
				require(t, err)
				change(c, g.Source)
			case "receiving-link":
				require(t, err)
				change(right, c.NodeID())
			case "second-node":
				require(t, err)
				change(left, g.Destination)
			case "locked":
				require(t, err)
				left.Write.Forget()
			case "placement":
				require(t, err)
				original := left.StoppedVM.Resolve
				left.StoppedVM.Resolve = func(ctx context.Context, key string) (vmguard.StoppedOrder, error) {
					o, err := original(ctx, key)
					o.To[9] ^= 1
					return o, err
				}
			default:
				if err == nil {
					t.Fatal("review unexpectedly succeeded")
				}
			}
			if _, e := c.ConfirmStoppedPlan(ctx, approval); e == nil || len(queueState(t, left))+len(queueState(t, right)) != 0 {
				t.Fatal("submitted a job despite failed prechecks")
			}
		})
	}
}
