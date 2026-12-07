package federation

import (
	"context"
	"errors"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"os"
	"path/filepath"
	"time"
)

// The pairing lock is a marker file in the state directory. While it exists
// this server refuses pairing requests and introductions and starts none
// itself. Existing links are untouched. A marker file, rather than a field in
// pairing.json, so that a damaged requests file can never unlock the server.
const lockFile = "pairing.lock"

var errLocked = errors.New("Pairing is locked on this server. Choose Unlock pairing first.")

func (p *Pairing) lockPath() string { return filepath.Join(p.o.dir, lockFile) }

// Locked reports whether the lock is on. Any doubt (the marker cannot be
// examined) counts as locked.
func (p *Pairing) Locked() bool {
	_, err := os.Lstat(p.lockPath())
	return err == nil || !errors.Is(err, os.ErrNotExist)
}

// SetLocked turns the lock on or off. Turning it on closes every waiting
// request in both directions: requests from other servers are answered as
// locked, and this server's own requests are cancelled on the servers that
// hold them.
func (p *Pairing) SetLocked(ctx context.Context, locked bool) error {
	return p.setLocked(ctx, locked, audit.Administrator, "")
}

// LockByServer turns the lock on as this server's own act (the automatic
// lock, D-039): the same lock, recorded as done by the server.
func (p *Pairing) LockByServer(ctx context.Context) error {
	return p.setLocked(ctx, true, audit.Server, "automatic")
}

func (p *Pairing) setLocked(ctx context.Context, locked bool, actor, detail string) error {
	if !locked {
		// The automatic lock counts its period from here. This is saved
		// before the marker goes, so that the look for a due lock never sees
		// "unlocked" together with the old, finished period. In the network
		// process this directory is a read-only copy without that setting,
		// and the call does nothing.
		if err := AutoLockUnlocked(p.o.dir, time.Now()); err != nil {
			return errors.New("Pairing could not be unlocked: the automatic pairing lock setting cannot be updated (" + err.Error() + ").")
		}
		if err := os.Remove(p.lockPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return errors.New("Pairing could not be unlocked: the lock marker cannot be removed from this server's storage.")
		}
		p.mu.Lock()
		p.event("unlocked", "Pairing is unlocked. This server accepts pairing requests again.")
		p.mu.Unlock()
		p.Log("pairing unlocked")
		p.o.audit(audit.PairingUnlocked, actor, "", "")
		return nil
	}
	f, err := os.OpenFile(p.lockPath(), os.O_WRONLY|os.O_CREATE, 0o600)
	if err == nil {
		err = f.Sync()
		if e := f.Close(); err == nil {
			err = e
		}
	}
	if err != nil {
		return errors.New("Pairing could not be locked: this server's storage is not writable.")
	}
	p.mu.Lock()
	p.load()
	keep := p.in[:0]
	for _, r := range p.in {
		if r.State == "approved" {
			keep = append(keep, r) // already enrolled here; let it finish or show as one-sided
			continue
		}
		p.close(r.ID, "locked")
	}
	p.in = keep
	var mine []string
	for _, r := range p.out {
		mine = append(mine, r.ID)
	}
	p.event("locked", "Pairing is locked. This server refuses pairing requests and introductions until you choose Unlock pairing. Existing links are unchanged.")
	p.save()
	p.mu.Unlock()
	for _, id := range mine {
		one, cancel := context.WithTimeout(ctx, 4*time.Second)
		_ = p.Cancel(one, id)
		cancel()
	}
	p.o.audit(audit.PairingLocked, actor, "", detail)
	p.Log("pairing locked")
	return nil
}
