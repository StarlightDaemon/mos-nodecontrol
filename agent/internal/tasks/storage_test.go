package tasks

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/privatefile"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

func storeDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(testutil.TempDir(t), "tasks")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func expectPrivateDatabase(t *testing.T, dir string) {
	t.Helper()
	for _, suffix := range []string{"", "-wal", "-shm"} {
		st, err := os.Lstat(filepath.Join(dir, databaseName+suffix))
		if err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0600 {
			t.Fatalf("database %q is not private: %v %v", suffix, st, err)
		}
	}
}

func TestPrivateDatabaseRecoveryFromLegacyWAL(t *testing.T) {
	// End a separate test process before SQLite closes so the committed
	// task still needs the real WAL. Never synthesize database contents.
	const child = "NC_TEST_DATABASE_RECOVERY"
	if dir := os.Getenv(child); dir != "" {
		s, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.Submit("console", uuid.NewString(), "inventory-refresh"); err != nil {
			t.Fatal(err)
		}
		expectPrivateDatabase(t, dir)
		os.Exit(29)
	}
	dir := storeDir(t)
	proc := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestPrivateDatabaseRecoveryFromLegacyWAL$")
	proc.Env = []string{child + "=" + dir, "NODECONTROL_LAN=off", "TMPDIR=" + dir}
	out, err := proc.CombinedOutput()
	var status *exec.ExitError
	if !errors.As(err, &status) || status.ExitCode() != 29 {
		t.Fatalf("child %v %s", err, out)
	}
	expectPrivateDatabase(t, dir)
	for _, suffix := range []string{"", "-wal", "-shm"} {
		path := filepath.Join(dir, databaseName+suffix)
		if st, err := os.Stat(path); err != nil || st.Size() == 0 {
			t.Fatal("missing recovery data")
		}
		if err := os.Chmod(path, 0644); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		s, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := s.List()
		if err != nil || len(rows) != 1 || rows[0].State != "queued" || rows[0].Operation != "inventory-refresh" {
			t.Fatal("lost queued task", err)
		}
		expectPrivateDatabase(t, dir)
		if err = s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPrivateDatabaseRejectsForeignObjectsBeforeSQLite(t *testing.T) {
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		for _, why := range []string{"soft", "hard", "pipe", "other-writable", "directory", "orphan"} {
			if suffix == "" && why == "orphan" {
				continue
			}
			t.Run(databaseName+suffix+"/"+why, func(t *testing.T) {
				dir := storeDir(t)
				base := filepath.Join(dir, databaseName)
				if suffix != "" && why != "orphan" {
					if err := os.WriteFile(base, nil, 0600); err != nil {
						t.Fatal(err)
					}
				}
				file := base + suffix
				other := filepath.Join(filepath.Dir(dir), "untouched")
				if err := os.WriteFile(other, []byte("marker"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(other, 0644); err != nil {
					t.Fatal(err)
				}
				var err error
				switch why {
				case "soft":
					err = os.Symlink(other, file)
				case "hard":
					err = os.Link(other, file)
				case "pipe":
					err = unix.Mkfifo(file, 0600)
				case "directory":
					err = os.Mkdir(file, 0700)
				case "other-writable", "orphan":
					if err = os.WriteFile(file, nil, 0600); err == nil && why == "other-writable" {
						err = os.Chmod(file, 0666)
					}
				}
				if err != nil {
					t.Fatal(err)
				}
				if s, err := Open(dir); s != nil || !errors.Is(err, privatefile.ErrUnsafe) || strings.Contains(err.Error(), dir) {
					t.Fatal("accepted untrusted state or disclosed path")
				}
				if why == "orphan" {
					if _, err := os.Lstat(base); !os.IsNotExist(err) {
						t.Fatal("initialized over partial database")
					}
				}
				if st, err := os.Stat(other); err != nil || st.Mode().Perm() != 0644 {
					t.Fatal("unrelated permissions changed")
				}
				if b, err := os.ReadFile(other); err != nil || string(b) != "marker" {
					t.Fatal("unrelated bytes changed")
				}
			})
		}
	}
}

func TestPrivateDatabaseTwoClientsStillExcludeWriters(t *testing.T) {
	dir := storeDir(t)
	first, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if _, err = second.db.Exec("PRAGMA busy_timeout=0"); err != nil {
		t.Fatal(err)
	}
	if _, err = first.db.Exec("BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	if _, err = databaseFiles(first.dir, false); err != nil {
		t.Fatal(err)
	}
	if _, err = second.db.Exec("BEGIN IMMEDIATE"); err == nil || !strings.Contains(err.Error(), "locked") {
		t.Fatal("second writer was not blocked", err)
	}
	if _, err = first.db.Exec("ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	if _, err = second.db.Exec("BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	if _, err = second.db.Exec("ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	expectPrivateDatabase(t, dir)
}
