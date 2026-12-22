package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// exportServer is a server whose state is on the mounted pool "tank", with a
// metrics export file configured in a folder on a second pool "data".
type exportServer struct {
	cfg             *config.Config
	data, dir, file string
}

func newExportServer(t *testing.T) *exportServer {
	t.Helper()
	cfg := testConfig(t)
	tank := filepath.Join(cfg.PoolsRoot, "tank")
	cfg.StateDir = filepath.Join(tank, "nodecontrol")
	e := &exportServer{cfg: cfg, data: filepath.Join(cfg.PoolsRoot, "data")}
	e.dir = filepath.Join(e.data, "textfile")
	e.file = filepath.Join(e.dir, "nodecontrol.prom")
	if err := os.MkdirAll(tank, 0o755); err != nil {
		t.Fatal(err)
	}
	e.mount(t, false)
	return e
}

func (e *exportServer) mount(t *testing.T, data bool) {
	t.Helper()
	table := rootOnlyMountinfo + "91 28 8:17 / " + filepath.Join(e.cfg.PoolsRoot, "tank") + " rw - ext4 /dev/sdb1 rw\n"
	if data {
		table += "92 28 8:33 / " + e.data + " rw - ext4 /dev/sdc1 rw\n"
	}
	testutil.WriteFile(t, e.cfg.MountInfoPath, table)
}

func (e *exportServer) start(t *testing.T) *running {
	t.Helper()
	return start(t, e.cfg, Options{InitialBackoff: 20 * time.Millisecond, MaxBackoff: 50 * time.Millisecond, ExportEvery: 30 * time.Millisecond, plainPools: true})
}

// written lists every file below the pools root except the agent's state.
func (e *exportServer) written(t *testing.T) []string {
	t.Helper()
	var out []string
	_ = filepath.WalkDir(e.cfg.PoolsRoot, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && !strings.HasPrefix(path, e.cfg.StateDir) {
			out = append(out, path)
		}
		return nil
	})
	return out
}

// Off by default: an agent without the setting writes no export anywhere.
func TestNoMetricsExportByDefault(t *testing.T) {
	e := newExportServer(t)
	if err := os.MkdirAll(e.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	e.mount(t, true)
	r := e.start(t)
	waitFor(t, "the node identity", func() bool { rep, err := query(t, e.cfg); return err == nil && rep.NodeID != nil })
	time.Sleep(1500 * time.Millisecond) // the first sample exists after a second
	if err := r.stop(t); err != nil {
		t.Fatal(err)
	}
	if got := e.written(t); len(got) != 0 {
		t.Fatalf("written without the setting: %v", got)
	}
}

func TestMetricsExportFile(t *testing.T) {
	e := newExportServer(t)
	e.cfg.MetricsExportFile = e.file
	if err := os.MkdirAll(e.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// The pool of the export file is not mounted: nothing is written, and
	// the agent runs as usual.
	r := e.start(t)
	waitFor(t, "the node identity", func() bool { rep, err := query(t, e.cfg); return err == nil && rep.NodeID != nil })
	time.Sleep(1500 * time.Millisecond)
	if got := e.written(t); len(got) != 0 {
		t.Fatalf("written to a pool that is not mounted: %v", got)
	}
	// Mounted: the file appears and holds this server's readings.
	e.mount(t, true)
	waitFor(t, "the export file", func() bool { _, err := os.Stat(e.file); return err == nil })
	raw, err := os.ReadFile(e.file)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, want := range []string{"# TYPE mos_nodecontrol_cpu_busy_percent gauge\n", "\nmos_nodecontrol_memory_total_bytes ", `mos_nodecontrol_info{plugin_version="`} {
		if !strings.Contains(text, want) {
			t.Fatalf("the file lacks %q:\n%s", want, text)
		}
	}
	if !strings.HasSuffix(text, "\n") || strings.Contains(text, e.cfg.PoolsRoot) {
		t.Fatalf("unexpected content:\n%s", text)
	}
	// A new inode proves replacement. The next write can already have a
	// temporary file open, so check the full directory with the writer idle.
	first, err := os.Stat(e.file)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "a newer file", func() bool {
		now, err := os.Stat(e.file)
		return err == nil && !os.SameFile(first, now)
	})
	// The folder becomes writable by others: writing stops, the agent goes on.
	if err := os.Chmod(e.dir, 0o777); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	held, err := os.Stat(e.file)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if now, err := os.Stat(e.file); err != nil || !os.SameFile(held, now) {
		t.Fatal("the file was replaced in a folder others can write to")
	}
	if got := e.written(t); len(got) != 1 || got[0] != e.file {
		t.Fatalf("files on the pools while export is suspended: %v", got)
	}
	if rep, err := query(t, e.cfg); err != nil || rep.NodeID == nil {
		t.Fatal("the agent stopped answering:", err)
	}
	// Repaired: writing resumes without a restart.
	if err := os.Chmod(e.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "writing to resume", func() bool {
		now, err := os.Stat(e.file)
		return err == nil && !os.SameFile(held, now)
	})
	if err := r.stop(t); err != nil {
		t.Fatal(err)
	}
	if got := e.written(t); len(got) != 1 || got[0] != e.file {
		t.Fatalf("after stop: %v", got)
	}
}
