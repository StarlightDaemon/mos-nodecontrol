package federation

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

func TestEnrollmentWindowIsAnExplicitBoundedPermission(t *testing.T) {
	dir := testutil.TempDir(t)
	path := filepath.Join(dir, lockFile)
	if !PairingLocked(dir) {
		t.Fatal("new or upgraded installation started open")
	}
	for _, v := range []string{"", "bad", permitPrefix + "-1", permitPrefix + "0", strings.Repeat("a", 4096)} {
		if err := os.WriteFile(path, []byte(v), 0600); err != nil {
			t.Fatal(err)
		}
		if !PairingLocked(dir) {
			t.Fatal("invalid marker opened pairing")
		}
	}
	if err := SetPairingLock(dir, false); err != nil {
		t.Fatal(err)
	}
	end, open := pairingWindow(dir, time.Now())
	if !open || time.Until(end) > 10*time.Minute || time.Until(end) < 599*time.Second {
		t.Fatal("wrong window", end)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("marker mode")
	}
	for _, test := range []struct {
		at   time.Time
		want bool
	}{
		{end.Add(-enrollmentWindow - time.Nanosecond), false},
		{end.Add(-enrollmentWindow), true}, {end.Add(-time.Nanosecond), true},
		{end, false}, {end.Add(time.Minute), false},
	} {
		if _, ok := pairingWindow(dir, test.at); ok != test.want {
			t.Fatalf("open at %v = %v", test.at, ok)
		}
	}
	if err := SetPairingLock(dir, false); err != nil {
		t.Fatal(err)
	}
	if next, ok := pairingWindow(dir, time.Now()); !ok || !end.Equal(next) {
		t.Fatal("repeat extended a window")
	}
	elsewhere := filepath.Join(dir, "elsewhere")
	if err := os.Rename(path, elsewhere); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, path); err != nil {
		t.Fatal(err)
	}
	if !PairingLocked(dir) {
		t.Fatal("followed a link to an active permit")
	}
	if err := SetPairingLock(dir, true); err != nil || !PairingLocked(dir) {
		t.Fatal("cannot lock safely over a symlink", err)
	}
	if info, err := os.Stat(elsewhere); err != nil || info.Size() == 0 {
		t.Fatal("changed the link target")
	}
}

func TestWindowExpiresWithoutSchedulerAndDoesNotResumeOldRequests(t *testing.T) {
	l := newLAN()
	a, b := newLANNode(t, l, "nas-a", 5).start(), newLANNode(t, l, "nas-b", 6).start()
	if err := writePairingLock(b.dir, false, time.Now().Add(-9*time.Minute)); err != nil {
		t.Fatal(err)
	}
	before, open := pairingWindow(b.dir, time.Now())
	if !open {
		t.Fatal("setup closed")
	}
	a.request(b)
	eventually(t, "one waiting request", func() bool { return len(b.waiting()) == 1 })
	request := b.waiting()[0]
	if request.SecondsLeft < 55 || request.SecondsLeft > 60 {
		t.Fatalf("request outlives the local window: %d", request.SecondsLeft)
	}
	b.restart()
	if after, ok := pairingWindow(b.dir, time.Now()); !ok || !after.Equal(before) || len(b.waiting()) != 1 {
		t.Fatal("restart changed an active window")
	}
	if err := writePairingLock(b.dir, false, time.Now().Add(-enrollmentWindow)); err != nil {
		t.Fatal(err)
	}
	if !b.view.Pair.Locked() || !b.view.State("0.9.9").PairingLocked {
		t.Fatal("expired window still open")
	}
	if _, err := b.view.Announcement(time.Now()); !errors.Is(err, errLocked) {
		t.Fatal("broadcast after expiry", err)
	}
	if err := b.view.Pair.Approve(request.ID); !errors.Is(err, errLocked) {
		t.Fatal("approved after expiry", err)
	}
	if due, minutes := AutoLockDue(b.dir, time.Now()); !due || minutes != 10 {
		t.Fatal("expired state not due for cleanup")
	}
	b.lock(false)
	if err := b.view.Pair.Approve(request.ID); err == nil || len(b.peers()) > 0 {
		t.Fatal("a previous request revived in a new window")
	}
}

func TestExpiredWindowPreventsFinalAdd(t *testing.T) {
	n := newNode(t, 1)
	other := newNode(t, 2)
	window := PairingWindowID(n.dir)
	if err := writePairingLock(n.dir, false, time.Now().Add(-11*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := (FileRegistry{Dir: n.dir}).Add(Peer{NodeID: other.id.NodeID, Fingerprint: other.id.Fingerprint, Endpoint: other.endpoint}, window); !errors.Is(err, errLocked) {
		t.Fatal("added after expiry", err)
	}
}

func TestDirectBatchFinishesOnlyAfterEverySelectedPeer(t *testing.T) {
	lan := newLAN()
	a, b, c := newLANNode(t, lan, "owner", 5), newLANNode(t, lan, "second", 6), newLANNode(t, lan, "third", 7)
	for _, n := range []*lanNode{a, b, c} {
		n.view.Pair.AcceptIntroductions = false
		n.start()
		n.announce()
	}
	hear(t, a, b, c)
	result, err := a.view.PairSelected(bg, []PairTarget{{b.id.Fingerprint, b.endpoint, b.name}, {c.id.Fingerprint, c.endpoint, c.name}})
	if err != nil || len(result.Requested) != 2 {
		t.Fatal("batch request", err)
	}
	codes := map[string]string{}
	for _, req := range result.Requested {
		codes[req.Fingerprint] = req.Code
	}
	b.approveFrom(a, codes[b.id.Fingerprint])
	eventually(t, "first link and recipient closure", func() bool { return linked(a, b) && b.view.Pair.Locked() })
	if a.view.Pair.Locked() || c.view.Pair.Locked() || len(a.outgoing()) != 1 {
		t.Fatal("first approval ended another pending request")
	}
	c.approveFrom(a, codes[c.id.Fingerprint])
	eventually(t, "last confirmation closes both ends", func() bool { return linked(a, c) && a.view.Pair.Locked() && c.view.Pair.Locked() })
	if linked(b, c) || len(b.peers()) != 1 || len(c.peers()) != 1 {
		t.Fatal("an extra link was made")
	}
	if status, _ := rawCall(t, a, b, "GET", "/v1/node", nil); status != 200 {
		t.Fatal("confirmed link stopped answering", status)
	}
}

func TestStaleCompletionCannotCloseAnotherWindow(t *testing.T) {
	a, b := newNode(t, 1), newNode(t, 2)
	reg := FileRegistry{Dir: a.dir}
	end, open := pairingWindow(a.dir, time.Now())
	if !open {
		t.Fatal("test setup")
	}
	closeAs := func(window int64, pin string, want bool) {
		t.Helper()
		got, err := reg.FinishEnrollment(window, pin)
		if err != nil || got != want || PairingLocked(a.dir) != want {
			t.Fatalf("closed %v, want %v, err %v", got, want, err)
		}
	}
	closeAs(end.UnixNano(), b.id.Fingerprint, false)
	if err := reg.Add(Peer{NodeID: b.id.NodeID, Fingerprint: b.id.Fingerprint, Endpoint: b.endpoint, Added: time.Now().Unix()}, end.UnixNano()); err != nil {
		t.Fatal(err)
	}
	closeAs(end.UnixNano(), b.id.Fingerprint, true)
	if err := SetPairingLock(a.dir, false); err != nil {
		t.Fatal(err)
	}
	closeAs(end.UnixNano(), b.id.Fingerprint, false)
}
