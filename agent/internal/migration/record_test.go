package migration

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestRejectInconsistentMoveRecords(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*authority)
	}{
		{"owner with outgoing grant", func(a *authority) { a.Phase = "owner" }},
		{"confirmation before handover", func(a *authority) { a.ActivationConfirmed = true }},
		{"cleanup before confirmation", func(a *authority) {
			a.Phase = "relinquished"
			a.Epoch = 2
			a.Transfer.Digest = strings.Repeat("ab", 32)
			a.RetainedRemoved = true
		}},
		{"inconsistent epoch", func(a *authority) { a.Epoch++ }},
		{"different workload", func(a *authority) { a.Transfer.Workload = uuid.NewString() }},
		{"different source", func(a *authority) { a.Transfer.Source = uuid.NewString() }},
		{"unrecognized phase", func(a *authority) { a.Phase = "granting" }},
		{"missing transaction", func(a *authority) { a.Transfer.Transaction = "" }},
		{"digest before export", func(a *authority) { a.Transfer.Digest = strings.Repeat("ab", 32) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newMove(t)
			a := authority{Version: 1, Node: m.src.Node, Workload: m.id, Epoch: 1, Phase: "fenced", Transfer: m.g.intent()}
			tc.change(&a)
			writeAuthority(t, m.src, m.id, a)
			if m.src.MayStart(m.id) {
				t.Fatal("allowed start")
			}
			if _, _, err := m.src.Observation(m.id); !errors.Is(err, ErrAuthority) {
				t.Errorf("display trusted inconsistent state: %v", err)
			}
			if _, _, _, err := m.src.Status(m.id); !errors.Is(err, ErrAuthority) {
				t.Errorf("recovery trusted inconsistent state: %v", err)
			}
			if _, err := m.src.Relinquish(m.dst.Node, m.g); !errors.Is(err, ErrAuthority) {
				t.Error("allowed handover")
			}
		})
	}
}

func TestOwnershipFilesMustBePrivateRegularAndLocal(t *testing.T) {
	for _, mode := range []string{"permissive", "linked", "symlink", "oversized", "open lock", "linked lock", "linked folder"} {
		t.Run(mode, func(t *testing.T) {
			m := newMove(t).adopted(t)
			base := filepath.Join(m.src.Dir, m.id)
			file := base + ".json"
			switch mode {
			case "linked":
				must(t, os.Link(file, file+".copy"))
			case "symlink":
				must(t, os.Rename(file, file+".original"))
				must(t, os.Symlink(file+".original", file))
			case "permissive":
				must(t, os.Chmod(file, 0644))
			case "open lock":
				must(t, os.Chmod(base+".lock", 0664))
			case "linked lock":
				must(t, os.Link(base+".lock", base+".other"))
			case "linked folder":
				must(t, os.Rename(m.src.Dir, m.src.Dir+"-original"))
				must(t, os.Symlink(m.src.Dir+"-original", m.src.Dir))
			case "oversized":
				raw, err := os.ReadFile(file)
				must(t, err)
				must(t, os.WriteFile(file, append(raw, strings.Repeat(" ", 65536)...), 0600))
			}
			if m.src.MayStart(m.id) {
				t.Errorf("start allowed with %s", mode)
			}
			runtime := &fakeRuntime{}
			if err := m.src.Fence(m.g, runtime); err == nil || runtime.quarantined {
				t.Errorf("changed ownership with %s", mode)
			}
		})
	}
}

func TestLostOrOlderLedgerRecordCannotRestoreStartPermission(t *testing.T) {
	for _, kind := range []string{"lost record", "lost lock", "older epoch", "same epoch before stop", "damaged lock"} {
		t.Run(kind, func(t *testing.T) {
			m := newMove(t).adopted(t)
			base := filepath.Join(m.src.Dir, m.id)
			original, err := os.ReadFile(base + ".json")
			must(t, err)
			must(t, m.src.Fence(m.g, &fakeRuntime{}))
			if kind != "same epoch before stop" {
				must(t, m.dst.Prepare(m.g, &fakeRuntime{}))
				_, err = m.src.Relinquish(m.dst.Node, m.g)
				must(t, err)
				must(t, m.dst.Accept(m.src.Node, m.g))
			}
			switch kind {
			case "lost record":
				must(t, os.Remove(base+".json"))
			case "lost lock":
				must(t, os.Remove(base+".lock"))
			case "damaged lock":
				must(t, os.WriteFile(base+".lock", []byte("incomplete"), 0600))
			default:
				must(t, os.WriteFile(base+".json", original, 0600))
			}
			if m.src.MayStart(m.id) {
				t.Error("older record reauthorized the source")
			}
			if _, _, err := m.src.Observation(m.id); !errors.Is(err, ErrAuthority) {
				t.Errorf("observation does not flag damage: %v", err)
			}
			if _, _, _, err := m.src.Status(m.id); !errors.Is(err, ErrAuthority) {
				t.Errorf("recovery trusted damaged state: %v", err)
			}
			if err := m.src.Adopt(m.id); !errors.Is(err, ErrAuthority) {
				t.Errorf("readopted without evidence: %v", err)
			}
			if m.src.MayStart(m.id) {
				t.Fatal("start allowed after status or adoption")
			}
		})
	}
}

func TestOlderLockUpgradesAndInterruptedUpdateRecovers(t *testing.T) {
	m := newMove(t)
	writeAuthority(t, m.src, m.id, authority{Version: 1, Workload: m.id, Node: m.src.Node, Epoch: 1, Phase: "owner"})
	lock := filepath.Join(m.src.Dir, m.id+".lock")
	if !m.src.MayStart(m.id) {
		t.Fatal("valid legacy owner denied")
	}
	_, _, _, err := m.src.Status(m.id)
	must(t, err)
	old, err := os.ReadFile(lock)
	must(t, err)
	if len(old) == 0 {
		t.Fatal("lock stayed empty")
	}
	must(t, m.src.Fence(m.g, &fakeRuntime{}))
	// The record was synced but the process exited before updating the lock.
	must(t, os.WriteFile(lock, old, 0600))
	if phase, _, _, err := m.src.Status(m.id); err != nil || phase != "fenced" || m.src.MayStart(m.id) {
		t.Fatalf("cannot recover: %s %v", phase, err)
	}
	now, err := os.ReadFile(lock)
	must(t, err)
	if string(now) == string(old) {
		t.Fatal("lock did not advance")
	}
}

func TestStoppedGrantCannotBecomeARequestToStart(t *testing.T) {
	m := newMove(t)
	m.g.KeepStopped = true
	m = m.prepared(t)
	changed := m.g
	changed.KeepStopped = false
	if _, err := m.src.Relinquish(m.dst.Node, changed); !errors.Is(err, ErrAuthority) {
		t.Fatal("lost stopped state at handover")
	}
	if err := m.dst.Accept(m.src.Node, changed); !errors.Is(err, ErrAuthority) {
		t.Fatal("accepted different run state")
	}
	_, err := m.src.Relinquish(m.dst.Node, m.g)
	must(t, err)
	must(t, m.dst.Accept(m.src.Node, m.g))
	if err := m.src.ConfirmActivation(changed); !errors.Is(err, ErrAuthority) {
		t.Fatal("accepted different receipt")
	}
	must(t, m.src.ConfirmActivation(m.g))
	if !m.dst.MayStart(m.id) || m.src.MayStart(m.id) {
		t.Fatal("only the new owner may honor a later Start")
	}
	for _, l := range []Ledger{m.src, m.dst} {
		a, err := l.readRecord(m.id)
		must(t, err)
		if a.Version != 2 || !a.Transfer.KeepStopped {
			t.Fatal("older agent could misread stopped intent")
		}
		a.Transfer.KeepStopped = false
		writeAuthority(t, l, m.id, a)
		if _, _, err := l.Observation(m.id); !errors.Is(err, ErrAuthority) || l.MayStart(m.id) {
			t.Fatal("accepted record with lost intent")
		}
	}
}

func TestProtectedLXCGrantCannotLoseEncryption(t *testing.T) {
	for _, stop := range []bool{false, true} {
		m := newMove(t)
		m.g.KeepStopped = stop
		m.g.ProtectedLXC = true
		m = m.prepared(t)
		changed := m.g
		changed.ProtectedLXC = false
		if _, err := m.src.Relinquish(m.dst.Node, changed); !errors.Is(err, ErrAuthority) {
			t.Fatal("lost protection at release")
		}
		if err := m.dst.Accept(m.src.Node, changed); !errors.Is(err, ErrAuthority) {
			t.Fatal("accepted direct storage")
		}
		_, err := m.src.Relinquish(m.dst.Node, m.g)
		must(t, err)
		must(t, m.dst.Accept(m.src.Node, m.g))
		must(t, m.src.ConfirmActivation(m.g))
		back := Grant{Transaction: uuid.NewString(), Epoch: m.g.Epoch + 1, Source: m.dst.Node, Destination: m.src.Node, Workload: m.id, Digest: m.g.Digest}
		rt := &fakeRuntime{}
		if !errors.Is(m.dst.Fence(back, rt), ErrAuthority) || !errors.Is(m.src.Prepare(back, rt), ErrAuthority) || rt.quarantined || rt.prepared {
			t.Fatal("unprotected return reached runtime")
		}
		if !m.dst.MayStart(m.id) || m.src.MayStart(m.id) {
			t.Fatal("changed ownership")
		}
		for _, l := range []Ledger{m.src, m.dst} {
			a, err := l.readRecord(m.id)
			must(t, err)
			if a.Version != m.g.recordVersion() || a.Version <= 4 || !a.Transfer.ProtectedLXC || a.Transfer.KeepStopped != stop {
				t.Fatal("lost protection in storage")
			}
			for _, keep := range []bool{false, true} {
				bad := a
				if keep {
					bad.Transfer.KeepStopped = !stop
				} else {
					bad.Transfer.ProtectedLXC = false
				}
				writeAuthority(t, l, m.id, bad)
				if _, _, err := l.Observation(m.id); !errors.Is(err, ErrAuthority) || l.MayStart(m.id) {
					t.Fatal("accepted altered intent")
				}
			}
		}
		m.g.VM = true
		if m.g.validMove() {
			t.Fatal("accepted LXC protection for a VM")
		}
	}
}

func TestProtectedComposeOwnership(t *testing.T) {
	m := newMove(t)
	m.g.ProtectedCompose = true
	m = m.prepared(t)
	weaker := m.g
	weaker.ProtectedCompose = false
	if _, err := m.src.Relinquish(m.dst.Node, weaker); !errors.Is(err, ErrAuthority) {
		t.Fatal("changed protection")
	}
	_, err := m.src.Relinquish(m.dst.Node, m.g)
	must(t, err)
	if err := m.dst.Accept(m.src.Node, weaker); !errors.Is(err, ErrAuthority) {
		t.Fatal("weaker grant")
	}
	must(t, m.dst.Accept(m.src.Node, m.g))
	must(t, m.src.ConfirmActivation(m.g))
	for _, l := range []Ledger{m.src, m.dst} {
		a, err := l.readRecord(m.id)
		must(t, err)
		if a.Version != 7 || !a.Transfer.ProtectedCompose {
			t.Fatal("missing protected project")
		}
	}
	back := Grant{Source: m.dst.Node, Destination: m.src.Node, Workload: m.id, Epoch: m.g.Epoch + 1, Digest: m.g.Digest, Transaction: uuid.NewString()}
	for _, asLXC := range []bool{false, true} {
		back.ProtectedLXC = asLXC
		if !errors.Is(m.dst.Fence(back, &fakeRuntime{}), ErrAuthority) || !errors.Is(m.src.Prepare(back, &fakeRuntime{}), ErrAuthority) {
			t.Fatal("unprotected or changed kind")
		}
	}
	back.ProtectedCompose = true
	if back.validMove() {
		t.Fatal("mixed kind")
	}
	back.ProtectedLXC = false
	back.KeepStopped = true
	if back.validMove() {
		t.Fatal("stopped Compose")
	}
	back.VM = true
	if back.validMove() {
		t.Fatal("VM accepted Compose")
	}
}
