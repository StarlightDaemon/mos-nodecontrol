package logging

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

func TestRotationKeepsOnePreviousGeneration(t *testing.T) {
	path := filepath.Join(testutil.TempDir(t), "logs", "a.log")
	f, err := Open(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	line := strings.Repeat("x", 40) + "\n"
	for i := 0; i < 10; i++ {
		if _, err := f.Write([]byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	cur, _ := os.Stat(path)
	prev, err := os.Stat(path + ".1")
	if err != nil {
		t.Fatalf("no rotated file: %v", err)
	}
	if cur.Size() > 100 || prev.Size() > 100 {
		t.Fatalf("sizes %d and %d exceed the cap", cur.Size(), prev.Size())
	}
	if _, err := os.Stat(path + ".2"); err == nil {
		t.Fatal("more than one previous generation kept")
	}
}

func TestReopenAfterExternalRename(t *testing.T) {
	path := filepath.Join(testutil.TempDir(t), "a.log")
	f, err := Open(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	f.Write([]byte("before\n"))

	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err := f.Reopen(); err != nil {
		t.Fatal(err)
	}
	f.Write([]byte("after\n"))

	got, _ := os.ReadFile(path)
	if string(got) != "after\n" {
		t.Fatalf("new file has %q", got)
	}
	old, _ := os.ReadFile(path + ".old")
	if string(old) != "before\n" {
		t.Fatalf("old file has %q", old)
	}
}

func TestWriteAfterCloseFails(t *testing.T) {
	f, err := Open(filepath.Join(testutil.TempDir(t), "a.log"), 0)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if _, err := f.Write([]byte("x")); err == nil {
		t.Fatal("write after close succeeded")
	}
}

func TestChoosePath(t *testing.T) {
	dir := testutil.TempDir(t)
	cfg := config.Defaults()
	cfg.FallbackLogDir = filepath.Join(dir, "varlog")
	cfg.PoolsRoot = "/mnt"
	cfg.MountInfoPath = filepath.Join(dir, "mountinfo")
	testutil.WriteFile(t, cfg.MountInfoPath, "28 1 0:25 / / rw - rootfs rootfs rw\n")
	fallback := filepath.Join(cfg.FallbackLogDir, config.LogFileName)

	// No pool configured: fallback with a warning.
	if p, w := ChoosePath(cfg); p != fallback || w == "" {
		t.Fatalf("no pool: %q %q", p, w)
	}

	// Pool configured but not mounted: fallback with a warning.
	cfg.LogPool = "tank"
	if p, w := ChoosePath(cfg); p != fallback || !strings.Contains(w, "not mounted") {
		t.Fatalf("not mounted: %q %q", p, w)
	}

	// Unreadable mountinfo: fallback, never a guess.
	cfg.MountInfoPath = filepath.Join(dir, "missing")
	if p, w := ChoosePath(cfg); p != fallback || w == "" {
		t.Fatalf("unreadable: %q %q", p, w)
	}

	// Pool mounted: logs go to the pool, no warning.
	cfg.MountInfoPath = filepath.Join(dir, "mountinfo")
	testutil.WriteFile(t, cfg.MountInfoPath, "91 28 8:17 / /mnt/tank rw - ext4 /dev/sdb1 rw\n")
	want := filepath.Join("/mnt/tank", config.PoolLogSubdir, config.LogFileName)
	if p, w := ChoosePath(cfg); p != want || w != "" {
		t.Fatalf("mounted: %q %q", p, w)
	}
}

func TestLatePoolReplacesFallback(t *testing.T) {
	dir := testutil.TempDir(t)
	cfg := config.Defaults()
	cfg.FallbackLogDir = filepath.Join(dir, "ram")
	cfg.LogPool = "tank"
	cfg.PoolsRoot = dir
	cfg.MountInfoPath = filepath.Join(dir, "mountinfo")
	pool := cfg.PoolMountPath()
	if err := os.Mkdir(pool, 0700); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, cfg.MountInfoPath, "")
	dest := NewDestination(cfg, 0)
	defer dest.Close()
	if _, w := dest.Select(false); w == "" {
		t.Fatal("missing warning for fallback")
	}
	if _, err := os.Stat(filepath.Join(pool, ".mos-nodecontrol")); !os.IsNotExist(err) {
		t.Fatal("unmounted pool received data")
	}
	f, err := os.Open(pool)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fdinfo, err := os.ReadFile(fmt.Sprintf("/proc/self/fdinfo/%d", f.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(fdinfo), "\n") {
		if strings.HasPrefix(line, "mnt_id:") {
			testutil.WriteFile(t, cfg.MountInfoPath, strings.Fields(line)[1]+" 1 1:1 / "+pool+" rw - ext4 pool rw\n")
			break
		}
	}
	path, w := dest.Select(false)
	if w != "" || path != filepath.Join(pool, config.PoolLogSubdir, config.LogFileName) {
		t.Fatalf("pool selection %q %q", path, w)
	}
	if _, err := dest.Write([]byte("pool log\n")); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil || string(b) != "pool log\n" {
		t.Fatalf("actual pool log %q %v", b, err)
	}
}

func TestRotationRetriesAfterRenameFailure(t *testing.T) {
	path := filepath.Join(testutil.TempDir(t), "a.log")
	f, err := Open(path, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write([]byte("old")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path+".1", 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("bad")); err == nil {
		t.Fatal("rotation failure went unreported")
	}
	if err := os.Remove(path + ".1"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("new")); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{path: "new", path + ".1": "old"} {
		if got, err := os.ReadFile(name); err != nil || string(got) != want {
			t.Fatalf("%s: got %q, %v; want %q", name, got, err, want)
		}
	}
}

func TestReopenFailureKeepsCurrentLog(t *testing.T) {
	path := filepath.Join(testutil.TempDir(t), "a.log")
	f, err := Open(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := f.Reopen(); err == nil {
		t.Fatal("expected a reopen error")
	}
	if _, err := f.Write([]byte("still logging")); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path + ".old"); err != nil || string(got) != "still logging" {
		t.Fatalf("old log: got %q, %v", got, err)
	}
}
