package privsep

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
)

// The mirror is the network process's working folder: a private directory in
// RAM that it owns, holding copies of the public facts it reads all the time
// (the registry, the cluster address, the lock marker, the waiting pairing
// requests). The main process writes the copies; it never reads anything
// back from the folder, and the private key is never placed there.

// mirrored lists the files copied on every sync. pairing.json is copied only
// once, by SeedMirror: after that the network process is its only writer.
var mirrored = []string{federation.RegistryFile, federation.AddressFile, federation.LockFile}

// PrepareMirror creates the folder (mode 0700), empties it and gives it to
// owner. Its parent must not be writable by anyone but the caller.
func PrepareMirror(dir string, owner *Owner) error {
	if !filepath.IsAbs(dir) {
		return errors.New("privsep: mirror path must be absolute")
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return fmt.Errorf("privsep: %s is not a directory", dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		// Whatever an earlier network process left is not trusted or kept.
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	if owner != nil {
		if err := os.Lchown(dir, owner.UID, owner.GID); err != nil {
			return err
		}
	}
	return os.Chmod(dir, 0o700)
}

// SyncMirror copies the registry, the address and the lock marker from the
// state directory into the mirror, removing copies whose source is gone.
func (h *Helper) SyncMirror() error {
	if h.MirrorDir == "" {
		return nil
	}
	for _, name := range mirrored {
		if err := h.copyToMirror(name); err != nil {
			return err
		}
	}
	return nil
}

// Refresh is SyncMirror for callers outside a helper request: the main
// process calls it after it changed the registry or the address itself.
func (h *Helper) Refresh() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.SyncMirror()
}

// SetLock writes or removes the authoritative pairing lock marker and
// refreshes the copy. Only the administrator's own actions reach it; the
// network process has no request that does.
func (h *Helper) SetLock(locked bool) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := federation.SetPairingLock(h.StateDir, locked); err != nil {
		return err
	}
	return h.SyncMirror()
}

// Seed is SeedMirror for the supervisor, outside a helper request.
func (h *Helper) Seed() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.SeedMirror()
}

// SeedMirror is SyncMirror plus the saved pairing requests, for a network
// process that is about to start.
func (h *Helper) SeedMirror() error {
	if err := h.SyncMirror(); err != nil {
		return err
	}
	return h.copyToMirror(federation.PairingFile)
}

func (h *Helper) copyToMirror(name string) error {
	data, err := os.ReadFile(filepath.Join(h.StateDir, name))
	if errors.Is(err, os.ErrNotExist) {
		if e := os.Remove(filepath.Join(h.MirrorDir, name)); e != nil && !errors.Is(e, os.ErrNotExist) {
			return e
		}
		return nil
	}
	if err != nil {
		if name == federation.LockFile {
			// Any doubt about the lock counts as locked, on both sides.
			return writeAtomic(h.MirrorDir, name, nil, h.Owner)
		}
		return err
	}
	return writeAtomic(h.MirrorDir, name, data, h.Owner)
}

// writeAtomic writes dir/name through a new, exclusively created temporary
// file and a rename, so a reader sees the old or the new content and a
// planted link is never followed.
func writeAtomic(dir, name string, data []byte, owner *Owner) error {
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return err
	}
	tmp := filepath.Join(dir, "."+name+"-"+hex.EncodeToString(suffix[:]))
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	_, err = f.Write(data)
	if err == nil && owner != nil {
		err = f.Chown(owner.UID, owner.GID)
	}
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, name)); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
	return nil
}
