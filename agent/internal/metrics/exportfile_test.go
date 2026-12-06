package metrics

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// pool makes a folder that stands for a mounted pool, with a folder for the
// export in it, both writable only by this user.
func pool(t *testing.T) (root, dir string) {
	t.Helper()
	root = filepath.Join(testutil.TempDir(t), "tank")
	dir = filepath.Join(root, "monitoring", "textfile")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return root, dir
}

func TestExportFileIsWrittenThroughATemporaryFile(t *testing.T) {
	root, dir := pool(t)
	target := ExportTarget{PoolRoot: root, Path: filepath.Join(dir, "nodecontrol.prom"), AnyDevice: true}
	for _, content := range []string{"first\n", "second, longer\n", "3\n"} {
		if err := WriteExport(target, []byte(content)); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(target.Path)
		if err != nil || string(got) != content {
			t.Fatalf("file holds %q, want %q (%v)", got, content, err)
		}
	}
	info, _ := os.Stat(target.Path)
	if info.Mode().Perm() != 0o644 {
		t.Fatalf("mode %v: the reading tool is usually not root", info.Mode().Perm())
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("something was left beside the file: %v", entries)
	}
	// A temporary file left by a killed run does not block the next write.
	temp := filepath.Join(dir, ".nodecontrol.prom."+strconv.Itoa(os.Getpid())+".tmp")
	if err := os.WriteFile(temp, []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteExport(target, []byte("after\n")); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("the leftover stayed: %v", entries)
	}
	// Directly in the pool's top folder works too.
	top := ExportTarget{PoolRoot: root, Path: filepath.Join(root, "top.prom"), AnyDevice: true}
	if err := os.Chmod(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := WriteExport(top, []byte("x\n")); err != nil {
		t.Fatal(err)
	}
}

// Nothing may lead the write out of the checked folder on the pool.
func TestExportFileCannotBeLedElsewhere(t *testing.T) {
	root, dir := pool(t)
	outside := testutil.TempDir(t)
	victim := filepath.Join(outside, "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	untouched := func(what string) {
		t.Helper()
		if got, _ := os.ReadFile(victim); string(got) != "keep" {
			t.Fatalf("%s: a file outside the pool was written", what)
		}
		entries, _ := os.ReadDir(outside)
		if len(entries) != 1 {
			t.Fatalf("%s: something was created outside the pool: %v", what, entries)
		}
	}
	data := []byte("metrics\n")
	refused := func(what string, target ExportTarget, part string) {
		t.Helper()
		target.AnyDevice = true
		err := WriteExport(target, data)
		if err == nil || !strings.Contains(err.Error(), part) {
			t.Fatalf("%s: %v, want a refusal that mentions %q", what, err, part)
		}
		untouched(what)
	}

	// The file name is a link to a file elsewhere: the link is replaced, the
	// file it pointed to is not written.
	link := filepath.Join(dir, "link.prom")
	if err := os.Symlink(victim, link); err != nil {
		t.Fatal(err)
	}
	if err := WriteExport(ExportTarget{PoolRoot: root, Path: link, AnyDevice: true}, data); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Lstat(link); !info.Mode().IsRegular() {
		t.Fatal("the link was not replaced by the file")
	}
	untouched("a link as the file")

	// A folder on the way is a link out of the pool.
	if err := os.Symlink(outside, filepath.Join(root, "sideways")); err != nil {
		t.Fatal(err)
	}
	refused("a linked folder", ExportTarget{PoolRoot: root, Path: filepath.Join(root, "sideways", "n.prom")}, "is a link")
	// So is the last folder, or the pool itself.
	if err := os.Symlink(outside, filepath.Join(root, "monitoring", "out")); err != nil {
		t.Fatal(err)
	}
	refused("a linked last folder", ExportTarget{PoolRoot: root, Path: filepath.Join(root, "monitoring", "out", "n.prom")}, "is a link")
	poolLink := filepath.Join(filepath.Dir(root), "linked-pool")
	if err := os.Symlink(outside, poolLink); err != nil {
		t.Fatal(err)
	}
	refused("a linked pool", ExportTarget{PoolRoot: poolLink, Path: filepath.Join(poolLink, "n.prom")}, "cannot be opened")

	// The folder does not exist: it is not created.
	refused("a missing folder", ExportTarget{PoolRoot: root, Path: filepath.Join(root, "new", "n.prom")}, "does not exist")
	if _, err := os.Stat(filepath.Join(root, "new")); !os.IsNotExist(err) {
		t.Fatal("the folder was created")
	}
	// The folder is writable by others.
	open := filepath.Join(root, "shared")
	if err := os.Mkdir(open, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []os.FileMode{0o775, 0o757, 0o777} {
		if err := os.Chmod(open, mode); err != nil {
			t.Fatal(err)
		}
		refused("a shared folder", ExportTarget{PoolRoot: root, Path: filepath.Join(open, "n.prom")}, "writable only by root")
	}
	if entries, _ := os.ReadDir(open); len(entries) != 0 {
		t.Fatalf("something was written to the shared folder: %v", entries)
	}
	// A path that is not under the pool, or is the pool itself.
	refused("another place", ExportTarget{PoolRoot: root, Path: filepath.Join(outside, "n.prom")}, "not on the pool")
	refused("the pool itself", ExportTarget{PoolRoot: root, Path: root}, "not on the pool")
	// The name is taken by a folder.
	if err := os.Mkdir(filepath.Join(dir, "taken.prom"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := WriteExport(ExportTarget{PoolRoot: root, Path: filepath.Join(dir, "taken.prom"), AnyDevice: true}, data); err == nil {
		t.Fatal("a folder was replaced")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 2 {
		t.Fatalf("a temporary file was left after a refusal: %v", entries)
	}
}

// Without the test switch, a pool that is a plain folder (the mount point
// with nothing mounted on it) is refused: the file would land on the system
// disk or in memory.
func TestExportFileNeedsAMountedPool(t *testing.T) {
	root, dir := pool(t)
	err := WriteExport(ExportTarget{PoolRoot: root, Path: filepath.Join(dir, "n.prom")}, []byte("x\n"))
	if err == nil || !strings.Contains(err.Error(), "not mounted") {
		t.Fatalf("an unmounted pool was written to: %v", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("written anyway: %v", entries)
	}
	// A real mount point passes that check: /proc is one on every Linux.
	// Nothing can be created there, so the write fails later, for another
	// reason.
	err = WriteExport(ExportTarget{PoolRoot: "/proc", Path: "/proc/n.prom"}, []byte("x\n"))
	if err == nil || strings.Contains(err.Error(), "not mounted") {
		t.Fatalf("/proc: %v", err)
	}
}
