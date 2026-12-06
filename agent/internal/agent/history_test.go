package agent

import (
	"io/fs"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/health"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/metrics"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// poolConfig puts the state folder on a pool that the mount table lists as
// mounted, the way a real server has it.
func poolConfig(t *testing.T) *config.Config {
	t.Helper()
	cfg := testConfig(t)
	pool := filepath.Join(cfg.PoolsRoot, "tank")
	cfg.StateDir = filepath.Join(pool, "nodecontrol")
	testutil.WriteFile(t, cfg.MountInfoPath, rootOnlyMountinfo+"91 28 8:17 / "+pool+" rw - ext4 /dev/sdb1 rw\n")
	return cfg
}

func historyOptions() Options {
	return Options{HistoryEvery: 50 * time.Millisecond, ExportEvery: 50 * time.Millisecond, InitialBackoff: 20 * time.Millisecond, MaxBackoff: 50 * time.Millisecond}
}

// historyFiles lists every saved history file and temporary file below root.
func historyFiles(t *testing.T, root string) []string {
	t.Helper()
	var found []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if n := d.Name(); n == metrics.HistoryFile || strings.HasPrefix(n, ".metrics-history-") {
			rel, _ := filepath.Rel(root, path)
			found = append(found, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// loadable reports whether the file is a history file a sampler accepts.
func loadable(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	_, err = metrics.New(metrics.Options{}).Restore(data)
	return err == nil
}

// stays fails the test if cond becomes true within the time: the way to
// show that something never happens, kept short.
func stays(t *testing.T, what string, within time.Duration, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(within); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if cond() {
			t.Fatalf("%s", what)
		}
	}
}

func inode(t *testing.T, path string) uint64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Sys().(*syscall.Stat_t).Ino
}

func TestHistoryIsSavedOnTheStatePoolAndSurvivesARestart(t *testing.T) {
	cfg := poolConfig(t)
	file := filepath.Join(cfg.StateDir, metrics.HistoryFile)
	r := start(t, cfg, historyOptions())
	waitHealthy(t, cfg)
	waitFor(t, "the history file", func() bool { return loadable(file) })
	if err := r.stop(t); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(file)
	if err != nil || info.Size() < 16+8+12+4 || info.Mode().Perm() != 0o600 || !loadable(file) {
		t.Fatalf("after stop: %v %v", info, err)
	}
	if got := historyFiles(t, filepath.Dir(cfg.PoolsRoot)); len(got) != 1 {
		t.Fatalf("history files after stop: %v", got)
	}

	// A second run reads the file and writes a new one in its place.
	first := inode(t, file)
	r2 := start(t, cfg, historyOptions())
	waitHealthy(t, cfg)
	waitFor(t, "the file to be written again", func() bool { return inode(t, file) != first && loadable(file) })
	if err := r2.stop(t); err != nil {
		t.Fatal(err)
	}
	if got := historyFiles(t, filepath.Dir(cfg.PoolsRoot)); len(got) != 1 || got[0] != filepath.Join("mnt", "tank", "nodecontrol", metrics.HistoryFile) {
		t.Fatalf("history files after the second run (no temporary file may stay): %v", got)
	}
}

func TestNoHistoryFileWhenTheStateFolderIsNotOnAPool(t *testing.T) {
	cfg := testConfig(t) // state folder next to, not under, the pools root
	r := start(t, cfg, historyOptions())
	waitHealthy(t, cfg)
	root := filepath.Dir(cfg.PoolsRoot)
	stays(t, "a history file was written", 500*time.Millisecond, func() bool { return len(historyFiles(t, root)) > 0 })
	if err := r.stop(t); err != nil {
		t.Fatal(err)
	}
	if got := historyFiles(t, root); len(got) != 0 {
		t.Fatalf("after stop: %v", got)
	}
}

func TestNoHistoryFileWhileThePoolIsNotMounted(t *testing.T) {
	cfg := poolConfig(t)
	pool := filepath.Join(cfg.PoolsRoot, "tank")
	testutil.WriteFile(t, cfg.MountInfoPath, rootOnlyMountinfo) // not mounted
	root := filepath.Dir(cfg.PoolsRoot)

	r := start(t, cfg, historyOptions())
	waitFor(t, "degraded while the pool is missing", func() bool {
		rep, err := query(t, cfg)
		return err == nil && rep.Status == health.StatusDegraded && rep.Identity.State == "error"
	})
	stays(t, "something was written before the pool was mounted", 500*time.Millisecond, func() bool {
		_, err := os.Stat(cfg.PoolsRoot)
		return err == nil || len(historyFiles(t, root)) > 0
	})

	// The pool appears: identity first, then the history.
	testutil.WriteFile(t, cfg.MountInfoPath, rootOnlyMountinfo+"91 28 8:17 / "+pool+" rw - ext4 /dev/sdb1 rw\n")
	waitHealthy(t, cfg)
	waitFor(t, "the history file after the pool appeared", func() bool { return loadable(filepath.Join(cfg.StateDir, metrics.HistoryFile)) })
	_ = r.stop(t)
}

func TestNoHistoryFileWhenSavingIsOff(t *testing.T) {
	cfg := poolConfig(t)
	cfg.SaveHistory = false
	r := start(t, cfg, historyOptions())
	waitHealthy(t, cfg)
	if _, err := os.Stat(filepath.Join(cfg.StateDir, "identity.json")); err != nil {
		t.Fatalf("the state folder is not in use: %v", err)
	}
	stays(t, "a history file was written", 500*time.Millisecond, func() bool { return len(historyFiles(t, filepath.Dir(cfg.PoolsRoot))) > 0 })
	if err := r.stop(t); err != nil {
		t.Fatal(err)
	}
	if got := historyFiles(t, filepath.Dir(cfg.PoolsRoot)); len(got) != 0 {
		t.Fatalf("after stop: %v", got)
	}
}

func TestDamagedHistoryFileIsReplaced(t *testing.T) {
	cfg := poolConfig(t)
	if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(cfg.StateDir, metrics.HistoryFile)
	junk := make([]byte, 700)
	rand.New(rand.NewSource(7)).Read(junk)
	if err := os.WriteFile(file, junk, 0o600); err != nil {
		t.Fatal(err)
	}
	r := start(t, cfg, historyOptions())
	rep := waitHealthy(t, cfg)
	if rep.NodeID == nil {
		t.Fatal("the agent did not start normally")
	}
	waitFor(t, "a good history file in place of the damaged one", func() bool { return loadable(file) })
	if err := r.stop(t); err != nil {
		t.Fatal(err)
	}
	if got := historyFiles(t, filepath.Dir(cfg.PoolsRoot)); len(got) != 1 || !loadable(file) {
		t.Fatalf("after stop: %v", got)
	}
}
