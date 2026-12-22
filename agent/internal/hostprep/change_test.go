package hostprep

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
)

type localTest struct {
	r                              Receipt
	f                              Facts
	reads, calls, confirms, checks int
	afterReserve                   func(*Facts)
	applyErr, checkErr, confirmErr error
	alter                          func(*Result)
	refuse                         State
	cancel                         context.CancelFunc
}

func simulatedEngine(h *localTest) Engine {
	return Engine{Journal: h, Driver: h, Current: func(context.Context, string) bool { return true }}
}

func (h *localTest) LatestHost(ctx context.Context) (Receipt, error) { return h.r, ctx.Err() }
func (h *localTest) ReserveHost(ctx context.Context, r Receipt, previous string) error {
	if h.r.ID != previous || h.r.ID != "" && !h.r.Final() {
		return ErrBusy
	}
	if h.refuse == Reviewing {
		return ErrJournal
	}
	h.r = r
	if h.afterReserve != nil {
		h.afterReserve(&h.f)
	}
	return nil
}
func (h *localTest) AdvanceHost(ctx context.Context, r Receipt, next State) error {
	if ctx.Err() != nil || r != h.r || !r.Allows(next) || next == h.refuse {
		return ErrJournal
	}
	h.r.State = next
	return nil
}
func (h *localTest) Observe(context.Context, Request) (Facts, error) { h.reads++; return h.f, nil }
func (h *localTest) ApplyHost(_ context.Context, r Receipt, req Request) error {
	if r != h.r || r.State != Applying || h.reads < 2 || req.Operation != r.Operation {
		panic("unrecorded apply")
	}
	h.calls++
	if h.cancel != nil {
		h.cancel()
	}
	return h.applyErr
}
func (h *localTest) InspectHost(_ context.Context, r Receipt) (Result, error) {
	h.checks++
	if h.r != r {
		panic("wrong receipt")
	}
	v := Result{ID: r.ID, Node: r.Node, Target: r.Target, Settled: true}
	if r.Operation.IsBridge() {
		v.Segment, v.Peer, v.Management, v.Storage = true, true, true, true
		v.Settled = h.confirms == 1
		v.Confirmed = v.Settled
		v.RollbackArmed = !v.Settled
	} else {
		v.Registered, v.MountedExt4, v.Writable = true, true, true
		v.FreeMiB = r.RequiredMiB
		if r.Operation == Mount {
			v.Pool = &MountedPool{target: r.Target, free: v.FreeMiB}
		}
	}
	if h.alter != nil {
		h.alter(&v)
	}
	return v, h.checkErr
}
func (h *localTest) ConfirmNetwork(_ context.Context, r Receipt) error {
	if h.r != r || r.State != Confirming || !r.Operation.IsBridge() || h.checks != 1 {
		panic("wrong confirmation")
	}
	h.confirms++
	return h.confirmErr
}

func attempt(t *testing.T, op Operation, edit func(*localTest)) (*localTest, Receipt, error) {
	t.Helper()
	r, f := fixture(op)
	h := &localTest{f: f}
	v, proof, _ := Evaluate(r, f)
	typed := ""
	if op == Create {
		typed = v.Identity
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if edit != nil {
		edit(h)
	}
	if h.cancel != nil {
		h.cancel = cancel
	}
	got, err := simulatedEngine(h).Submit(ctx, f.Node, "mos-admin/operator", r, proof, typed, "")
	return h, got, err
}

func TestHostChangeVerification(t *testing.T) {
	for _, op := range []Operation{Bridge, UntaggedBridge, Mount, Create} {
		h, r, err := attempt(t, op, nil)
		if err != nil || h.calls != 1 || r != h.r || r.State != Applied {
			t.Fatal(op, h, r, err)
		}
		if op.IsBridge() && (h.confirms != 1 || h.checks != 2) || !op.IsBridge() && (h.confirms != 0 || h.checks != 1) {
			t.Fatal(op, h)
		}
		if done, err := simulatedEngine(h).Reconcile(t.Context(), r.Node, r.ID); done != r || err != nil || h.calls != 1 {
			t.Fatal(done, err)
		}
		for _, edit := range []func(*Facts){
			func(f *Facts) { f.Revision = strings.Repeat("9", 64) }, func(f *Facts) { f.Node = uuid.NewString() },
			func(f *Facts) { f.Boot = uuid.NewString() }, func(f *Facts) { f.Idle = false },
			func(f *Facts) {
				if f.Link != nil {
					f.Link.MAC = "02:00:00:00:00:55"
				} else {
					f.Disk.WWN = "0x500000000000000a"
				}
			},
		} {
			h, r, err := attempt(t, op, func(h *localTest) { h.afterReserve = edit })
			if err != ErrChanged || r.State != Cancelled || h.calls != 0 {
				t.Fatal(op, r, h, err)
			}
		}
	}
}

func TestHostChangeDoesNotTrustPartialSuccess(t *testing.T) {
	for _, op := range []Operation{Bridge, UntaggedBridge, Mount, Create} {
		bad := []func(*Result){func(v *Result) { v.ID = uuid.NewString() }, func(v *Result) { v.Node = uuid.NewString() }, func(v *Result) { v.Target = strings.Repeat("e", 64) }}
		if op.IsBridge() {
			bad = append(bad, func(v *Result) { v.Peer = false }, func(v *Result) { v.Management = false }, func(v *Result) { v.Storage = false }, func(v *Result) { v.Segment = false }, func(v *Result) { v.RollbackArmed = false }, func(v *Result) { v.Confirmed = true; v.Settled = true; v.RollbackArmed = false })
		} else {
			bad = append(bad, func(v *Result) { v.Writable = false }, func(v *Result) { v.Registered = false }, func(v *Result) { v.MountedExt4 = false }, func(v *Result) { v.FreeMiB-- }, func(v *Result) { v.Settled = false })
		}
		for i, wrong := range bad {
			h, r, err := attempt(t, op, func(h *localTest) { h.alter = wrong })
			if err != ErrUncertain || h.calls != 1 || h.confirms != 0 || r.State != Inspect {
				t.Fatal(op, i, r, err)
			}
		}
	}
}

func TestInspectionCannotSubstituteForNetworkConfirmation(t *testing.T) {
	h, r, err := attempt(t, Bridge, func(h *localTest) {
		h.alter = func(v *Result) { v.Settled, v.Confirmed, v.RollbackArmed = true, true, false }
	})
	if err != ErrUncertain || r.State != Inspect || r.Allows(Applied) {
		t.Fatal("accepted premature network confirmation", r, err)
	}
	if got, err := simulatedEngine(h).Reconcile(t.Context(), r.Node, r.ID); err != ErrUncertain || got.Final() || h.calls != 1 || h.confirms != 0 {
		t.Fatal("inspection replaced the missing confirmation", got, err)
	}
	r.State = Applying
	if r.Allows(Applied) {
		t.Fatal("network accepted without a confirmation record")
	}
}

func TestHostConflictingEffectsRequireInspection(t *testing.T) {
	for _, wrong := range []func(*Result){
		func(v *Result) { v.FreeMiB = 1 },
		func(v *Result) { v.Registered = true },
		func(v *Result) { v.MountedExt4 = true },
		func(v *Result) { v.Writable = true },
		func(v *Result) { v.Pool = &MountedPool{target: v.Target} },
	} {
		h, r, err := attempt(t, Bridge, func(h *localTest) { h.alter = wrong })
		if err != ErrUncertain || r.State != Inspect || h.confirms != 0 {
			t.Fatal("confirmed network with unexpected pool evidence")
		}
		h.alter = func(v *Result) {
			v.Settled, v.OriginalRestored, v.RollbackArmed = true, true, false
			wrong(v)
		}
		if _, err := simulatedEngine(h).Reconcile(t.Context(), r.Node, r.ID); err != ErrUncertain || h.r.State != Inspect || h.confirms != 0 {
			t.Fatal("unexpected pool evidence cleared a pending network change")
		}
	}
	for _, op := range []Operation{Mount, Create} {
		for _, wrong := range []func(*Result){
			func(v *Result) { v.Segment = true },
			func(v *Result) { v.Management = true },
			func(v *Result) { v.Peer = true },
			func(v *Result) { v.Storage = true },
			func(v *Result) { v.Confirmed = true },
			func(v *Result) { v.RollbackArmed = true },
		} {
			h, r, err := attempt(t, op, func(h *localTest) { h.alter = wrong })
			if err != ErrUncertain || r.State != Inspect || h.confirms != 0 {
				t.Fatal("pool change accepted network evidence")
			}
		}
		h, r, err := attempt(t, op, func(h *localTest) {
			h.alter = func(v *Result) { v.NoEffect = true }
		})
		if err != ErrUncertain || r.State != Inspect {
			t.Fatal("accepted a mounted target with a no-effect claim", r, err)
		}
		h.alter = func(v *Result) {
			v.NoEffect, v.Registered, v.MountedExt4, v.Writable, v.FreeMiB = true, false, false, false, 0
			v.Pool = nil
		}
		if got, err := simulatedEngine(h).Reconcile(t.Context(), r.Node, r.ID); err != nil || got.State != Restored || h.calls != 1 {
			t.Fatal("no-effect evidence could not resolve the original operation", got, err)
		}
	}
}

func TestLostRepliesDoNotRepeatChanges(t *testing.T) {
	lost := errors.New("private native error")
	for _, op := range []Operation{Bridge, UntaggedBridge, Mount, Create} {
		for _, edit := range []func(*localTest){
			func(h *localTest) { h.cancel = func() {} },
			func(h *localTest) { h.applyErr = lost },
			func(h *localTest) { h.checkErr = lost },
		} {
			h, r, err := attempt(t, op, edit)
			if err != ErrUncertain || r.Final() || h.calls != 1 || h.confirms != 0 {
				t.Fatal(op, h, r, err)
			}
			restart := simulatedEngine(h)
			if _, err := restart.Reconcile(t.Context(), r.Node, uuid.NewString()); err != ErrJournal {
				t.Fatal("unrelated recovery")
			}
			h.checkErr = nil
			want := Applied
			if op.IsBridge() {
				if _, err := restart.Reconcile(t.Context(), r.Node, r.ID); err != ErrUncertain || h.confirms != 0 {
					t.Fatal("confirmed on reconnect")
				}
				h.alter = func(v *Result) { v.Settled = true; v.RollbackArmed = false; v.OriginalRestored = true }
				want = Restored
			}
			got, err := restart.Reconcile(t.Context(), r.Node, r.ID)
			if err != nil || got.State != want || h.calls != 1 || h.confirms != 0 {
				t.Fatal(op, got, err)
			}
		}
	}
	h, r, err := attempt(t, Bridge, func(h *localTest) { h.confirmErr = lost })
	if err != ErrUncertain || h.confirms != 1 || r.State != Confirming {
		t.Fatal(r, err)
	}
	got, err := simulatedEngine(h).Reconcile(t.Context(), r.Node, r.ID)
	if err != nil || got.State != Applied || h.confirms != 1 || h.calls != 1 {
		t.Fatal(got, err)
	}
}

func TestJournalFailuresAndNoFormatRollback(t *testing.T) {
	for _, state := range []State{Reviewing, Applying, Confirming, Applied} {
		h, r, err := attempt(t, Bridge, func(h *localTest) { h.refuse = state })
		if err != ErrJournal || r.Final() || (state == Reviewing || state == Applying) && h.calls != 0 || state == Confirming && h.confirms != 0 {
			t.Fatal(state, h, r, err)
		}
	}
	h, r, err := attempt(t, Create, func(h *localTest) { h.alter = func(v *Result) { v.OriginalRestored = true } })
	if err != ErrUncertain || r.State != Inspect {
		t.Fatal(r, err)
	}
	if _, err := simulatedEngine(h).Reconcile(t.Context(), r.Node, r.ID); err != ErrUncertain || h.calls != 1 {
		t.Fatal("format treated as reversible")
	}
	req, f := fixture(Create)
	_, proof, _ := Evaluate(req, f)
	h = &localTest{f: f}
	for _, typed := range []string{"", "vdc", req.Pool.Name, "0x500000000000000a"} {
		if _, err := simulatedEngine(h).Submit(t.Context(), f.Node, "mos-admin/operator", req, proof, typed, ""); err != ErrChanged || h.calls != 0 {
			t.Fatal("missing exact confirmation")
		}
	}
}

func TestHostEffectAlwaysNeedsCurrentLogin(t *testing.T) {
	for _, tc := range []struct {
		name   string
		op     Operation
		expire int
		want   State
		writes int
		err    error
	}{
		{"no check", Mount, 0, "", 0, ErrChanged},
		{"before survey", Create, 1, "", 0, ErrChanged},
		{"after reservation", Mount, 2, Cancelled, 0, ErrChanged},
		{"after irreversible intent", Create, 3, Inspect, 0, ErrUncertain},
		{"before bridge confirmation", Bridge, 4, Inspect, 1, ErrUncertain},
		{"after confirmation intent", Bridge, 5, Confirming, 1, ErrUncertain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, f := fixture(tc.op)
			v, proof, _ := Evaluate(req, f)
			h := &localTest{f: f}
			engine := Engine{Driver: h, Journal: h}
			checks := 0
			const actor = "mos-admin/operator"
			if tc.expire > 0 {
				engine.Current = func(ctx context.Context, got string) bool {
					if got != actor || ctx.Err() != nil {
						t.Fatal("wrong login context")
					}
					checks++
					return checks < tc.expire
				}
			}
			typed := ""
			if tc.op == Create {
				typed = v.Identity
			}
			record, err := engine.Submit(t.Context(), f.Node, actor, req, proof, typed, "")
			if err != tc.err || checks != tc.expire || record.State != tc.want || h.r != record || h.calls != tc.writes || h.confirms != 0 {
				t.Fatalf("unexpected outcome %s checks %d writes %d confirms %d", record.State, checks, h.calls, h.confirms)
			}
			if record.ID != "" && !record.Final() {
				h.alter = func(v *Result) { v.Settled = false }
				engine.Current = nil
				if _, err := engine.Reconcile(t.Context(), f.Node, record.ID); err != ErrUncertain || h.calls != tc.writes || h.confirms != 0 {
					t.Fatal("unresolved change retried")
				}
			}
		})
	}
}

func TestRestorationNeedsAllOriginalNetworkPaths(t *testing.T) {
	for _, op := range []Operation{Bridge, UntaggedBridge} {
		for name, drop := range map[string]func(*Result){
			"management":    func(v *Result) { v.Management = false },
			"storage":       func(v *Result) { v.Storage = false },
			"peer":          func(v *Result) { v.Peer = false },
			"segment":       func(v *Result) { v.Segment = false },
			"contradiction": func(v *Result) { v.NoEffect = true },
		} {
			t.Run(string(op)+"/"+name, func(t *testing.T) {
				restored := func(v *Result) { v.Settled = true; v.RollbackArmed = false; v.OriginalRestored = true }
				h, r, err := attempt(t, op, func(h *localTest) {
					h.alter = func(v *Result) { restored(v); drop(v) }
				})
				if err != ErrUncertain || r.State != Inspect || h.confirms != 0 {
					t.Fatal("incomplete network considered restored")
				}
				if _, err := simulatedEngine(h).Reconcile(t.Context(), r.Node, r.ID); err != ErrUncertain {
					t.Fatal("inspection cleared an unverified path")
				}
				h.alter = restored
				if got, err := simulatedEngine(h).Reconcile(t.Context(), r.Node, r.ID); err != nil || got.State != Restored || h.calls != 1 || h.confirms != 0 {
					t.Fatal("verified original could not clear hold")
				}
			})
		}
	}
}
