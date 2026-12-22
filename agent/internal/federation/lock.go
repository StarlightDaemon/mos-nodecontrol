package federation

import (
	"context"
	"errors"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"time"
)

// The pairing marker is separate from saved requests. Only a valid,
// time-limited permit opens enrollment. Existing links are untouched.
const lockFile = "pairing.lock"

var errLocked = errors.New("Pairing is locked on this server. Choose Unlock pairing first.")

// Locked reports whether the lock is on. Any doubt (the marker cannot be
// examined) counts as locked.
func (p *Pairing) Locked() bool {
	return p.failed.Load() || PairingLocked(p.o.dir)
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
		if p.failed.Load() && p.o.Saved == nil {
			if err := SetPairingLock(p.o.dir, true); err != nil {
				return ErrPairingStorage
			}
		}
		// The automatic lock counts its period from here. This is saved
		// before the marker goes, so that the look for a due lock never sees
		// "unlocked" together with the old, finished period. In the network
		// process this directory is a read-only copy without that setting,
		// and the call does nothing.
		if err := AutoLockUnlocked(p.o.dir, time.Now()); err != nil {
			return errors.New("Pairing could not be unlocked: the automatic pairing lock setting cannot be updated (" + err.Error() + ").")
		}
		if err := SetPairingLock(p.o.dir, false); err != nil {
			return errors.New("Pairing could not be unlocked: the temporary pairing permission cannot be saved on this server's storage.")
		}
		p.mu.Lock()
		p.failed.Store(false)
		p.event("unlocked", "Pairing is unlocked. This server accepts pairing requests again.")
		p.mu.Unlock()
		if p.o.Discovery != nil {
			_ = p.o.Discovery.announce()
			_ = p.o.Discovery.Query()
		}
		p.Log("pairing unlocked")
		p.o.audit(audit.PairingUnlocked, actor, "", "")
		return nil
	}
	if err := SetPairingLock(p.o.dir, true); err != nil {
		return errors.New("Pairing could not be locked: this server's storage is not writable.")
	}
	if d := p.o.Discovery; d != nil {
		d.mu.Lock()
		clear(d.found)
		d.mu.Unlock()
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
	saveErr := p.save()
	p.mu.Unlock()
	for _, id := range mine {
		one, cancel := context.WithTimeout(ctx, 4*time.Second)
		_ = p.Cancel(one, id)
		cancel()
	}
	p.o.audit(audit.PairingLocked, actor, "", detail)
	p.Log("pairing locked")
	return saveErr
}
