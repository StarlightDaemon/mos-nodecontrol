package vmguard

import (
	"bytes"
	"os"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
)

// A shared, nonblocking lock excludes enrollment while the protected
// catalog and exact authority directory are held. Recheck their original
// names as well as the descriptors before accepting any transition.
type launchScope struct {
	host    launchHost
	dir     *os.File
	file    *os.File
	vault   vault
	catalog catalog
	set     LaunchSet
}

func (h launchHost) scope() (launchScope, error) {
	dir, err := h.directory(false)
	if err != nil {
		return launchScope{}, ErrLaunch
	}
	c, file, err := h.load(dir)
	if err != nil {
		dir.Close()
		return launchScope{}, ErrLaunch
	}
	v, err := h.system.openVault(c, h.pools)
	if err != nil {
		file.Close()
		dir.Close()
		return launchScope{}, ErrLaunch
	}
	s, err := c.set(v.protection)
	if err != nil {
		file.Close()
		dir.Close()
		v.dir.Close()
		return launchScope{}, ErrLaunch
	}
	s.ledger.Dir = v.path()
	s.inspect = h.inspect
	return launchScope{h, dir, file, v, c, s}, nil
}
func (scope launchScope) close() {
	scope.vault.dir.Close()
	scope.file.Close()
	scope.dir.Close()
}

func sameOpenFile(a, b *os.File) bool {
	before, e1 := a.Stat()
	after, e2 := b.Stat()
	return e1 == nil && e2 == nil && os.SameFile(before, after)
}

func (scope launchScope) recheck() error {
	fresh, err := scope.host.scope()
	if err != nil {
		return ErrLaunch
	}
	defer fresh.close()
	a, e1 := scope.catalog.encode()
	b, e2 := fresh.catalog.encode()
	if e1 != nil || e2 != nil || !sameOpenFile(scope.dir, fresh.dir) ||
		!sameOpenFile(scope.file, fresh.file) || !bytes.Equal(a, b) {
		return ErrLaunch
	}
	return nil
}
func (scope launchScope) approved(name string) (LaunchGuest, migration.VMGuard, error) {
	g, ok := scope.set.guests[name]
	if !ok {
		return LaunchGuest{}, migration.VMGuard{}, ErrObservation
	}
	v, err := scope.set.ledger.BindVM(g.Workload, g.Registration.binding)
	if err != nil {
		return LaunchGuest{}, migration.VMGuard{}, ErrObservation
	}
	return g, v, nil
}
