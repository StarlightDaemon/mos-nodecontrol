package logging

import (
	"os"
	"path/filepath"
	"sync"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
)

// Destination retains a capped fallback log and moves subsequent writes to a
// pinned pool when it becomes available. It never copies old RAM logs to boot.
type Destination struct {
	mu   sync.Mutex
	cfg  *config.Config
	max  int64
	file *File
	pool *mos.PoolDir
	path string
}

func NewDestination(cfg *config.Config, max int64) *Destination {
	return &Destination{cfg: cfg, max: max}
}
func (d *Destination) Select(reopen bool) (path, warning string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	want := filepath.Join(d.cfg.FallbackLogDir, config.LogFileName)
	var anchor *mos.PoolDir
	if pool := d.cfg.PoolMountPath(); pool != "" {
		if d.pool != nil && d.pool.Mounted() {
			if reopen {
				if err := d.file.Reopen(); err != nil {
					return d.path, err.Error()
				}
			}
			return d.path, ""
		}
		var err error
		anchor, err = mos.OpenPoolDir(d.cfg.MountInfoPath, pool, "logs")
		if err != nil {
			warning = "pool log unavailable: " + err.Error()
		} else {
			want = filepath.Join(pool, config.PoolLogSubdir, config.LogFileName)
		}
	} else {
		warning = "no log pool configured; logging to " + d.cfg.FallbackLogDir + " (RAM-backed, lost at reboot)"
	}
	if d.file != nil && d.pool == nil && anchor == nil && !reopen {
		return d.path, warning
	}
	var next *File
	var err error
	if anchor != nil {
		next, err = openLog(want, anchor.Path(), true, d.max)
	} else {
		next, err = Open(want, d.max)
	}
	if err != nil {
		if anchor != nil {
			anchor.Close()
		}
		return d.path, "log file unavailable: " + err.Error()
	}
	if d.file != nil {
		d.file.Close()
	}
	if d.pool != nil {
		d.pool.Close()
	}
	d.file, d.pool, d.path = next, anchor, want
	return want, warning
}
func (d *Destination) Write(b []byte) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.file == nil {
		return 0, os.ErrClosed
	}
	return d.file.Write(b)
}
func (d *Destination) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.file == nil {
		return nil
	}
	err := d.file.Close()
	d.file = nil
	if d.pool != nil {
		d.pool.Close()
		d.pool = nil
	}
	return err
}
