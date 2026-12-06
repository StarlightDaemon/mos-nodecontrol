package audit

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

const pin = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// memoryBackend stands in for the task database.
type memoryBackend struct {
	rows []Entry
	seq  uint64
	fail bool
}

func (b *memoryBackend) AppendAudit(e Entry) error {
	if b.fail {
		return errors.New("pool gone")
	}
	b.seq++
	e.Seq = b.seq
	b.rows = append(b.rows, e)
	return nil
}
func (b *memoryBackend) AuditSince(seq uint64, limit int) ([]Entry, error) {
	var out []Entry
	for _, e := range b.rows {
		if e.Seq > seq && len(out) < limit {
			out = append(out, e)
		}
	}
	return out, nil
}
func (b *memoryBackend) AuditTail(limit int) ([]Entry, error) {
	if len(b.rows) > limit {
		return b.rows[len(b.rows)-limit:], nil
	}
	return b.rows, nil
}
func (b *memoryBackend) PruneAudit(time.Time, int) error { return nil }

// Only entries from the fixed vocabulary are recorded, and nothing that
// looks like a path, an address with a scheme, markup or free text gets in.
func TestOnlyTheVocabularyIsRecorded(t *testing.T) {
	l := New("run")
	l.Add(PairingApproved, Administrator, pin, "")
	l.Add("made-up-kind", Administrator, pin, "")
	l.Add(PairingApproved, "root", pin, "")
	l.Add(PairingApproved, "alice", pin, "")
	l.Add(PeerRemoved, Peer, "/etc/passwd", "here")
	l.Add(PeerRemoved, Peer, "../node.key", "here")
	l.Add(PeerRemoved, Peer, pin, "<script>alert(1)</script>")
	l.Add(Task, Server, "6f1e2d3c-4b5a-4978-8695-a4b3c2d1e0f9", "move lxc/web succeeded")
	l.Add(Task, Server, "6f1e2d3c-4b5a-4978-8695-a4b3c2d1e0f9", strings.Repeat("x", 500))
	got := l.Since("", 0, 0)
	if !got.Full || got.Persistent || len(got.Entries) != 6 {
		t.Fatalf("answer: %+v", got)
	}
	for i, e := range got.Entries {
		if e.Seq != uint64(i+1) || e.Time == "" {
			t.Fatalf("entry %d: %+v", i, e)
		}
		if _, err := time.Parse(time.RFC3339, e.Time); err != nil || !strings.HasSuffix(e.Time, "Z") {
			t.Fatalf("time %q", e.Time)
		}
		if strings.ContainsAny(e.Subject+e.Detail, "<>\\\"'") || strings.HasPrefix(e.Subject, "/") || strings.Contains(e.Subject, "..") {
			t.Fatalf("entry %d kept %q %q", i, e.Subject, e.Detail)
		}
	}
	if got.Entries[1].Subject != "" || got.Entries[2].Subject != "" || got.Entries[3].Detail != "" || got.Entries[4].Detail != "move lxc/web succeeded" || len(got.Entries[5].Detail) > 120 {
		t.Fatalf("cleaning: %+v", got.Entries)
	}
	// The JSON carries exactly the reviewed fields.
	raw, _ := json.Marshal(got.Entries[0])
	var fields map[string]any
	_ = json.Unmarshal(raw, &fields)
	for name := range fields {
		if !map[string]bool{"seq": true, "time": true, "kind": true, "actor": true, "subject": true, "detail": true}[name] {
			t.Fatalf("unreviewed field %q", name)
		}
	}
}

// Without a pool the record holds the newest 1,000 entries.
func TestMemoryRecordIsBounded(t *testing.T) {
	l := New("run")
	for i := 0; i < MemoryRows+250; i++ {
		l.Add(PairingLocked, Administrator, "", "")
	}
	got := l.Since("", 0, 0)
	if len(got.Entries) != MaxAnswer || got.Entries[MaxAnswer-1].Seq != MemoryRows+250 || got.Next != MemoryRows+250 {
		t.Fatalf("%d entries, last %d", len(got.Entries), got.Next)
	}
	l.mu.Lock()
	kept := len(l.mem)
	l.mu.Unlock()
	if kept != MemoryRows {
		t.Fatalf("kept %d", kept)
	}
}

// A reader that holds a cursor gets only what is new; a reader whose cursor
// is from another run, or from before the record moved to the pool, starts
// again and is told so.
func TestCursorAndEpoch(t *testing.T) {
	l := New("run")
	for i := 0; i < 3; i++ {
		l.Add(PairingLocked, Administrator, "", "")
	}
	first := l.Since("", 0, 0)
	if !first.Full || len(first.Entries) != 3 || first.Next != 3 {
		t.Fatalf("first: %+v", first)
	}
	if again := l.Since(first.Epoch, first.Next, 0); again.Full || len(again.Entries) != 0 || again.Next != 3 {
		t.Fatalf("nothing new: %+v", again)
	}
	l.Add(PairingUnlocked, Administrator, "", "")
	delta := l.Since(first.Epoch, first.Next, 0)
	if delta.Full || len(delta.Entries) != 1 || delta.Entries[0].Kind != PairingUnlocked || delta.Next != 4 {
		t.Fatalf("delta: %+v", delta)
	}
	if other := l.Since("another-run-0", 4, 0); !other.Full || len(other.Entries) != 4 {
		t.Fatalf("other epoch: %+v", other)
	}
	// A small limit cuts the answer and says so.
	if cut := l.Since(first.Epoch, 0, 2); len(cut.Entries) != 2 || !cut.More || cut.Next != 2 {
		t.Fatalf("cut: %+v", cut)
	}

	// The pool arrives: memory is written out in order and the epoch changes.
	b := &memoryBackend{}
	l.Attach(b)
	if len(b.rows) != 4 || b.rows[3].Kind != PairingUnlocked {
		t.Fatalf("flushed: %+v", b.rows)
	}
	moved := l.Since(delta.Epoch, delta.Next, 0)
	if !moved.Full || !moved.Persistent || moved.Epoch == first.Epoch || len(moved.Entries) != 4 {
		t.Fatalf("after attach: %+v", moved)
	}
	l.Add(ControlsEnabled, Administrator, "", "")
	if next := l.Since(moved.Epoch, moved.Next, 0); next.Full || len(next.Entries) != 1 || next.Entries[0].Seq != 5 {
		t.Fatalf("on the pool: %+v", next)
	}
	// The pool refuses a write: the entry is kept and written later.
	b.fail = true
	l.Add(ControlsDisabled, Administrator, "", "")
	l.Detach()
	gone := l.Since(moved.Epoch, 5, 0)
	if !gone.Full || gone.Persistent || len(gone.Entries) != 1 || gone.Entries[0].Kind != ControlsDisabled {
		t.Fatalf("after detach: %+v", gone)
	}
	b.fail = false
	l.Attach(b)
	if back := l.Since("", 0, 0); len(back.Entries) != 6 || back.Entries[5].Kind != ControlsDisabled || fmt.Sprint(back.Epoch) == gone.Epoch {
		t.Fatalf("after return: %+v", back)
	}
}
