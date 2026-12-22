package identity

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"golang.org/x/sys/unix"
)

func mustStore(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestIdentityLegacyPermissions(t *testing.T) {
	dir, orig := stored(t)
	rec := filepath.Join(dir, RecordFile)
	mustStore(t, os.Chmod(rec, 0644))
	before, err := os.Stat(rec)
	mustStore(t, err)
	id, err := LoadExpected(dir, orig.NodeID)
	mustStore(t, err)
	after, err := os.Stat(rec)
	mustStore(t, err)
	if !same(before, after) || id.Fingerprint != orig.Fingerprint {
		t.Fatal("legacy public identity changed")
	}
	// Boot media may reset both files and the directory to mode 0600.
	// Only a privileged process can search such a directory.
	mustStore(t, os.Chmod(rec, 0600))
	if os.Geteuid() == 0 {
		mustStore(t, os.Chmod(dir, 0600))
		defer os.Chmod(dir, 0700)
	}
	got, key, err := Signer(dir)
	mustStore(t, err)
	defer clear(key)
	if got.NodeID != orig.NodeID || got.Fingerprint != orig.Fingerprint || !got.PublicKey.Equal(orig.PublicKey) {
		t.Fatal("identity changed after boot permissions")
	}
}

func TestIdentityRejectsTrailingPrivateData(t *testing.T) {
	dir, _ := stored(t)
	f, err := os.OpenFile(filepath.Join(dir, KeyFile), os.O_APPEND|os.O_WRONLY, 0)
	mustStore(t, err)
	_, err = f.WriteString("example-extra-data")
	mustStore(t, err)
	mustStore(t, f.Close())
	refused(t, dir)
}

func stored(t *testing.T) (string, *Identity) {
	t.Helper()
	dir := filepath.Join(testutil.TempDir(t), "private", "state")
	id, created, err := LoadOrCreate(dir)
	mustStore(t, err)
	if !created {
		t.Fatal("not a new store")
	}
	return dir, id
}

func refused(t *testing.T, dir string) {
	t.Helper()
	if _, err := Existing(dir); err == nil {
		t.Fatal("loaded unsafe identity")
	}
	if _, key, err := Signer(dir); err == nil || key != nil {
		t.Fatal("returned unsafe key")
	}
	if _, created, err := LoadOrCreate(dir); err == nil || created {
		t.Fatal("adopted or replaced unsafe identity")
	}
}

func TestIdentityFilesNoLinksOrDevices(t *testing.T) {
	for _, name := range []string{KeyFile, RecordFile} {
		for _, change := range []string{"symlink", "dangling", "hardlink", "fifo", "directory", "writable", "executable", "oversized"} {
			t.Run(name+"/"+change, func(t *testing.T) {
				dir, _ := stored(t)
				file := filepath.Join(dir, name)
				aside := filepath.Join(filepath.Dir(dir), "aside")
				mustStore(t, os.Rename(file, aside))
				mustStore(t, os.Chmod(aside, 0644))
				switch change {
				case "symlink":
					mustStore(t, os.Symlink(aside, file))
				case "dangling":
					mustStore(t, os.Symlink(aside+"-missing", file))
				case "hardlink":
					mustStore(t, os.Link(aside, file))
				case "fifo":
					mustStore(t, unix.Mkfifo(file, 0600))
				case "directory":
					mustStore(t, os.Mkdir(file, 0700))
				case "writable", "executable", "oversized":
					mustStore(t, os.Rename(aside, file))
					if change == "writable" {
						mustStore(t, os.Chmod(file, 0660))
					}
					if change == "executable" {
						mustStore(t, os.Chmod(file, 0700))
					}
					if change == "oversized" {
						mustStore(t, os.Truncate(file, maxIdentityFile+1))
					}
					aside = file
				}
				old, err := os.Stat(aside)
				mustStore(t, err)
				refused(t, dir)
				now, err := os.Stat(aside)
				mustStore(t, err)
				if !same(old, now) {
					t.Fatal("changed rejected file")
				}
			})
		}
	}
}

func TestIdentityRejectsRedirectedParents(t *testing.T) {
	dir, _ := stored(t)
	parent := filepath.Dir(dir)
	link := filepath.Join(filepath.Dir(parent), "link")
	mustStore(t, os.Symlink(parent, link))
	refused(t, filepath.Join(link, "state"))
	refused(t, filepath.Join(link, "unmade", "state"))
	if _, err := os.Stat(filepath.Join(parent, "unmade")); !os.IsNotExist(err) {
		t.Fatal("created through redirected parent")
	}
	mustStore(t, os.Chmod(dir, 0755))
	refused(t, dir)
}

func TestIdentityPermissionRepairRequiresExactMatch(t *testing.T) {
	dir, id := stored(t)
	other, different := stored(t)
	file := filepath.Join(dir, KeyFile)
	mustStore(t, os.Chmod(file, 0644))
	if _, err := Existing(dir); err == nil {
		t.Fatal("lookup repaired permissions")
	}
	if _, _, err := Signer(dir); err == nil {
		t.Fatal("signed using readable key")
	}
	if _, err := LoadExpected(dir, different.NodeID); err == nil {
		t.Fatal("wrong remembered node")
	}
	rec := filepath.Join(dir, RecordFile)
	mustStore(t, os.Rename(rec, rec+".aside"))
	mustStore(t, os.Rename(filepath.Join(other, RecordFile), rec))
	if _, _, err := LoadOrCreate(dir); !errors.Is(err, ErrCorrupt) {
		t.Fatal("key mismatch")
	}
	if st, err := os.Stat(file); err != nil || st.Mode().Perm() != 0644 {
		t.Fatal("changed unconfirmed key")
	}
	mustStore(t, os.Rename(rec+".aside", rec))
	got, err := LoadExpected(dir, id.NodeID)
	mustStore(t, err)
	if st, err := os.Stat(file); err != nil || st.Mode().Perm() != 0600 || got.Fingerprint != id.Fingerprint {
		t.Fatal("matching key not secured")
	}
	if _, _, err := Signer(dir); err != nil {
		t.Fatal(err)
	}
}

func TestIdentityPinnedFileCannotRepairReplacement(t *testing.T) {
	dir, _ := stored(t)
	key := filepath.Join(dir, KeyFile)
	mustStore(t, os.Chmod(key, 0644))
	d, err := openStore(dir, false)
	mustStore(t, err)
	defer d.Close()
	file, err := readEntry(d, KeyFile, true)
	mustStore(t, err)
	defer file.close()
	mustStore(t, os.Rename(key, key+".aside"))
	mustStore(t, os.WriteFile(key, []byte("unrelated"), 0600))
	mustStore(t, os.Chmod(key, 0644))
	if file.restrict(d) == nil {
		t.Fatal("changed file accepted")
	}
	for _, path := range []string{key, key + ".aside"} {
		if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0644 {
			t.Fatal("modified unrelated object")
		}
	}
	mustStore(t, os.Rename(dir, dir+".aside"))
	mustStore(t, os.Mkdir(dir, 0700))
	if stillHere(d) || publish(d, pendingRecord, []byte("test")) == nil {
		t.Fatal("used detached directory")
	}
}

func TestIdentityRefusesConflictingFieldsPrivately(t *testing.T) {
	dir, id := stored(t)
	file := filepath.Join(dir, RecordFile)
	data, err := os.ReadFile(file)
	mustStore(t, err)
	const marker = "example-private-marker"
	for _, malformed := range []string{
		strings.Replace(string(data), "{", `{"NODE_ID":"`+marker+`",`, 1),
		strings.Replace(string(data), "{", `{"extra":"`+marker+`",`, 1),
		strings.Replace(string(data), id.NodeID, marker, 1),
		string(data) + "{}",
	} {
		mustStore(t, os.WriteFile(file, []byte(malformed), 0600))
		if _, err := Existing(dir); !errors.Is(err, ErrCorrupt) || strings.Contains(err.Error(), marker) {
			t.Fatal("accepted invalid record or reflected its data")
		}
	}
}
