package mos

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// poolWithMount makes a directory and a mount table that names it as a
// mounted pool, using the real mount ID of the test's filesystem.
func poolWithMount(t *testing.T) (mountinfo, pool string) {
	t.Helper()
	dir := testutil.TempDir(t)
	pool = filepath.Join(dir, "tank")
	if err := os.Mkdir(pool, 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(pool)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	info, err := os.ReadFile(fmt.Sprintf("/proc/self/fdinfo/%d", f.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	var id string
	for _, line := range strings.Split(string(info), "\n") {
		if strings.HasPrefix(line, "mnt_id:") {
			id = strings.Fields(line)[1]
		}
	}
	mountinfo = filepath.Join(dir, "mountinfo")
	if err := os.WriteFile(mountinfo, []byte(fmt.Sprintf("%s 1 1:1 / %s rw - ext4 pool rw\n", id, pool)), 0o600); err != nil {
		t.Fatal(err)
	}
	return mountinfo, pool
}

// OL-062: a pool that holds this server's state keeps its plugin folder.
// Once kept, a renamed-away folder is reported, never recreated.
func TestKeptPrivateFolderIsNotRecreated(t *testing.T) {
	mountinfo, pool := poolWithMount(t)

	// Before the pool is kept, the folder is created as before.
	d, err := OpenPoolDir(mountinfo, pool, "logs")
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	d.Close()
	if err := CheckPrivateFolder(pool); err != nil {
		t.Fatalf("not kept yet, but CheckPrivateFolder said %v", err)
	}

	KeepPrivateFolder(pool + "/")
	if err := CheckPrivateFolder(pool); err != nil {
		t.Fatalf("folder present, but CheckPrivateFolder said %v", err)
	}
	d, err = OpenPoolDir(mountinfo, pool, "tasks")
	if err != nil {
		t.Fatalf("kept pool with its folder: %v", err)
	}
	d.Close()

	// The folder is renamed away: every child refuses, nothing is created.
	if err := os.Rename(filepath.Join(pool, ".mos-nodecontrol"), filepath.Join(pool, "renamed")); err != nil {
		t.Fatal(err)
	}
	for _, child := range []string{"tasks", "logs", "transfers", "identity"} {
		if _, err := OpenPoolDir(mountinfo, pool, child); !errors.Is(err, ErrPrivateFolderMissing) {
			t.Fatalf("%s: got %v, want ErrPrivateFolderMissing", child, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(pool, ".mos-nodecontrol")); !os.IsNotExist(err) {
		t.Fatalf("a fresh .mos-nodecontrol was created on a kept pool (%v)", err)
	}
	if err := CheckPrivateFolder(pool); !errors.Is(err, ErrPrivateFolderMissing) {
		t.Fatalf("CheckPrivateFolder: got %v", err)
	}
	if !strings.Contains(ErrPrivateFolderMissing.Error(), "Put it back") {
		t.Fatalf("message does not say what to do: %q", ErrPrivateFolderMissing)
	}

	// A plain file or a link in its place is refused the same way.
	if err := os.Symlink("renamed", filepath.Join(pool, ".mos-nodecontrol")); err != nil {
		t.Fatal(err)
	}
	if err := CheckPrivateFolder(pool); !errors.Is(err, ErrPrivateFolderMissing) {
		t.Fatalf("link in place of the folder: got %v", err)
	}
	if _, err := OpenPoolDir(mountinfo, pool, "logs"); err == nil {
		t.Fatal("followed a link in place of the plugin's folder")
	}

	// Putting the folder back is all it takes.
	os.Remove(filepath.Join(pool, ".mos-nodecontrol"))
	if err := os.Rename(filepath.Join(pool, "renamed"), filepath.Join(pool, ".mos-nodecontrol")); err != nil {
		t.Fatal(err)
	}
	d, err = OpenPoolDir(mountinfo, pool, "logs")
	if err != nil {
		t.Fatalf("after putting the folder back: %v", err)
	}
	d.Close()
}

// Keeping one pool does not affect another pool on the same server.
func TestKeptPrivateFolderIsPerPool(t *testing.T) {
	_, kept := poolWithMount(t)
	mountinfo, other := poolWithMount(t)
	KeepPrivateFolder(kept)
	KeepPrivateFolder("")
	d, err := OpenPoolDir(mountinfo, other, "logs")
	if err != nil {
		t.Fatalf("other pool: %v", err)
	}
	d.Close()
	if err := CheckPrivateFolder(""); err != nil {
		t.Fatalf("empty pool name: %v", err)
	}
}
