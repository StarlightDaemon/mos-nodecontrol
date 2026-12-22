package privatefile

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

func TestTransferFileIdentityAndLocks(t *testing.T) {
	dir := testutil.RunDir(t)
	root, err := Pin(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	reject := func(name string, incoming bool) {
		t.Helper()
		if f, err := OpenTransfer(root, name, incoming); f != nil || !errors.Is(err, ErrUnsafe) {
			t.Fatal("opened an unsafe transfer file")
		}
	}
	const name = "temporary"
	path := filepath.Join(dir, name)
	reject(name, false)
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal("outgoing opened a missing file for creation")
	}
	for _, name := range []string{"../new", "a/b", ".", "/file"} {
		reject(name, true)
	}
	if err := syscall.Mkfifo(path+".fifo", 0600); err != nil {
		t.Fatal(err)
	}
	for _, incoming := range []bool{false, true} {
		reject(name+".fifo", incoming)
	}
	f, err := OpenTransfer(root, name, true)
	if err != nil {
		t.Fatal(err)
	}
	st, err := CheckTransfer(root, name, f)
	if err != nil || st.Mode().Perm() != 0600 || st.Size() != 0 {
		t.Fatal("new file is not private")
	}
	if _, err := f.Write([]byte("partial")); err != nil {
		t.Fatal(err)
	}
	if err := root.Chmod(0750); err != nil {
		t.Fatal(err)
	}
	reject(name+".new", true)
	if _, err := CheckTransfer(root, name, f); !errors.Is(err, ErrUnsafe) {
		t.Fatal("accepted a transfer after the directory became shared")
	}
	if err := root.Chmod(0700); err != nil {
		t.Fatal(err)
	}
	reject(name, true)
	reject(name, false)
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		read, err := OpenTransfer(root, name, false)
		if err != nil {
			t.Fatal(err)
		}
		defer read.Close()
		if _, err := read.Write([]byte("other")); err == nil {
			t.Fatal("export was writable")
		}
		st, err := CheckTransfer(root, name, read)
		if err != nil || st.Size() != 7 {
			t.Fatal("lost the saved prefix")
		}
	}
	reject(name, true)
	held, err := OpenTransfer(root, name, false)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := CheckTransfer(root, name, held); !errors.Is(err, ErrUnsafe) {
		t.Fatal("accepted a different file with identical bytes")
	}
}
