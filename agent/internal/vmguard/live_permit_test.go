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
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

func liveTask(t *testing.T, order migration.LiveOrder) LiveRequest {
	t.Helper()
	plan, err := order.Plan()
	must(t, err)
	return LiveRequest{Task: uuid.NewString(), Principal: "private test operator", Session: 7, Review: plan.Review,
		Active: func(ctx context.Context, task, principal string, actual migration.LiveOrder) error {
			if actual != order {
				return ErrTransfer
			}
			return ctx.Err()
		}}
}

type authorizedLive struct {
	liveMembers
	a, b                LiveAgreement
	leftTask, rightTask LiveRequest
	order               migration.LiveOrder
}

func liveConsents(t *testing.T, ctx context.Context, who string) authorizedLive {
	t.Helper()
	m := liveGroup(t, who)
	a, b := m.pair(t, ctx)
	o := exchangeLive(t, ctx, a, b, true)
	return authorizedLive{m, a, b, liveTask(t, o), liveTask(t, o), o}
}

func confirmLive(t *testing.T, ctx context.Context, a LiveAgreement, q LiveRequest) (LiveReview, [32]byte) {
	t.Helper()
	r, err := a.ReviewLive(ctx, q)
	must(t, err)
	must(t, r.Recheck(ctx, q))
	id, err := r.Confirm(ctx, q)
	must(t, err)
	if id == ([32]byte{}) || r.Recheck(ctx, q) == nil {
		t.Fatal("unconsumed ticket")
	}
	if _, err := r.Confirm(ctx, q); err == nil {
		t.Fatal("repeated confirmation")
	}
	return r, id
}

func TestLivePermitsIndependentRestartAndWithdrawal(t *testing.T) {
	for _, who := range []string{"source", "destination", "dashboard"} {
		t.Run(who, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			c := liveConsents(t, ctx, who)
			a, b := c.pair(t, ctx)
			if _, err := a.ReviewLive(ctx, c.leftTask); err == nil {
				t.Fatal("created consent without agreement")
			}
			request, local := confirmLive(t, ctx, c.a, c.leftTask)
			if _, err := b.ResumeLive(ctx, c.rightTask, local); err == nil {
				t.Fatal("source authorized receiver")
			}
			receiver, remote := confirmLive(t, ctx, c.b, c.rightTask)
			if local == remote {
				t.Fatal("shared decision")
			}
			c.leftTask.Session++
			c.rightTask.Session++
			sender, err := a.ResumeLive(ctx, c.leftTask, local)
			must(t, err)
			dst, err := b.ResumeLive(ctx, c.rightTask, remote)
			must(t, err)
			if _, err := a.ResumeLive(ctx, c.leftTask, remote); err == nil {
				t.Fatal("wrong local generation")
			}
			offer, err := sender.Offer(ctx)
			must(t, err)
			slot, err := dst.Reserve(ctx, c.p.Intent.Source, offer)
			must(t, err)
			// Restoring an approved task must not require the original
			// launch to still be in the pre-review owner phase.
			a, b = c.pair(t, ctx)
			src, err := a.ResumeLive(ctx, c.leftTask, local)
			must(t, err)
			reopened, err := b.ResumeLive(ctx, c.rightTask, remote)
			must(t, err)
			ch, err := src.checkedChannel(ctx)
			must(t, err)
			response, err := reopened.checkedChannel(ctx)
			must(t, err)
			if ch.Plan != response.Plan || ch.Plan.Review != c.leftTask.Review {
				t.Fatal("restored wrong channel")
			}
			if _, err := src.Offer(ctx); err == nil {
				t.Fatal("restart repeated offer")
			}
			if _, err := reopened.Reserve(ctx, ch.Plan.Source, offer); err == nil {
				t.Fatal("restart repeated reservation")
			}
			must(t, request.Withdraw(local))
			must(t, receiver.Withdraw(remote))
			if _, err := sender.checkedChannel(ctx); err == nil {
				t.Fatal("initial handle survived withdrawal")
			}
			if _, err := src.checkedChannel(ctx); err == nil {
				t.Fatal("reopened handle survived withdrawal")
			}
			if _, err := b.ResumeLive(ctx, c.rightTask, remote); err == nil {
				t.Fatal("reopened withdrawn permission")
			}
			if response.Current(ctx, c.p.Request, c.p.Initiator, ch.Plan) == nil {
				t.Fatal("issued channel still current")
			}
			if request.Withdraw(local) == nil {
				t.Fatal("withdrew same generation twice")
			}
			state, err := c.x.b.guard.RecoverLive(ch.Plan)
			must(t, err)
			if state.Offer != offer || state.DispatchRecorded {
				t.Fatal("changed source state")
			}
			g, err := c.d.disk.Registration.Guard(c.ledger, ch.Plan.Workload, c.dst.read(t))
			must(t, err)
			state, err = g.RecoverLive(ch.Plan)
			must(t, err)
			if state.Slot != slot {
				t.Fatal("lost receiver state")
			}
			if _, err := g.ReserveStart(); err == nil {
				t.Fatal("withdrawal allowed a start")
			}
		})
	}
}

func TestLivePermitsLocalPrivacyAndDecisionScope(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	c := liveConsents(t, ctx, "dashboard")
	q := c.leftTask
	r, id := confirmLive(t, ctx, c.a, q)
	s, err := c.a.storage()
	must(t, err)
	if s.store.dir != c.x.b.l.Dir {
		t.Fatal("wrong storage")
	}
	private := []string{q.Principal, q.Task, c.p.Initiator, c.p.Intent.Source, c.p.Intent.Workload, c.dst.a.UUID, c.dst.a.Name, c.dst.a.Pool, s.store.dir}
	for _, name := range []string{c.a.recordName(), s.store.name} {
		path := filepath.Join(s.store.dir, name)
		body, err := os.ReadFile(path)
		must(t, err)
		info, err := os.Lstat(path)
		must(t, err)
		if info.Mode() != 0600 || len(body) == 0 {
			t.Fatal("unprotected approval")
		}
		for _, text := range private {
			if bytes.Contains(body, []byte(text)) {
				t.Fatal("private detail persisted")
			}
		}
	}
	for _, value := range []any{q, r, s} {
		raw, err := json.Marshal(value)
		must(t, err)
		if string(raw) != "{}" {
			t.Fatal("private decision serialized")
		}
		for _, text := range private {
			if strings.Contains(fmt.Sprintf("%v %#v", value, value), text) {
				t.Fatal("diagnostic exposed a decision")
			}
		}
	}
	for _, edit := range []func(*LiveRequest){
		func(q *LiveRequest) { q.Task = uuid.NewString() },
		func(q *LiveRequest) { q.Principal += " changed" },
		func(q *LiveRequest) { q.Principal = " " },
		func(q *LiveRequest) { q.Principal = "\xff" },
		func(q *LiveRequest) { q.Principal = strings.Repeat("a", 257) },
		func(q *LiveRequest) { q.Review[0]++ },
		func(q *LiveRequest) { q.Active = nil },
		func(q *LiveRequest) {
			q.Active = func(context.Context, string, string, migration.LiveOrder) error { return ErrTransfer }
		},
	} {
		changed := q
		edit(&changed)
		if _, err := c.a.ResumeLive(ctx, changed, id); err == nil {
			t.Fatal("another task reopened the decision")
		}
	}
	if _, err := c.a.ResumeLive(ctx, q, [32]byte{}); err == nil {
		t.Fatal("empty generation")
	}
	_, err = c.a.ResumeLive(ctx, q, id)
	must(t, err)
}

func TestLivePermitsWithdrawLocallyAfterGrantLoss(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	c := liveConsents(t, ctx, "dashboard")
	_, left := confirmLive(t, ctx, c.a, c.leftTask)
	_, right := confirmLive(t, ctx, c.b, c.rightTask)
	withdrawLive(t, c.left, c.p.Initiator)
	withdrawLive(t, c.right, c.p.Intent.Source)
	if _, err := c.b.ResumeLive(ctx, c.rightTask, right); err == nil {
		t.Fatal("lost peer could still resume")
	}
	q := c.leftTask
	q.Principal = "different operator"
	if c.s.WithdrawLive(ctx, c.p, q, left) == nil || c.d.WithdrawLive(ctx, c.p, c.rightTask, left) == nil {
		t.Fatal("revoked wrong approval")
	}
	q = c.rightTask
	q.Active = nil
	if c.d.WithdrawLive(ctx, c.p, q, right) == nil {
		t.Fatal("missing worker authority")
	}
	// Drop both preliminary agreement objects and keep only local inputs.
	c.a, c.b = LiveAgreement{}, LiveAgreement{}
	must(t, c.s.WithdrawLive(ctx, c.p, c.leftTask, left))
	must(t, c.d.WithdrawLive(ctx, c.p, c.rightTask, right))
	if c.s.WithdrawLive(ctx, c.p, c.leftTask, left) == nil || c.d.WithdrawLive(ctx, c.p, c.rightTask, right) == nil {
		t.Fatal("revoked the same generation twice")
	}
}

func TestLivePermitsOneGenerationAtATime(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	c := liveConsents(t, ctx, "source")
	q := c.leftTask
	for _, change := range []string{"expired", "another-session", "withdrawn-task", "lost-worker", "concurrent"} {
		t.Run(change, func(t *testing.T) {
			r, err := c.a.ReviewLive(ctx, q)
			must(t, err)
			active := q
			switch change {
			case "expired":
				r.expires = time.Now().Add(-time.Millisecond)
			case "another-session":
				active.Session++
			case "withdrawn-task":
				active.Active = nil
			case "lost-worker":
				active.Task = uuid.NewString()
			case "concurrent":
				confirmLive(t, ctx, c.a, q)
			}
			if r.Recheck(ctx, active) == nil {
				t.Fatal("stale review")
			}
			if revision, err := r.Confirm(ctx, active); err == nil || revision != ([32]byte{}) {
				t.Fatal("changed approval")
			}
			if _, err := r.Confirm(ctx, q); err == nil {
				t.Fatal("reused failed confirmation")
			}
		})
	}
	first, old := confirmLive(t, ctx, c.a, q)
	revision, err := c.a.ResumeLive(ctx, q, old)
	must(t, err)
	second, next := confirmLive(t, ctx, c.a, q)
	if old == next || first.Withdraw(old) == nil {
		t.Fatal("changed generation")
	}
	if _, err := revision.checkedChannel(ctx); err == nil {
		t.Fatal("superseded channel")
	}
	pending, err := c.a.ReviewLive(ctx, q)
	must(t, err)
	must(t, second.Withdraw(next))
	if _, err := pending.Confirm(ctx, q); err == nil {
		t.Fatal("pending review reopened a withdrawn task")
	}
	if _, err := c.a.ReviewLive(ctx, q); err == nil {
		t.Fatal("reopened terminal withdrawal")
	}
}

func TestLivePermitsInterruptedConfirmation(t *testing.T) {
	for _, stage := range []string{"order", "decision"} {
		t.Run(stage, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			c := liveConsents(t, ctx, "destination")
			q := c.rightTask
			r, err := c.b.ReviewLive(ctx, q)
			must(t, err)
			store := r.store
			check := q.Active
			seen := false
			q.Active = func(ctx context.Context, id, user string, o migration.LiveOrder) error {
				path := store.name
				if stage == "order" {
					path = c.b.recordName()
				}
				if _, err := os.Lstat(filepath.Join(store.dir, path)); err == nil {
					seen = true
					return ErrTransfer
				}
				return check(ctx, id, user, o)
			}
			if revision, err := r.Confirm(ctx, q); err == nil || revision != ([32]byte{}) || !seen {
				t.Fatal("late failure published consent")
			}
			got, err := store.current()
			must(t, err)
			if got.value != ([32]byte{}) {
				t.Fatal("partial approval still active")
			}
			if id, err := c.b.ConfirmHeld(ctx, c.rightTask); err == nil || id != ([32]byte{}) {
				t.Fatal("order alone enabled recovery")
			}
			if stage == "order" {
				if got != (decision{}) {
					t.Fatal("decision before second check")
				}
				confirmLive(t, ctx, c.b, c.rightTask)
			} else if got.revision == ([32]byte{}) {
				t.Fatal("lost withdrawal")
			}
		})
	}
}

func TestLivePermitsRefuseChangedPrivateStorage(t *testing.T) {
	for _, file := range []string{"order", "decision"} {
		t.Run(file, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			c := liveConsents(t, ctx, "dashboard")
			q := c.rightTask
			r, id := confirmLive(t, ctx, c.b, q)
			op, err := c.b.ResumeLive(ctx, q, id)
			must(t, err)
			name := r.store.name
			if file == "order" {
				name = c.b.recordName()
			}
			path := filepath.Join(r.store.dir, name)
			unchanged, err := os.ReadFile(path)
			must(t, err)
			for _, change := range []string{"missing", "copy", "truncated", "edited", "symlink", "hardlink", "permissions", "metadata", "replaced-directory"} {
				t.Run(change, func(t *testing.T) {
					switch change {
					case "hardlink":
						must(t, os.Link(path, path+".alias"))
						defer func() { must(t, os.Remove(path+".alias")) }()
					case "permissions":
						must(t, os.Chmod(path, 0644))
						defer func() { must(t, os.Chmod(path, 0600)) }()
					case "metadata":
						must(t, unix.Setxattr(path, "user.test", []byte{1}, 0))
						defer func() { must(t, unix.Removexattr(path, "user.test")) }()
					case "replaced-directory":
						dir := r.store.dir
						must(t, os.Rename(dir, dir+".saved"))
						must(t, os.Mkdir(dir, 0700))
						defer func() { must(t, os.Remove(dir)); must(t, os.Rename(dir+".saved", dir)) }()
					default:
						must(t, os.Rename(path, path+".saved"))
						defer func() { must(t, os.Rename(path+".saved", path)) }()
						switch change {
						case "copy":
							must(t, os.WriteFile(path, unchanged, 0600))
						case "edited":
							edit := bytes.Clone(unchanged)
							edit[len(edit)-2] ^= 1
							must(t, os.WriteFile(path, edit, 0600))
						case "truncated":
							must(t, os.WriteFile(path, unchanged[:9], 0600))
						case "symlink":
							must(t, os.Symlink(path+".saved", path))
						}
					}
					if _, err := op.checkedChannel(ctx); err == nil {
						t.Fatal("open channel kept access")
					}
					if _, err := c.b.ResumeLive(ctx, q, id); err == nil {
						t.Fatal("reopened through changed private storage")
					}
				})
				if _, err := op.checkedChannel(ctx); err != nil {
					t.Fatal("original record lost after isolated check")
				}
			}
		})
	}
}

func TestLivePermitsInvalidateHostChanges(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	c := liveConsents(t, ctx, "source")
	q := c.rightTask
	_, id := confirmLive(t, ctx, c.b, q)
	for _, what := range []string{"boot", "placement", "host", "peer", "request"} {
		t.Run(what, func(t *testing.T) {
			p := c.p
			r := c.d
			switch what {
			case "boot":
				r.host.boot = uuid.NewString()
				r.layout.Boot = r.host.boot
			case "placement":
				r.layout.RuntimeGID++
			case "host":
				r.qualify = func(context.Context, migration.LiveProposal, bool) ([32]byte, error) { return [32]byte{7}, nil }
			case "peer":
				withdrawLive(t, c.right, c.p.Intent.Source)
				allowMove(t, c.right, c.p.Intent.Source)
			case "request":
				p.Request = uuid.NewString()
				r.qualify = knownLive(p, false)
			}
			b, err := r.PlanLive(ctx, c.right, p)
			must(t, err)
			if _, err := b.ResumeLive(ctx, q, id); err == nil {
				t.Fatal("restored a stale approval")
			}
		})
	}
}

func TestLivePermitsRecoverOnlyHeldDecision(t *testing.T) {
	for _, sender := range []bool{true, false} {
		t.Run(fmt.Sprint(sender), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			c := liveConsents(t, ctx, "dashboard")
			a, b := c.pair(t, ctx)
			initial, current, q := c.a, a, c.leftTask
			if !sender {
				initial, current, q = c.b, b, c.rightTask
			}
			deny := func(request LiveRequest) {
				t.Helper()
				if rev, err := current.ConfirmHeld(ctx, request); err == nil || rev != ([32]byte{}) {
					t.Fatal("invalid held decision")
				}
			}
			deny(q)
			ticket, id := confirmLive(t, ctx, initial, q)
			q.Session++
			got, err := current.ConfirmHeld(ctx, q)
			must(t, err)
			if got != id {
				t.Fatal("changed local decision")
			}
			for _, edit := range []func(*LiveRequest){
				func(q *LiveRequest) { q.Task = uuid.NewString() },
				func(q *LiveRequest) { q.Principal = "changed local account" },
				func(q *LiveRequest) { q.Session = 0 },
				func(q *LiveRequest) { q.Review[4]++ },
				func(q *LiveRequest) { q.Active = nil },
			} {
				bad := q
				edit(&bad)
				deny(bad)
			}
			calls := 0
			late := q
			late.Active = func(ctx context.Context, task, principal string, o migration.LiveOrder) error {
				calls++
				if calls > 1 {
					return ErrTransfer
				}
				return q.Active(ctx, task, principal, o)
			}
			deny(late)
			if calls < 2 {
				t.Fatal("held task was not rechecked")
			}
			must(t, ticket.Withdraw(id))
			deny(q)
		})
	}
}
