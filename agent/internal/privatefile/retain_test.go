package privatefile

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"golang.org/x/sys/unix"
)

func TestRetainComposeFiles(t *testing.T) {
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	state := testutil.TempDir(t)
	check(os.Chmod(state, 0700))
	dir, err := Templates(state)
	check(err)
	defer dir.Close()
	want := []byte("same content")
	base := filepath.Join(state, "templates")
	for _, name := range []string{"", "..", ".", "/absolute", "../escape", "bad/sub"} {
		if err := Retain(dir, name, want); !errors.Is(err, ErrUnsafe) {
			t.Fatal("invalid name", name, err)
		}
	}
	check(Retain(dir, "permit", want))
	check(os.Chmod(filepath.Join(base, "permit"), 0400))
	check(Retain(dir, "permit", want))
	if !errors.Is(Retain(dir, "permit", []byte("other marker")), ErrDifferent) {
		t.Fatal("changed read-only permit accepted")
	}
	check(os.WriteFile(filepath.Join(base, "public"), want, 0644))
	check(os.Chmod(filepath.Join(base, "public"), 0644))
	check(os.WriteFile(filepath.Join(state, "other"), want, 0600))
	check(os.Symlink(filepath.Join(state, "other"), filepath.Join(base, "alias")))
	check(os.Link(filepath.Join(state, "other"), filepath.Join(base, "second")))
	check(os.Mkdir(filepath.Join(base, "folder"), 0700))
	check(unix.Mkfifo(filepath.Join(base, "pipe"), 0600))
	for _, name := range []string{"alias", "second", "public", "folder", "pipe"} {
		if err := Retain(dir, name, want); !errors.Is(err, ErrUnsafe) || strings.Contains(err.Error(), state) {
			t.Fatal("invalid file", name, err)
		}
	}
	check(os.Rename(base, filepath.Join(state, "before")))
	check(os.Symlink(state, base))
	if f, err := Templates(state); err == nil {
		f.Close()
		t.Fatal("followed replaced parent")
	}
	check(Retain(dir, "pinned", want))
	if _, err := os.Stat(filepath.Join(state, "pinned")); !os.IsNotExist(err) {
		t.Fatal("followed link")
	}
	data, err := os.ReadFile(filepath.Join(state, "before", "pinned"))
	check(err)
	if string(data) != string(want) {
		t.Fatal("lost contents")
	}
	check(os.Chmod(filepath.Join(state, "before"), 0755))
	if !errors.Is(Retain(dir, "pinned", want), ErrUnsafe) {
		t.Fatal("lost parent privacy")
	}
}
