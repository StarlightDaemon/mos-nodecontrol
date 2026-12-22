package identity

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"golang.org/x/sys/unix"
)

func pending(t *testing.T) (string, *Identity) {
	t.Helper()
	dir := testutil.RunDir(t)
	d, err := openStore(dir, false)
	mustStore(t, err)
	defer d.Close()
	mustStore(t, prepare(d))
	id, _, err := readPair(d, pendingRecord, "", false)
	mustStore(t, err)
	return dir, id
}

func TestIdentityInterruptedSetup(t *testing.T) {
	t.Run("match", func(t *testing.T) {
		dir, original := pending(t)
		if _, _, err := Signer(dir); err == nil {
			t.Fatal("signed before commit")
		}
		if _, err := LoadExpected(dir, original.NodeID); err == nil {
			t.Fatal("restored without commit")
		}
		got, created, err := LoadOrCreate(dir)
		mustStore(t, err)
		if !created || got.NodeID != original.NodeID || got.Fingerprint != original.Fingerprint {
			t.Fatal("regenerated interrupted identity")
		}
		if _, err := os.Lstat(filepath.Join(dir, pendingRecord)); !os.IsNotExist(err) {
			t.Fatal("pending record remained")
		}
		next, created, err := LoadOrCreate(dir)
		mustStore(t, err)
		if created || next.Fingerprint != got.Fingerprint {
			t.Fatal("changed on restart")
		}
	})
	t.Run("public stage only", func(t *testing.T) {
		dir, _ := pending(t)
		mustStore(t, os.Remove(filepath.Join(dir, KeyFile)))
		if id, created, err := LoadOrCreate(dir); err != nil || !created || id == nil {
			t.Fatal("could not initialize after early interruption", err)
		}
	})
	t.Run("mismatched key", func(t *testing.T) {
		dir, _ := pending(t)
		other, _ := pending(t)
		mustStore(t, os.Rename(filepath.Join(other, KeyFile), filepath.Join(dir, KeyFile)))
		refused(t, dir)
	})
	t.Run("missing public record", func(t *testing.T) {
		dir, _ := stored(t)
		mustStore(t, os.Remove(filepath.Join(dir, RecordFile)))
		key := filepath.Join(dir, KeyFile)
		before, err := os.Stat(key)
		mustStore(t, err)
		refused(t, dir)
		after, err := os.Stat(key)
		mustStore(t, err)
		if !same(before, after) {
			t.Fatal("overwrote existing key")
		}
	})
	t.Run("occupied key", func(t *testing.T) {
		dir := testutil.RunDir(t)
		aside := filepath.Join(dir, "aside")
		mustStore(t, os.WriteFile(aside, []byte("unrelated"), 0600))
		mustStore(t, os.Symlink(aside, filepath.Join(dir, KeyFile)))
		refused(t, dir)
	})
	t.Run("committed first", func(t *testing.T) {
		dir, _ := pending(t)
		d, err := openStore(dir, false)
		mustStore(t, err)
		defer d.Close()
		file := filepath.Join(dir, RecordFile)
		mustStore(t, os.WriteFile(file, []byte("first"), 0600))
		if _, err := finish(d); !errors.Is(err, ErrCorrupt) {
			t.Fatal("overwrote existing public record")
		}
		raw, err := os.ReadFile(file)
		mustStore(t, err)
		if string(raw) != "first" {
			t.Fatal("changed existing record")
		}
	})
}

func TestIdentitySingleInitializer(t *testing.T) {
	dir := testutil.RunDir(t)
	held, err := openStore(dir, false)
	mustStore(t, err)
	defer held.Close()
	mustStore(t, unix.Flock(int(held.Fd()), unix.LOCK_EX|unix.LOCK_NB))
	if _, created, err := LoadOrCreate(dir); !errors.Is(err, unix.EWOULDBLOCK) || created {
		t.Fatal("ignored busy store", err)
	}
	mustStore(t, unix.Flock(int(held.Fd()), unix.LOCK_UN))
	var group sync.WaitGroup
	var m sync.Mutex
	var owner string
	var winners int
	for range 12 {
		group.Add(1)
		go func() {
			defer group.Done()
			id, fresh, err := LoadOrCreate(dir)
			if errors.Is(err, unix.EWOULDBLOCK) {
				return
			}
			if err != nil {
				t.Error(err)
				return
			}
			m.Lock()
			defer m.Unlock()
			if fresh {
				winners++
			}
			if owner != "" && owner != id.Fingerprint {
				t.Error("two identities")
			}
			owner = id.Fingerprint
		}()
	}
	group.Wait()
	got, err := Existing(dir)
	mustStore(t, err)
	if winners != 1 || got.Fingerprint != owner {
		t.Fatal("lost winning identity")
	}
}
