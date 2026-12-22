package privatefile

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

func TestDirectoryAndObjectTrustAreIndependent(t *testing.T) {
	dir := testutil.TempDir(t)
	for _, tc := range []struct {
		mode        os.FileMode
		private, ok bool
	}{
		{0700, true, true}, {0750, true, false}, {0755, false, true}, {0770, false, false}, {0707, false, false},
	} {
		if err := os.Chmod(dir, tc.mode); err != nil {
			t.Fatal(err)
		}
		f, err := Pin(dir, tc.private)
		if f != nil {
			f.Close()
		}
		if (err == nil) != tc.ok {
			t.Fatalf("directory mode %04o, private %t", tc.mode, tc.private)
		}
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	root, err := Pin(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, name := range []string{"", ".", "..", "/file", "../other", "a/b"} {
		if _, err := Inspect(root, name, true); !errors.Is(err, ErrUnsafe) {
			t.Fatal("invalid child name")
		}
	}
	path := filepath.Join(dir, "history")
	if err = os.WriteFile(path, []byte("kept"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []os.FileMode{0400, 0620, 0602, 0700, 0777} {
		if err = os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		if _, err = Inspect(root, "history", true); !errors.Is(err, ErrUnsafe) {
			t.Fatalf("accepted %04o", mode)
		}
		if s, e := os.Stat(path); e != nil || s.Mode().Perm() != mode {
			t.Fatal("changed rejected file")
		}
	}
	if err = os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err = Inspect(root, "history", false); !errors.Is(err, ErrUnsafe) {
		t.Fatal("broad access accepted after upgrade")
	}
	old, err := Inspect(root, "history", true)
	if err != nil || old.Mode().Perm() != 0600 {
		t.Fatal("upgrade failed", err)
	}
	if err = os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	if f, err := Append(root, "history", old); f != nil || !errors.Is(err, ErrUnsafe) {
		t.Fatal("substitution accepted")
	}
	if f, err := Append(root, "history", nil); f != nil || !errors.Is(err, ErrUnsafe) {
		t.Fatal("created over existing file")
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != "untouched" {
		t.Fatal("file changed")
	}
}
