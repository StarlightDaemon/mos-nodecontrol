package mos

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/google/uuid"
)

func TestInspectDirectoryUsesPinnedRoot(t *testing.T) {
	info, pool := poolWithMount(t)
	base := filepath.Join(pool, "local", "containers")
	if err := os.MkdirAll(base, 0700); err != nil {
		t.Fatal(err)
	}
	result, err := InspectDirectory(info, pool, base)
	if err != nil || result.Relative != "local/containers" || result.Device != "1:1" || result.Inode == 0 || result.Mount == "" {
		t.Fatal("failed to identify directory", err)
	}
	record, err := os.ReadFile(info)
	if err != nil {
		t.Fatal(err)
	}
	for _, alt := range []string{
		strings.Replace(string(record), " rw ", " ro ", 1), strings.Replace(string(record), "pool rw", "pool ro", 1),
		strings.Replace(string(record), " ext4 ", " btrfs ", 1), strings.Replace(string(record), " / ", " /sub ", 1),
		"99 1 1:1 / " + pool + " rw - ext4 pool rw\n", "",
	} {
		testutil.WriteFile(t, info, alt)
		if _, err := InspectDirectory(info, pool, base); !errors.Is(err, ErrDirectoryPlacement) {
			t.Fatal("unsafe mount approved", alt)
		}
	}
	testutil.WriteFile(t, info, string(record))
	outside, private := testutil.TempDir(t), filepath.Join(pool, ".mos-nodecontrol")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	shortcut := filepath.Join(pool, "elsewhere")
	if err := os.Symlink(outside, shortcut); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{outside, shortcut, private, pool, filepath.Join(pool, "missing"), "relative"} {
		if _, err := InspectDirectory(info, pool, path); !errors.Is(err, ErrDirectoryPlacement) {
			t.Fatal("unsafe path accepted")
		}
	}
}

func TestBindMountTranslationAndNestedDevice(t *testing.T) {
	pool, ok := directoryRecord("12 3 1:2 / /mnt/data rw,noatime - ext4 local rw")
	if !ok {
		t.Fatal("bad fixture")
	}
	for _, test := range []struct{ mount, path, want string }{
		{"13 3 1:2 /app/containers /var/lib/lxc rw - ext4 local rw", "/var/lib/lxc", "app/containers"},
		{"13 3 1:2 /app /var/lib rw - ext4 local rw", "/var/lib/lxc", "app/lxc"},
		{"13 3 1:2 /app /var/lib rw - ext4 local rw", "/var/library/lxc", ""},
		{"13 3 1:2 /.mos-nodecontrol /var/lib rw - ext4 local rw", "/var/lib/lxc", ""},
		{"13 3 1:3 /app /var/lib rw - ext4 local rw", "/var/lib/lxc", ""},
	} {
		m, ok := directoryRecord(test.mount)
		if !ok || m.relativeTo(pool, test.path) != test.want {
			t.Error("bind root", test.path, test.mount)
		}
	}
}

func TestBlockIdentityRefusesAmbiguousAliases(t *testing.T) {
	dir := testutil.TempDir(t)
	ids := map[string]string{}
	lookup := func(p string) (string, bool) { v, ok := ids[filepath.Base(p)]; return v, ok }
	add := func(key, dev string) { ids[key] = dev; testutil.WriteFile(t, filepath.Join(dir, key), "") }
	add("not-a-uuid", "1:2")
	add(uuid.Nil.String(), "1:2")
	add(uuid.NewString(), "1:3")
	if blockUUID(dir, "1:2", lookup) != "" {
		t.Fatal("accepted unverified alias")
	}
	a := uuid.NewString()
	add(a, "1:2")
	if blockUUID(dir, "1:2", lookup) != a {
		t.Fatal("did not identify unique device")
	}
	add(uuid.NewString(), "1:2")
	if blockUUID(dir, "1:2", lookup) != "" {
		t.Fatal("ambiguous device")
	}
}
