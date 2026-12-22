package control

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/privatefile"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/google/uuid"
)

// What retained-data removal and the kept Compose files may delete or
// overwrite: each case feeds one wrong input and checks that nothing outside
// the named entry changed.

// The removal names the transaction it removes; another one's data stays.
func TestRetainedDataStaysForAnotherTransaction(t *testing.T) {
	a, b, workload, grant, retained := movedAway(t)
	activeOnB(t, b, grant)
	cleanup := Command{Operation: "remove-retained", Workload: workload, Transaction: uuid.NewString()}
	if err := a.s.removeRetained(context.Background(), cleanup); !errors.Is(err, migration.ErrAuthority) {
		t.Fatalf("removal for another transaction: %v", err)
	}
	stillThere(t, a, workload, retained)
}

type quietRuntime struct{}

func (quietRuntime) Quarantine(migration.Grant) error { return nil }
func (quietRuntime) Prepare(migration.Grant) error    { return nil }

// Data is retained only once the transfer is complete; in the middle of a
// move (here just after the fence) the source's copy is the only one.
func TestRetainedDataStaysBeforeTheTransferCompletes(t *testing.T) {
	a, b := twoPaired(t)
	workload := uuid.NewString()
	fixture(t, a, b, workload)
	fixture(t, b, a, workload)
	for _, n := range []testPeer{a, b} {
		must(t, os.Mkdir(n.s.ledger().Dir, 0o700))
	}
	must(t, a.s.ledger().Adopt(workload))
	g := migration.Grant{Transaction: uuid.NewString(), Workload: workload, Source: a.id.NodeID, Destination: b.id.NodeID, Epoch: 2, Digest: strings.Repeat("ab", 32)}
	must(t, a.s.ledger().Fence(g, quietRuntime{}))
	_, _, fenced, err := a.s.ledger().Status(workload)
	must(t, err)
	data := filepath.Join(a.s.Config.PoolMountPath(), ".mos-nodecontrol", "transfers", stageKey(fenced)+".data")
	must(t, os.MkdirAll(data, 0o700))
	cleanup := Command{Operation: "remove-retained", Workload: workload, Transaction: g.Transaction}
	if err := a.s.removeRetained(context.Background(), cleanup); !errors.Is(err, migration.ErrAuthority) {
		t.Fatalf("removal in the middle of a move: %v", err)
	}
	if _, err := os.Stat(data); err != nil {
		t.Fatalf("the source's data is gone: %v", err)
	}
}

// outsideTree is a folder beside the transfer folder that removal must never reach.
func outsideTree(t *testing.T, base string) (string, func()) {
	t.Helper()
	outside := filepath.Join(base, "outside")
	must(t, os.MkdirAll(filepath.Join(outside, "sub"), 0o700))
	must(t, os.WriteFile(filepath.Join(outside, "sub", "kept"), []byte("outside the workload"), 0o600))
	return outside, func() {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(outside, "sub", "kept"))
		if err != nil || string(data) != "outside the workload" {
			t.Fatalf("data outside the transfer folder changed: %q %v", data, err)
		}
	}
}

func TestRemoveEntryStaysInTheTransferFolder(t *testing.T) {
	cases := []struct {
		name    string
		build   func(t *testing.T, stage, outside string) string // returns the name to remove
		cancel  bool
		refused bool
	}{
		{name: "control: a retained tree", build: func(t *testing.T, stage, _ string) string {
			must(t, os.MkdirAll(filepath.Join(stage, "k.data", "a", "b"), 0o700))
			must(t, os.WriteFile(filepath.Join(stage, "k.data", "a", "b", "f"), []byte("x"), 0o600))
			must(t, os.WriteFile(filepath.Join(stage, "k.data", "g"), []byte("x"), 0o600))
			return "k.data"
		}},
		{name: "control: nothing there", build: func(*testing.T, string, string) string { return "k.data" }},
		// A name that climbs out of the transfer folder is never followed.
		{name: "name outside the folder", refused: true, build: func(*testing.T, string, string) string { return "../outside" }},
		// The retained entry itself is a link: the link goes, not what it points to.
		{name: "retained entry is a link", build: func(t *testing.T, stage, outside string) string {
			must(t, os.Symlink(outside, filepath.Join(stage, "k.data")))
			return "k.data"
		}},
		// A link inside the retained tree is removed as a link.
		{name: "link inside the tree", build: func(t *testing.T, stage, outside string) string {
			must(t, os.MkdirAll(filepath.Join(stage, "k.data", "a"), 0o700))
			must(t, os.Symlink(filepath.Join(outside, "sub"), filepath.Join(stage, "k.data", "a", "l")))
			return "k.data"
		}},
		// A cancelled request removes nothing.
		{name: "cancelled", cancel: true, refused: true, build: func(t *testing.T, stage, _ string) string {
			must(t, os.MkdirAll(filepath.Join(stage, "k.data", "a"), 0o700))
			return "k.data"
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			base := testutil.TempDir(t)
			stage := filepath.Join(base, "transfers")
			must(t, os.Mkdir(stage, 0o700))
			outside, intact := outsideTree(t, base)
			name := c.build(t, stage, outside)
			dir, err := os.Open(stage)
			must(t, err)
			defer dir.Close()
			ctx, cancel := context.WithCancel(context.Background())
			if c.cancel {
				cancel()
			} else {
				defer cancel()
			}
			err = removeEntry(ctx, int(dir.Fd()), name)
			if c.refused != (err != nil) {
				t.Fatalf("refused=%v, error %v", err != nil, err)
			}
			intact()
			if _, err := os.Stat(outside); err != nil {
				t.Fatalf("the outside folder is gone: %v", err)
			}
			_, err = os.Lstat(filepath.Join(stage, name))
			if c.refused && c.cancel && err != nil {
				t.Fatal("a cancelled removal removed the entry")
			}
			if !c.refused && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the entry is still there: %v", err)
			}
		})
	}
}

// A kept Compose file that differs from what this preparation would write is
// never replaced; a missing one is written, and nothing else is left beside it.
func TestRetainKeepsADifferentFile(t *testing.T) {
	dir := testutil.TempDir(t)
	path := filepath.Join(dir, "compose.yaml")
	must(t, os.Chmod(dir, 0700))
	pinned, err := privatefile.Pin(dir, true)
	must(t, err)
	defer pinned.Close()
	must(t, privatefile.Retain(pinned, "compose.yaml", []byte("services: {}\n")))
	must(t, privatefile.Retain(pinned, "compose.yaml", []byte("services: {}\n")))
	if err := privatefile.Retain(pinned, "compose.yaml", []byte("services: {other: {}}\n")); err == nil {
		t.Fatal("a differing kept file was accepted")
	}
	data, err := os.ReadFile(path)
	must(t, err)
	if string(data) != "services: {}\n" {
		t.Fatalf("the kept file was replaced: %q", data)
	}
	names, err := os.ReadDir(dir)
	must(t, err)
	if len(names) != 1 {
		t.Fatalf("folder holds %v", names)
	}
}
