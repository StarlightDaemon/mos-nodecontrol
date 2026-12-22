package federation

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

func failedSave(string, []byte) error { return errors.New("private-storage-detail") }

// Rapid local publications must not turn a readable record into either an
// empty registry or a failed permission check. Use short, distinct complete
// records and the real publication path. External replacements are tested
// separately below, without any cooperation from the writer.
func TestRegistryDuringLocalPublication(t *testing.T) {
	dir := testutil.RunDir(t)
	tmp := filepath.Join(dir, ".ready")
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(tmp, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
		if err := publishRegistry(dir, tmp); err != nil {
			t.Fatal(err)
		}
	}
	const first, second = "first record", "the complete second record"
	write(first)
	var readers, ready sync.WaitGroup
	done := make(chan struct{})
	defer readers.Wait()
	defer close(done)
	for range 3 {
		readers.Add(1)
		ready.Add(1)
		go func() {
			defer readers.Done()
			ready.Done()
			for {
				select {
				case <-done:
					return
				default:
				}
				b, err := registryBytes(dir)
				if err != nil || string(b) != first && string(b) != second {
					t.Error("lost a complete registry during local publication")
					return
				}
			}
		}()
	}
	ready.Wait()
	for range 128 {
		write(second)
		write(first)
	}
}

func TestPrivateSnapshotDuringAtomicReplacement(t *testing.T) {
	for _, kind := range []string{"normal", "missing", "public", "linked", "repeat"} {
		t.Run(kind, func(t *testing.T) {
			path := filepath.Join(testutil.TempDir(t), RegistryFile)
			write := func(name, text string) {
				t.Helper()
				if err := os.WriteFile(name, []byte(text), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write(path, "old")
			attempts := 0
			result, err := privateSnapshot(func() (*os.File, error) {
				attempts++
				f, err := os.Open(path)
				if err != nil || attempts > 1 && kind != "repeat" {
					return f, err
				}
				write(path+".next", "current")
				if err := os.Rename(path+".next", path); err != nil {
					t.Fatal(err)
				}
				switch kind {
				case "missing":
					err = os.Remove(path)
				case "public":
					err = os.Chmod(path, 0644)
				case "linked":
					err = os.Link(path, path+".other")
				}
				if err != nil {
					t.Fatal(err)
				}
				return f, nil
			}, 256)
			if kind == "normal" {
				if err != nil || string(result) != "current" || attempts != 2 {
					t.Fatal("lost current replacement")
				}
			} else if !errors.Is(err, errUnsafeState) || len(result) != 0 || attempts > 4 {
				t.Fatal("accepted unsafe or missing replacement")
			}
		})
	}
}

func TestPairingWriteFailureCannotResurrectRequest(t *testing.T) {
	for _, act := range []string{"cancel", "decline", "approve"} {
		t.Run(act, func(t *testing.T) {
			a, b, rec := pairingStep(t)
			n := b
			if act == "cancel" {
				n = a
				if err := b.view.Pair.Approve(rec.ID); err != nil {
					t.Fatal(err)
				}
			}
			n.view.Saved = failedSave
			var err error
			switch act {
			case "cancel":
				err = n.view.Pair.Cancel(bg, rec.ID)
			case "decline":
				err = n.view.Pair.Decline(rec.ID)
			case "approve":
				err = n.view.Pair.Approve(rec.ID)
			}
			if err == nil || strings.Contains(err.Error(), "private-storage-detail") || !n.view.Pair.Locked() || !PairingLocked(n.dir) {
				t.Fatal("unconfirmed decision left enrollment open or disclosed storage details")
			}
			if act == "approve" && (!strings.Contains(err.Error(), "one-sided") || len(b.peers()) != 1) {
				t.Fatal("durable enrollment was not reported")
			}
			if act != "approve" && !errors.Is(err, ErrPairingStorage) {
				t.Fatal("unexpected storage result", err)
			}
			// Simulate recovery from the old file, then an explicit new
			// window. The old permit cannot follow it.
			n.restart()
			n.lock(false)
			if n.view.Pair.Approve(rec.ID) == nil {
				t.Fatal("old approval still usable")
			}
			if act == "cancel" {
				eventually(t, "old request to be discarded", func() bool { return len(n.outgoing()) == 0 })
			}
			if len(a.peers()) != 0 || (act == "decline" && len(b.peers()) != 0) {
				t.Fatal("failed save produced an unexpected link")
			}
		})
	}
}

func TestPendingRequestRequiresConfirmedWrite(t *testing.T) {
	for _, sender := range []bool{true, false} {
		l := newLAN()
		a, b := newLANNode(t, l, "alpha", 5), newLANNode(t, l, "beta", 6)
		n := b
		if sender {
			n = a
		}
		n.view.Saved = func(name string, content []byte) error {
			if !strings.Contains(string(content), `"nonce_a":"`) {
				t.Error("tried to save an unconfirmed challenge")
			}
			return failedSave(name, content)
		}
		a.start()
		b.start()
		if _, err := a.view.Pair.Request(bg, b.id.Fingerprint, b.endpoint, ""); err == nil || strings.Contains(err.Error(), "private-storage-detail") {
			t.Fatal("unconfirmed pairing result")
		}
		if !n.view.Pair.Locked() || len(b.waiting())+len(a.outgoing())+len(n.peers()) != 0 {
			t.Fatal("unrecorded request retained")
		}
		select {
		case <-n.notes:
			t.Fatal("notification for an unconfirmed request")
		default:
		}
	}
}

func TestApprovalStopsAtRemovalOrExpiry(t *testing.T) {
	for _, act := range []string{"removed", "expired"} {
		t.Run(act, func(t *testing.T) {
			a, b, rec := pairingStep(t)
			if err := b.view.Pair.Approve(rec.ID); err != nil {
				t.Fatal(err)
			}
			if act == "removed" {
				if err := Revoke(b.dir, a.id.Fingerprint); err != nil {
					t.Fatal(err)
				}
				// No intervening page refresh to discard old approvals.
			} else {
				b.offset.Store(int64(pairLifetime + time.Second))
			}
			a.view.Pair.poll(bg, rec)
			if len(a.peers()) != 0 || len(a.outgoing()) != 0 {
				t.Fatal("late approval enrolled the caller")
			}
			data, err := ReadPairingFile(b.dir)
			if err != nil || strings.Contains(string(data), `"nonce_a":"`) || strings.Contains(string(data), `"nonce_b":"`) || strings.Contains(string(data), `"commitment":"`) {
				t.Fatal("expired code inputs retained")
			}
			if act == "expired" {
				b.restart()
				if rows := b.waiting(); len(rows) != 1 || rows[0].Code != "" || rows[0].State != "one-sided" {
					t.Fatal("lost recovery warning or exposed a code")
				}
			}
		})
	}
}

func TestAmbiguousPermissionsNeverReachWorkerOrGrantAccess(t *testing.T) {
	a, b := newNode(t, 1), newNode(t, 2)
	enroll(t, b, a, time.Now())
	path := filepath.Join(a.dir, RegistryFile)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	const key = `"inventory":false`
	for _, change := range []string{key + `,"Inventory":true`, key + `,"future":true`} {
		bad := strings.Replace(string(data), key, change, 1)
		if bad == string(data) || os.WriteFile(path, []byte(bad), 0600) != nil {
			t.Fatal("could not prepare invalid permissions")
		}
		if _, err := AccessFor(a.dir, b.id.NodeID); err == nil {
			t.Fatal("read ambiguous permissions")
		}
		if data, err := NetworkState(a.dir, RegistryFile); err == nil || len(data) != 0 {
			t.Fatal("copied ambiguous registry")
		}
	}
}

func TestReadPairingFileRequiresPrivateUnambiguousState(t *testing.T) {
	for _, why := range []string{"link", "hardlink", "public", "oversize", "repeated", "extra", "truncated", "null", "invalid-request"} {
		t.Run(why, func(t *testing.T) {
			dir := testutil.TempDir(t)
			path := filepath.Join(dir, PairingFile)
			if err := writePairingState(dir, EmptyPairingState()); err != nil {
				t.Fatal(err)
			}
			if _, err := ReadPairingFile(dir); err != nil {
				t.Fatal(err)
			}
			var err error
			switch why {
			case "link":
				if err = os.Rename(path, path+".orig"); err == nil {
					err = os.Symlink(path+".orig", path)
				}
			case "hardlink":
				err = os.Link(path, path+".other")
			case "public":
				err = os.Chmod(path, 0640)
			case "oversize":
				err = os.Truncate(path, maxPairingState+1)
			case "repeated":
				err = os.WriteFile(path, []byte(`{"version":1,"Version":1,"inbound":[],"outbound":[]}`), 0600)
			case "extra":
				err = os.WriteFile(path, append(EmptyPairingState(), '0'), 0600)
			case "truncated":
				err = os.WriteFile(path, []byte("{"), 0600)
			case "null":
				err = os.WriteFile(path, []byte(`{"version":1,"inbound":[],"outbound":null}`), 0600)
			case "invalid-request":
				err = os.WriteFile(path, []byte(`{"version":1,"inbound":[{}],"outbound":[]}`), 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if data, err := ReadPairingFile(dir); !errors.Is(err, ErrPairingStorage) || len(data) != 0 {
				t.Fatal("unsafe pairing state was read")
			}
		})
	}
}
