package control

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
	"github.com/google/uuid"
)

// Lab finding F-1, the same gap elsewhere: a server that has a move profile
// but has never taken part in a move has no ownership folder yet. Reads of
// its move records create the empty folder, as a move does, instead of
// failing on the missing folder.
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
	if missing() {
		t.Fatal("the ownership folder was not created")
	}

	// An evacuation preview from such a server skips the workload it does not own.
	must(t, os.RemoveAll(b.s.ledger().Dir)) // its lock files are not records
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
}
