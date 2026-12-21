package migration

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/google/uuid"
)

type fakeRuntime struct {
	fail                  bool
	quarantined, prepared bool
}

func (f *fakeRuntime) Quarantine(Grant) error {
	if f.fail {
		return errors.New("helper unavailable")
	}
	f.quarantined = true
	return nil
}
func (f *fakeRuntime) Prepare(Grant) error {
	if f.fail {
		return errors.New("artifact unavailable")
	}
	f.prepared = true
	return nil
}
func newLedger(t *testing.T) Ledger {
	t.Helper()
	dir := filepath.Join(testutil.TempDir(t), "authority")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return Ledger{dir, uuid.NewString()}
}
func TestDurableAuthority(t *testing.T) {
	a, b := newLedger(t), newLedger(t)
	id := uuid.NewString()
	g := Grant{Transaction: uuid.NewString(), Workload: id, Source: a.Node, Destination: b.Node, Epoch: 2, Digest: strings.Repeat("ab", 32)}
	run := &fakeRuntime{fail: true}
	if a.MayStart(id) || b.MayStart(id) {
		t.Fatal("started without authority")
	}
	if err := a.Adopt(id); err != nil {
		t.Fatal(err)
	}
	if err := a.Fence(g.intent(), run); err == nil || a.MayStart(id) {
		t.Fatal("failed quarantine must deny source start")
	}
	if _, err := a.Relinquish(b.Node, g); err == nil {
		t.Fatal("grant before confirmed fence")
	}
	run.fail = false
	if err := a.Fence(g, run); err != nil || !run.quarantined {
		t.Fatal("fence", err)
	}
	if err := b.Prepare(g, run); err != nil || !run.prepared || b.MayStart(id) {
		t.Fatal("prepare", err)
	}
	if _, err := a.Relinquish(a.Node, g); err == nil {
		t.Fatal("wrong prepared acknowledgement")
	}
	grant, err := a.Relinquish(b.Node, g)
	if err != nil {
		t.Fatal(err)
	}
	if a.MayStart(id) || b.MayStart(id) {
		t.Fatal("lost grant must leave both stopped")
	}
	// Reconstruct both components from disk. No in-memory transaction state
	// survives. Duplicate deliveries must not change owner or epoch.
	a = Ledger{a.Dir, a.Node}
	b = Ledger{b.Dir, b.Node}
	if retry, err := a.Relinquish(b.Node, g); err != nil || retry != grant {
		t.Fatal("grant replay", err)
	}
	if b.Accept(uuid.NewString(), grant) == nil {
		t.Fatal("wrong sender")
	}
	altered := grant
	altered.Digest = strings.Repeat("00", 32)
	if b.Accept(a.Node, altered) == nil {
		t.Fatal("wrong manifest accepted")
	}
	for range 2 {
		if err := b.Accept(a.Node, grant); err != nil {
			t.Fatal(err)
		}
	}
	if !b.MayStart(id) || a.MayStart(id) || a.Adopt(id) == nil {
		t.Fatal("wrong owner after transfer")
	}
	if a.ConfirmActivation(altered) == nil || b.ConfirmActivation(grant) == nil {
		t.Fatal("accepted a mismatched acknowledgement")
	}
	for range 2 {
		if err := a.ConfirmActivation(grant); err != nil {
			t.Fatal(err)
		}
	}
	if a.MayStart(id) {
		t.Fatal("confirmation authorized another start")
	}
	attempts := 0
	remove := func() error {
		attempts++
		if attempts == 1 {
			return errors.New("interrupted removal")
		}
		return nil
	}
	if a.RemoveRetained(grant, remove) == nil {
		t.Fatal("recorded incomplete removal")
	}
	if phase, _, err := a.Observation(id); err != nil || phase != "transferred" {
		t.Fatal(phase, err)
	}
	for range 2 {
		if err := a.RemoveRetained(grant, remove); err != nil {
			t.Fatal(err)
		}
	}
	if attempts != 2 {
		t.Fatal("repeated completed removal")
	}
	back := Grant{Transaction: uuid.NewString(), Workload: id, Source: b.Node, Destination: a.Node, Epoch: 3, Digest: g.Digest}
	if err := b.Fence(back, run); err != nil {
		t.Fatal(err)
	}
	if err := a.Prepare(back, run); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Relinquish(a.Node, back); err != nil {
		t.Fatal(err)
	}
	if err := a.Accept(b.Node, back); err != nil {
		t.Fatal(err)
	}
	if a.ConfirmActivation(grant) == nil {
		t.Fatal("stale acknowledgement affected new owner")
	}
	if b.Accept(a.Node, grant) == nil || b.MayStart(id) || !a.MayStart(id) {
		t.Fatal("stale grant revived old owner")
	}
}
func TestCompetingMoves(t *testing.T) {
	source := newLedger(t)
	id := uuid.NewString()
	if err := source.Adopt(id); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	result := make(chan bool, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			g := Grant{Transaction: uuid.NewString(), Workload: id, Source: source.Node, Destination: uuid.NewString(), Epoch: 2, Digest: strings.Repeat("ab", 32)}
			result <- (source.Fence(g, &fakeRuntime{}) == nil)
		}()
	}
	wg.Wait()
	if (<-result) == (<-result) {
		t.Fatal("expected exactly one accepted transfer")
	}
}
