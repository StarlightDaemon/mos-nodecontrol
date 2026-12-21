package control

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/google/uuid"
)

func TestSignedPreviewPinsPoolWithoutStagingOrOwnershipWrites(t *testing.T) {
	a, b, _ := againHosts(t)
	id := uuid.NewString()
	fixture(t, a, b, id)
	fixture(t, b, a, id)
	must(t, a.s.ensureLedgerDir())
	must(t, a.s.ledger().Adopt(id))
	for _, n := range []testPeer{a, b} {
		n.s.native = nil
		n.s.procRoot = testutil.TempDir(t)
		n.s.Federation.Inventory = (&mosList{body: `[{"name":"guest","active_operation":null}]`}).adapter(t)
		n.s.helper = func(op string, input []byte, files []*os.File) ([]byte, error) {
			var req struct {
				PoolFD  int
				StageFD int
			}
			if json.Unmarshal(input, &req) != nil || req.PoolFD != 3 || req.StageFD != 0 || len(files) != 1 {
				return nil, errors.New("unexpected preview descriptor")
			}
			st, err := files[0].Stat()
			want, e := os.Stat(n.s.Config.PoolMountPath())
			if err != nil || e != nil || !os.SameFile(st, want) {
				return nil, errors.New("wrong pool descriptor")
			}
			switch op {
			case "target-check":
				return json.Marshal(fixtureTarget)
			case "source-check":
				return []byte("{}"), nil
			}
			return nil, errors.New("unexpected operation")
		}
	}
	ctx := context.Background()
	q := Command{Node: a.id.NodeID, Operation: "preview", Destination: b.id.NodeID, Workload: id}
	for _, reserved := range []*migration.Reservations{nil, {}} {
		_, err := a.s.preview(ctx, q, uuid.NewString(), reserved)
		must(t, err)
	}
	r, err := a.s.openAdapter(ctx, id, b.id.NodeID, true)
	must(t, err)
	defer r.close()
	if err := r.run("quarantine", migration.Grant{}, nil); err == nil || !strings.Contains(err.Error(), "preview cannot change") {
		t.Fatal("inspection adapter ran an execution operation", err)
	}
	for _, n := range []testPeer{a, b} {
		path := filepath.Join(n.s.Config.PoolMountPath(), ".mos-nodecontrol", "transfers")
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatal("preview created a transfer folder", err)
		}
	}
	if _, err := os.Lstat(b.s.ledger().Dir); !os.IsNotExist(err) {
		t.Fatal("preview created destination records", err)
	}
}

// Lab finding F-1, the same gap elsewhere: a server that has a move profile
// but has never taken part in a move has no ownership folder yet. Reads of
// its move records leave it that way until an actual move.
func TestMoveRecordReadsWithoutOwnershipFolder(t *testing.T) {
	a, b := newPeer(t, 1), newPeer(t, 2)
	pair(t, a, b)
	pair(t, b, a)
	fixture(t, b, a, uuid.NewString())
	missing := func() bool { _, err := os.Lstat(b.s.ledger().Dir); return os.IsNotExist(err) }
	if !missing() {
		t.Fatal("the server already has an ownership folder")
	}

	// A remote restart, shutdown or update checks for unfinished moves. (The
	// check then asks MOS for its container list, which this test has not.)
	if why := b.s.remoteRecords(context.Background()); strings.Contains(why, "move records") {
		t.Fatalf("remote action refused on a server without moves: %s", why)
	}
	if !missing() {
		t.Fatal("remote maintenance check changed the ownership directory")
	}

	// An evacuation preview from such a server skips the workload it does not own.
	b.s.Federation.Inventory = inventory.WithTransport("http://127.0.0.1/api/v1", browserMOS(func(r *http.Request) (*http.Response, error) {
		body := "[]"
		if r.URL.Path == "/api/v1/lxc/containers" {
			body = `[{"name":"guest","state":"STOPPED"}]`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	}))
	must(t, b.s.Federation.Inventory.Unlock("fixture"))
	payload, err := json.Marshal(Command{Node: b.id.NodeID, Operation: "preview-evacuation", Destination: a.id.NodeID})
	must(t, err)
	var journal []string
	err = b.s.Execute(context.Background(), tasks.Task{ID: uuid.NewString(), Actor: "local-console"}, string(payload), func(_ int, m string) error {
		journal = append(journal, m)
		return nil
	})
	if err != nil && strings.Contains(err.Error(), "no such file") {
		t.Fatalf("evacuation preview failed on the missing folder: %v", err)
	}
	if !strings.Contains(strings.Join(journal, "\n"), "guest skipped (no local ownership for this destination)") {
		t.Fatalf("evacuation preview: %v %v", journal, err)
	}
	if !missing() {
		t.Fatal("evacuation preview changed the ownership directory")
	}
}
