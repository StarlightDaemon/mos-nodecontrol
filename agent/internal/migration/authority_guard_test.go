package migration

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
)

// These tests pin every precondition of the authority ledger one at a time.
// Each refusal is checked against a setup that is otherwise accepted, so a
// case fails only because of the one condition it names.

var guardDigest = strings.Repeat("ab", 32)

func TestInspectNeverManufacturesEvidenceAndRefusesBusyWriter(t *testing.T) {
	m := newMove(t)
	if phase, epoch, g, err := m.src.Inspect(m.id); err != nil || phase != "" || epoch != 0 || g != (Grant{}) {
		t.Fatal("not a clean first use", phase, epoch, err)
	}
	if files, err := os.ReadDir(m.src.Dir); err != nil || len(files) != 0 {
		t.Fatal("inspection created files", err)
	}
	m.prepared(t)
	for _, l := range []Ledger{m.src, m.dst} {
		wantPhase, wantEpoch, wantGrant, err := l.Status(m.id)
		must(t, err)
		if phase, epoch, g, err := l.Inspect(m.id); err != nil || phase != wantPhase || epoch != wantEpoch || g != wantGrant {
			t.Fatal("inspection did not match a stable ownership record", phase, epoch, err)
		}
		lock, err := os.Open(filepath.Join(l.Dir, m.id+".lock"))
		must(t, err)
		must(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_EX))
		if _, _, _, err = l.Inspect(m.id); !errors.Is(err, ErrAuthority) {
			t.Fatal("writer did not block a planning decision", err)
		}
		if phase, _, err := l.Observation(m.id); err != nil || phase != wantPhase {
			t.Fatal("display snapshot should not wait on a busy writer")
		}
		must(t, lock.Close())
	}
}

// move is one source, one destination and one workload, with the grant the
// source would issue for the next epoch.
type move struct {
	src, dst Ledger
	id       string
	g        Grant
}

func newMove(t *testing.T) move {
	t.Helper()
	src, dst := newLedger(t), newLedger(t)
	id := uuid.NewString()
	return move{src, dst, id, Grant{Transaction: uuid.NewString(), Workload: id, Source: src.Node, Destination: dst.Node, Epoch: 2, Digest: guardDigest}}
}

// Steps of an honest move, each must succeed.
func (m move) adopted(t *testing.T) move {
	t.Helper()
	must(t, m.src.Adopt(m.id))
	return m
}
func (m move) fenced(t *testing.T) move {
	t.Helper()
	must(t, m.adopted(t).src.Fence(m.g, &fakeRuntime{}))
	return m
}
func (m move) prepared(t *testing.T) move {
	t.Helper()
	must(t, m.fenced(t).dst.Prepare(m.g, &fakeRuntime{}))
	return m
}
func (m move) relinquished(t *testing.T) move {
	t.Helper()
	_, err := m.prepared(t).src.Relinquish(m.dst.Node, m.g)
	must(t, err)
	return m
}
func (m move) accepted(t *testing.T) move {
	t.Helper()
	must(t, m.relinquished(t).dst.Accept(m.src.Node, m.g))
	return m
}
func (m move) confirmed(t *testing.T) move {
	t.Helper()
	must(t, m.accepted(t).src.ConfirmActivation(m.g))
	return m
}

// at turns a step into a table setup.
func at(step func(move, *testing.T) move) func(*testing.T, move) move {
	return func(t *testing.T, m move) move { return step(m, t) }
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func phaseOf(t *testing.T, l Ledger, id string) (string, uint64) {
	t.Helper()
	phase, epoch, _, err := l.Status(id)
	must(t, err)
	return phase, epoch
}

// writeRecord puts a hand-made record (and its lock file) in the ledger, as a
// copied, restored or tampered file would appear.
func writeRecord(t *testing.T, l Ledger, id string, raw []byte) {
	t.Helper()
	must(t, os.WriteFile(filepath.Join(l.Dir, id+".json"), raw, 0o600))
	lock := filepath.Join(l.Dir, id+".lock")
	if _, err := os.Stat(lock); errors.Is(err, os.ErrNotExist) {
		must(t, os.WriteFile(lock, nil, 0o600))
	}
}

func writeAuthority(t *testing.T, l Ledger, id string, a authority) {
	t.Helper()
	raw, err := json.Marshal(a)
	must(t, err)
	writeRecord(t, l, id, raw)
}

func TestMayStartRefusesRecords(t *testing.T) {
	other, otherWorkload := uuid.NewString(), uuid.NewString()
	// adopted is the first-epoch owner record; received is the record of a
	// destination that accepted a transfer. Both allow a start.
	adopted := func(l Ledger, id string) authority {
		return authority{Version: 1, Node: l.Node, Workload: id, Epoch: 1, Phase: "owner"}
	}
	received := func(l Ledger, id string) authority {
		return authority{Version: 1, Node: l.Node, Workload: id, Epoch: 2, Phase: "owner",
			Transfer: Grant{Transaction: uuid.NewString(), Workload: id, Source: other, Destination: l.Node, Epoch: 2, Digest: guardDigest}}
	}
	for _, base := range []func(Ledger, string) authority{adopted, received} {
		l, id := newLedger(t), uuid.NewString()
		writeAuthority(t, l, id, base(l, id))
		if !l.MayStart(id) {
			t.Fatal("control record refused; the cases below would prove nothing")
		}
	}
	cases := []struct {
		name string
		base func(Ledger, string) authority
		edit func(*authority)
		raw  string
	}{
		// A record copied from another server must not let this server start.
		{name: "another node", base: adopted, edit: func(a *authority) { a.Node = other }},
		{name: "another node, received", base: received, edit: func(a *authority) { a.Node = other }},
		// Another workload's record copied under this name must not start it.
		{name: "another workload", base: adopted, edit: func(a *authority) { a.Workload = otherWorkload }},
		// An unknown record format is never trusted.
		{name: "version 2", base: adopted, edit: func(a *authority) { a.Version = 2 }},
		{name: "version 0", base: received, edit: func(a *authority) { a.Version = 0 }},
		// A damaged file denies the start.
		{name: "not JSON", raw: "{\"version\":1,"},
		{name: "empty file", raw: ""},
		// Only the owner phase may start; every other phase is mid-move or moved away.
		{name: "fencing", base: received, edit: func(a *authority) { a.Phase = "fencing" }},
		{name: "fenced", base: received, edit: func(a *authority) { a.Phase = "fenced" }},
		{name: "prepared", base: received, edit: func(a *authority) { a.Phase = "prepared" }},
		{name: "relinquished", base: received, edit: func(a *authority) { a.Phase = "relinquished" }},
		{name: "no phase", base: adopted, edit: func(a *authority) { a.Phase = "" }},
		// A1: the epoch must be the epoch of the accepted transfer, not a later or earlier one.
		{name: "epoch after the transfer", base: received, edit: func(a *authority) { a.Epoch = 3 }},
		{name: "epoch before the transfer", base: received, edit: func(a *authority) { a.Transfer.Epoch = 3 }},
		// A2: a transfer to another server gives this one nothing.
		{name: "transfer to another node", base: received, edit: func(a *authority) { a.Transfer.Destination = uuid.NewString() }},
		// A3: a transfer of another workload gives this one nothing.
		{name: "transfer of another workload", base: received, edit: func(a *authority) { a.Transfer.Workload = otherWorkload }},
		// A4: a transfer that is not a complete grant (no artifact digest, or a bad one).
		{name: "transfer without digest", base: received, edit: func(a *authority) { a.Transfer.Digest = "" }},
		{name: "transfer with short digest", base: received, edit: func(a *authority) { a.Transfer.Digest = "abcd" }},
		{name: "transfer from itself", base: received, edit: func(a *authority) { a.Transfer.Source = a.Node }},
		// A5, A30: epoch 1 is only the adopted form with no transfer; a transfer
		// at epoch 1 is not a grant (grants start at epoch 2).
		{name: "epoch 1 with a transfer", base: received, edit: func(a *authority) { a.Epoch, a.Transfer.Epoch = 1, 1 }},
		{name: "epoch 1 with a partial transfer", base: adopted, edit: func(a *authority) { a.Transfer.Transaction = uuid.NewString() }},
		// An adopted record has epoch 1; epoch 0 or 2 without a transfer is not one.
		{name: "epoch 2 without a transfer", base: adopted, edit: func(a *authority) { a.Epoch = 2 }},
		{name: "epoch 0", base: adopted, edit: func(a *authority) { a.Epoch = 0 }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l, id := newLedger(t), uuid.NewString()
			if c.base != nil {
				a := c.base(l, id)
				c.edit(&a)
				writeAuthority(t, l, id, a)
			} else {
				writeRecord(t, l, id, []byte(c.raw))
			}
			if l.MayStart(id) {
				t.Fatal("start allowed")
			}
		})
	}
}

// A record without its lock file is refused: the check cannot serialize with a writer.
func TestMayStartRefusesWithoutLock(t *testing.T) {
	m := newMove(t).adopted(t)
	must(t, os.Remove(filepath.Join(m.src.Dir, m.id+".lock")))
	if m.src.MayStart(m.id) {
		t.Fatal("start allowed without the lock file")
	}
}

// A9, A26: a ledger folder that others can read or write is not trusted, for
// a start check or for any change.
func TestLedgerRefusesFolderNotPrivate(t *testing.T) {
	for _, mode := range []os.FileMode{0o750, 0o705, 0o777} {
		m := newMove(t).adopted(t)
		must(t, os.Chmod(m.src.Dir, mode))
		t.Cleanup(func() { _ = os.Chmod(m.src.Dir, 0o700) })
		if m.src.MayStart(m.id) {
			t.Fatalf("%o: start allowed", mode)
		}
		if err := m.src.Adopt(uuid.NewString()); !errors.Is(err, ErrAuthority) {
			t.Fatalf("%o: adopt: %v", mode, err)
		}
		if err := m.src.Fence(m.g, &fakeRuntime{}); !errors.Is(err, ErrAuthority) {
			t.Fatalf("%o: fence: %v", mode, err)
		}
		must(t, os.Chmod(m.src.Dir, 0o700))
		if !m.src.MayStart(m.id) {
			t.Fatal("control: private folder refused")
		}
	}
}

// A10: while a writer holds the lock (a fence in progress), a start is refused
// at once; it does not wait and then start a workload that was just fenced.
func TestMayStartRefusesWhileWriterHoldsLock(t *testing.T) {
	m := newMove(t).adopted(t)
	lock, err := os.OpenFile(filepath.Join(m.src.Dir, m.id+".lock"), os.O_RDWR, 0)
	must(t, err)
	defer lock.Close()
	must(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_EX))
	done := make(chan bool, 1)
	go func() { done <- m.src.MayStart(m.id) }()
	select {
	case allowed := <-done:
		if allowed {
			t.Fatal("start allowed while a writer holds the lock")
		}
	case <-time.After(3 * time.Second):
		_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
		<-done
		t.Fatal("start check waited for the writer instead of refusing")
	}
	must(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_UN))
	if !m.src.MayStart(m.id) {
		t.Fatal("control: refused after the writer released the lock")
	}
}

// A27: a record copied from another server is refused by every change, so a
// copy cannot be used to fence, move or adopt from here.
func TestLedgerRefusesAnotherNodesRecord(t *testing.T) {
	m := newMove(t)
	writeAuthority(t, m.src, m.id, authority{Version: 1, Node: uuid.NewString(), Workload: m.id, Epoch: 1, Phase: "owner"})
	if err := m.src.Fence(m.g, &fakeRuntime{}); !errors.Is(err, ErrAuthority) {
		t.Fatalf("fence: %v", err)
	}
	if _, _, _, err := m.src.Status(m.id); !errors.Is(err, ErrAuthority) {
		t.Fatalf("status: %v", err)
	}
	// The same for another workload's record and an unknown version.
	writeAuthority(t, m.src, m.id, authority{Version: 1, Node: m.src.Node, Workload: uuid.NewString(), Epoch: 1, Phase: "owner"})
	if err := m.src.Fence(m.g, &fakeRuntime{}); !errors.Is(err, ErrAuthority) {
		t.Fatalf("fence, other workload: %v", err)
	}
	writeAuthority(t, m.src, m.id, authority{Version: 2, Node: m.src.Node, Workload: m.id, Epoch: 1, Phase: "owner"})
	if err := m.src.Fence(m.g, &fakeRuntime{}); !errors.Is(err, ErrAuthority) {
		t.Fatalf("fence, version 2: %v", err)
	}
}

func TestFenceRefusals(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*testing.T, move) move
		grant func(move) Grant
	}{
		// A14: only the owner can fence its own workload; a grant naming another
		// source must not fence (and so later relinquish) this server's copy.
		{"another source", at(move.adopted), func(m move) Grant { g := m.g; g.Source = uuid.NewString(); return g }},
		// A29: a move to the same server is no move.
		{"source is destination", at(move.adopted), func(m move) Grant { g := m.g; g.Destination = m.src.Node; return g }},
		// A12: the next epoch only; a gap would let a stale or forged grant skip epochs.
		{"epoch gap", at(move.adopted), func(m move) Grant { g := m.g; g.Epoch = 3; return g }},
		{"same epoch", at(move.adopted), func(m move) Grant { g := m.g; g.Epoch = 1; return g }},
		// A13: only an owner can start a move; a server mid-move or moved away
		// must not begin a second, competing one.
		{"from prepared", func(t *testing.T, m move) move { return m.prepared(t) },
			func(m move) Grant {
				return Grant{Transaction: uuid.NewString(), Workload: m.id, Source: m.dst.Node, Destination: uuid.NewString(), Epoch: 3}
			}},
		{"from relinquished", func(t *testing.T, m move) move { return m.relinquished(t) },
			func(m move) Grant {
				return Grant{Transaction: uuid.NewString(), Workload: m.id, Source: m.src.Node, Destination: uuid.NewString(), Epoch: 3}
			}},
		{"from fenced, another transaction", func(t *testing.T, m move) move { return m.fenced(t) },
			func(m move) Grant { g := m.g; g.Transaction = uuid.NewString(); return g }},
		{"from fenced, another destination", func(t *testing.T, m move) move { return m.fenced(t) },
			func(m move) Grant { g := m.g; g.Destination = uuid.NewString(); return g }},
		{"from fencing, another transaction", func(t *testing.T, m move) move {
			m = m.adopted(t)
			if m.src.Fence(m.g, &fakeRuntime{fail: true}) == nil {
				t.Fatal("failed quarantine reported success")
			}
			return m
		}, func(m move) Grant { g := m.g; g.Transaction = uuid.NewString(); return g }},
		// An unadopted workload has no owner to fence.
		{"not adopted", func(_ *testing.T, m move) move { return m }, func(m move) Grant { return m.g }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := c.setup(t, newMove(t))
			g := c.grant(m)
			l := m.src
			if g.Source == m.dst.Node {
				l = m.dst
			}
			before, _ := os.ReadFile(filepath.Join(l.Dir, m.id+".json"))
			run := &fakeRuntime{}
			if err := l.Fence(g, run); !errors.Is(err, ErrAuthority) {
				t.Fatalf("fence: %v", err)
			}
			after, _ := os.ReadFile(filepath.Join(l.Dir, m.id+".json"))
			if run.quarantined || string(before) != string(after) {
				t.Fatal("refused fence changed state")
			}
		})
	}
	// Control: the honest grant fences.
	m := newMove(t).adopted(t)
	must(t, m.src.Fence(m.g, &fakeRuntime{}))
}

func TestPrepareRefusals(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*testing.T, move) move
		grant func(move) Grant
	}{
		// A18: a destination prepares only grants addressed to it.
		{"another destination", at(move.fenced), func(m move) Grant { g := m.g; g.Destination = uuid.NewString(); return g }},
		// A30: grants start at epoch 2; epoch 1 is adoption's.
		{"epoch 1", at(move.fenced), func(m move) Grant { g := m.g; g.Epoch = 1; return g }},
		// A complete grant carries the artifact digest.
		{"no digest", at(move.fenced), func(m move) Grant { g := m.g; g.Digest = ""; return g }},
		// A17: a running owner, or a server in the middle of a fence, must never be
		// overwritten by a higher grant: it would lose its own copy's authority
		// record while that copy may still run.
		{"over an owner", func(t *testing.T, m move) move { return m.accepted(t) },
			func(m move) Grant {
				return Grant{Transaction: uuid.NewString(), Workload: m.id, Source: uuid.NewString(), Destination: m.dst.Node, Epoch: 3, Digest: guardDigest}
			}},
		{"over a fenced server", func(t *testing.T, m move) move {
			m = m.accepted(t)
			must(t, m.dst.Fence(Grant{Transaction: uuid.NewString(), Workload: m.id, Source: m.dst.Node, Destination: uuid.NewString(), Epoch: 3}, &fakeRuntime{}))
			return m
		}, func(m move) Grant {
			return Grant{Transaction: uuid.NewString(), Workload: m.id, Source: uuid.NewString(), Destination: m.dst.Node, Epoch: 4, Digest: guardDigest}
		}},
		{"over a fencing server", func(t *testing.T, m move) move {
			m = m.accepted(t)
			if m.dst.Fence(Grant{Transaction: uuid.NewString(), Workload: m.id, Source: m.dst.Node, Destination: uuid.NewString(), Epoch: 3}, &fakeRuntime{fail: true}) == nil {
				t.Fatal("failed quarantine reported success")
			}
			return m
		}, func(m move) Grant {
			return Grant{Transaction: uuid.NewString(), Workload: m.id, Source: uuid.NewString(), Destination: m.dst.Node, Epoch: 4, Digest: guardDigest}
		}},
		{"over a prepared server, another transaction", at(move.prepared),
			func(m move) Grant { g := m.g; g.Transaction = uuid.NewString(); g.Epoch = 3; return g }},
		// A16: a server that moved the workload away at epoch 2 takes it back only
		// at a later epoch, never at the epoch it gave away.
		{"equal epoch over relinquished", func(t *testing.T, m move) move { return m.relinquished(t) },
			func(m move) Grant {
				return Grant{Transaction: uuid.NewString(), Workload: m.id, Source: m.dst.Node, Destination: m.src.Node, Epoch: 2, Digest: guardDigest}
			}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := c.setup(t, newMove(t))
			g := c.grant(m)
			l := m.dst
			if g.Destination == m.src.Node {
				l = m.src
			}
			before, _ := os.ReadFile(filepath.Join(l.Dir, m.id+".json"))
			run := &fakeRuntime{}
			if err := l.Prepare(g, run); !errors.Is(err, ErrAuthority) {
				t.Fatalf("prepare: %v", err)
			}
			after, _ := os.ReadFile(filepath.Join(l.Dir, m.id+".json"))
			if run.prepared || string(before) != string(after) {
				t.Fatal("refused prepare changed state")
			}
		})
	}
	// Controls: a fresh destination prepares the honest grant, and a server that
	// moved the workload away takes it back at the next epoch.
	newMove(t).prepared(t)
	m := newMove(t).relinquished(t)
	must(t, m.src.Prepare(Grant{Transaction: uuid.NewString(), Workload: m.id, Source: m.dst.Node, Destination: m.src.Node, Epoch: 3, Digest: guardDigest}, &fakeRuntime{}))
}

func TestRelinquishRefusals(t *testing.T) {
	cases := []struct {
		name       string
		setup      func(*testing.T, move) move
		preparedBy func(move) string
		grant      func(move) Grant
	}{
		// No grant before the source's copy is fenced (stopped and blocked).
		{"before fence", at(move.adopted), func(m move) string { return m.dst.Node }, func(m move) Grant { return m.g }},
		{"while fencing", func(t *testing.T, m move) move {
			m = m.adopted(t)
			if m.src.Fence(m.g, &fakeRuntime{fail: true}) == nil {
				t.Fatal("failed quarantine reported success")
			}
			return m
		}, func(m move) string { return m.dst.Node }, func(m move) Grant { return m.g }},
		// Only to the destination that prepared it.
		{"prepared by another", at(move.prepared), func(m move) string { return uuid.NewString() }, func(m move) Grant { return m.g }},
		// Only this server's own grant.
		{"another source", at(move.prepared), func(m move) string { return m.dst.Node },
			func(m move) Grant { g := m.g; g.Source = uuid.NewString(); return g }},
		// Only the transfer that was fenced.
		{"another transaction", at(move.prepared), func(m move) string { return m.dst.Node },
			func(m move) Grant { g := m.g; g.Transaction = uuid.NewString(); return g }},
		{"another epoch", at(move.prepared), func(m move) string { return m.dst.Node },
			func(m move) Grant { g := m.g; g.Epoch = 3; return g }},
		{"no digest", at(move.prepared), func(m move) string { return m.dst.Node },
			func(m move) Grant { g := m.g; g.Digest = ""; return g }},
		// A second grant with another digest once one was sent.
		{"another digest after relinquish", at(move.relinquished), func(m move) string { return m.dst.Node },
			func(m move) Grant { g := m.g; g.Digest = strings.Repeat("cd", 32); return g }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := c.setup(t, newMove(t))
			if _, err := m.src.Relinquish(c.preparedBy(m), c.grant(m)); !errors.Is(err, ErrAuthority) {
				t.Fatalf("relinquish: %v", err)
			}
		})
	}
	newMove(t).relinquished(t)
}

func TestAcceptRefusals(t *testing.T) {
	// handmade is a destination record as a tampered or out-of-order file would leave it.
	handmade := func(phase string, epoch uint64) func(*testing.T, move) move {
		return func(t *testing.T, m move) move {
			writeAuthority(t, m.dst, m.id, authority{Version: 1, Node: m.dst.Node, Workload: m.id, Epoch: epoch, Phase: phase, Transfer: m.g})
			return m
		}
	}
	cases := []struct {
		name   string
		setup  func(*testing.T, move) move
		sender func(move) string
		grant  func(move) Grant
	}{
		// Only the grant's own source, as authenticated by the transport.
		{"wrong sender", at(move.relinquished), func(move) string { return uuid.NewString() }, func(m move) Grant { return m.g }},
		{"addressed elsewhere", at(move.relinquished), func(m move) string { return m.src.Node },
			func(m move) Grant { g := m.g; g.Destination = uuid.NewString(); return g }},
		// Never without a prepared copy of exactly this transfer.
		{"not prepared", func(_ *testing.T, m move) move { return m }, func(m move) string { return m.src.Node }, func(m move) Grant { return m.g }},
		{"another transaction", at(move.relinquished), func(m move) string { return m.src.Node },
			func(m move) Grant { g := m.g; g.Transaction = uuid.NewString(); return g }},
		// A22: the record's epoch must be the grant's.
		{"prepared record of another epoch", handmade("prepared", 3), func(m move) string { return m.src.Node }, func(m move) Grant { return m.g }},
		// A23: only from prepared (or a repeated accept as owner); a destination
		// that is fencing, fenced or moved away must not become owner again.
		{"fencing record", handmade("fencing", 2), func(m move) string { return m.src.Node }, func(m move) Grant { return m.g }},
		{"fenced record", handmade("fenced", 2), func(m move) string { return m.src.Node }, func(m move) Grant { return m.g }},
		{"relinquished record", handmade("relinquished", 2), func(m move) string { return m.src.Node }, func(m move) Grant { return m.g }},
		{"no phase", handmade("", 2), func(m move) string { return m.src.Node }, func(m move) Grant { return m.g }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := c.setup(t, newMove(t))
			if err := m.dst.Accept(c.sender(m), c.grant(m)); !errors.Is(err, ErrAuthority) {
				t.Fatalf("accept: %v", err)
			}
			if m.dst.MayStart(m.id) {
				t.Fatal("refused accept allowed a start")
			}
		})
	}
	// Controls: the same hand-made record in the prepared phase is accepted.
	m := handmade("prepared", 2)(t, newMove(t))
	must(t, m.dst.Accept(m.src.Node, m.g))
	if !m.dst.MayStart(m.id) {
		t.Fatal("control: accepted owner refused")
	}
}

func TestConfirmActivationRefusals(t *testing.T) {
	handmade := func(phase string, epoch uint64) func(*testing.T, move) move {
		return func(t *testing.T, m move) move {
			writeAuthority(t, m.src, m.id, authority{Version: 1, Node: m.src.Node, Workload: m.id, Epoch: epoch, Phase: phase, Transfer: m.g})
			return m
		}
	}
	cases := []struct {
		name  string
		setup func(*testing.T, move) move
		grant func(move) Grant
	}{
		// Never before the source relinquished: a confirmation then would let
		// retained data be removed while no one holds the grant.
		{"fenced", func(t *testing.T, m move) move { return m.prepared(t) }, func(m move) Grant { return m.g }},
		// A24: only in the relinquished phase, even if a record carries the grant.
		{"owner record", handmade("owner", 2), func(m move) Grant { return m.g }},
		{"fenced record", handmade("fenced", 2), func(m move) Grant { return m.g }},
		{"prepared record", handmade("prepared", 2), func(m move) Grant { return m.g }},
		// Only for this exact epoch and grant.
		{"record of another epoch", handmade("relinquished", 3), func(m move) Grant { return m.g }},
		{"another digest", at(move.accepted), func(m move) Grant { g := m.g; g.Digest = strings.Repeat("cd", 32); return g }},
		{"another transaction", at(move.accepted), func(m move) Grant { g := m.g; g.Transaction = uuid.NewString(); return g }},
		// From the wrong party: a grant this server did not send.
		{"another source", at(move.accepted), func(m move) Grant { g := m.g; g.Source = uuid.NewString(); return g }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := c.setup(t, newMove(t))
			if err := m.src.ConfirmActivation(c.grant(m)); !errors.Is(err, ErrAuthority) {
				t.Fatalf("confirm: %v", err)
			}
			if phase, _, _ := m.src.Observation(m.id); TransferComplete(phase) {
				t.Fatal("refused confirmation recorded the transfer complete")
			}
		})
	}
	// The destination cannot confirm on the source's behalf.
	m := newMove(t).accepted(t)
	if err := m.dst.ConfirmActivation(m.g); !errors.Is(err, ErrAuthority) {
		t.Fatalf("destination confirmed: %v", err)
	}
	must(t, m.src.ConfirmActivation(m.g))
}

func TestRemoveRetainedRefusals(t *testing.T) {
	handmade := func(phase string, epoch uint64) func(*testing.T, move) move {
		return func(t *testing.T, m move) move {
			writeAuthority(t, m.src, m.id, authority{Version: 1, Node: m.src.Node, Workload: m.id, Epoch: epoch, Phase: phase,
				Transfer: m.g, ActivationConfirmed: true})
			return m
		}
	}
	cases := []struct {
		name  string
		setup func(*testing.T, move) move
		grant func(move) Grant
	}{
		// A25: the source keeps its copy until the destination confirmed it runs there.
		{"relinquished, not confirmed", func(t *testing.T, m move) move { return m.accepted(t) }, func(m move) Grant { return m.g }},
		{"fenced", func(t *testing.T, m move) move { return m.prepared(t) }, func(m move) Grant { return m.g }},
		// Only in the relinquished phase and the confirmed epoch.
		{"owner record", handmade("owner", 2), func(m move) Grant { return m.g }},
		{"record of another epoch", handmade("relinquished", 3), func(m move) Grant { return m.g }},
		// Only for this server's own, confirmed grant.
		{"another source", at(move.confirmed), func(m move) Grant { g := m.g; g.Source = uuid.NewString(); return g }},
		{"another transaction", at(move.confirmed), func(m move) Grant { g := m.g; g.Transaction = uuid.NewString(); return g }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := c.setup(t, newMove(t))
			removed := false
			if err := m.src.RemoveRetained(c.grant(m), func() error { removed = true; return nil }); !errors.Is(err, ErrAuthority) {
				t.Fatalf("remove: %v", err)
			}
			if removed {
				t.Fatal("retained data removed")
			}
		})
	}
	// The destination cannot remove the source's data, and the source can once confirmed.
	m := newMove(t).confirmed(t)
	if err := m.dst.RemoveRetained(m.g, func() error { t.Fatal("destination removed"); return nil }); !errors.Is(err, ErrAuthority) {
		t.Fatalf("destination remove: %v", err)
	}
	removed := false
	must(t, m.src.RemoveRetained(m.g, func() error { removed = true; return nil }))
	if !removed {
		t.Fatal("control: confirmed removal did not run")
	}
}
