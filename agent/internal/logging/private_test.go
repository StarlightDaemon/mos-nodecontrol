package logging

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/privatefile"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"golang.org/x/sys/unix"
)

func logMode(t *testing.T, path string, mode os.FileMode, want string) {
	t.Helper()
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != mode {
		t.Fatal("wrong log mode", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != want {
		t.Fatal("log contents changed", err)
	}
}

func TestLogPrivacyOnUpgradeRotateAndReopen(t *testing.T) {
	dir := testutil.TempDir(t)
	path := filepath.Join(dir, "operation.log")
	for file, value := range map[string]string{path: "old", path + ".1": "older"} {
		if err := os.WriteFile(file, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(file, 0640); err != nil {
			t.Fatal(err)
		}
	}
	f, err := Open(path, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	logMode(t, path, 0600, "old")
	logMode(t, path+".1", 0600, "older")
	if _, err = f.Write([]byte("new")); err != nil {
		t.Fatal(err)
	}
	logMode(t, path, 0600, "new")
	logMode(t, path+".1", 0600, "old")
	if err = os.Rename(path, path+".external"); err != nil {
		t.Fatal(err)
	}
	if err = f.Reopen(); err != nil {
		t.Fatal(err)
	}
	if _, err = f.Write([]byte("now")); err != nil {
		t.Fatal(err)
	}
	logMode(t, path, 0600, "now")
	logMode(t, path+".external", 0600, "new")
}

func TestRejectUnsafeLogAndPreviousGeneration(t *testing.T) {
	for _, name := range []string{"current", "previous"} {
		for _, kind := range []string{"link", "hard", "pipe", "writable", "directory"} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				dir := testutil.TempDir(t)
				path := filepath.Join(dir, "operation.log")
				file := path
				if name == "previous" {
					file += ".1"
				}
				other := filepath.Join(dir, "other")
				if err := os.WriteFile(other, []byte("untouched"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(other, 0644); err != nil {
					t.Fatal(err)
				}
				var err error
				switch kind {
				case "link":
					err = os.Symlink(other, file)
				case "hard":
					err = os.Link(other, file)
				case "pipe":
					err = unix.Mkfifo(file, 0600)
				case "writable":
					if err = os.WriteFile(file, []byte("foreign"), 0600); err == nil {
						err = os.Chmod(file, 0666)
					}
				case "directory":
					err = os.Mkdir(file, 0700)
				}
				if err != nil {
					t.Fatal(err)
				}
				if f, err := Open(path, 2); f != nil || !errors.Is(err, privatefile.ErrUnsafe) {
					t.Fatal("unsafe log admitted", err)
				}
				logMode(t, other, 0644, "untouched")
			})
		}
	}
}

func TestRotationRefusesSubstitutedFiles(t *testing.T) {
	for _, which := range []string{"current", "previous"} {
		t.Run(which, func(t *testing.T) {
			dir := testutil.TempDir(t)
			path := filepath.Join(dir, "operation.log")
			f, err := Open(path, 5)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if _, err = f.Write([]byte("saved")); err != nil {
				t.Fatal(err)
			}
			foreign := filepath.Join(dir, "other")
			if err = os.WriteFile(foreign, []byte("outside"), 0600); err != nil {
				t.Fatal(err)
			}
			if which == "current" {
				if err = os.Rename(path, path+".moved"); err != nil {
					t.Fatal(err)
				}
				if err = os.WriteFile(path, []byte("elsewhere"), 0600); err != nil {
					t.Fatal(err)
				}
			} else if err = os.Symlink(foreign, path+".1"); err != nil {
				t.Fatal(err)
			}
			if _, err = f.Write([]byte("next")); !errors.Is(err, privatefile.ErrUnsafe) {
				t.Fatal("unsafe rotation", err)
			}
			logMode(t, foreign, 0600, "outside")
			if which == "current" {
				logMode(t, path+".moved", 0600, "saved")
				logMode(t, path, 0600, "elsewhere")
			} else {
				logMode(t, path, 0600, "saved")
				if _, err = os.Readlink(path + ".1"); err != nil {
					t.Fatal("replaced previous symlink")
				}
			}
		})
	}
}
