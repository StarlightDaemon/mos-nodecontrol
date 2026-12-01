package control

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
)

func TestMOSComposeRegistration(t *testing.T) {
	a, b := newPeer(t, 7), newPeer(t, 8)
	pair(t, a, b)
	pair(t, b, a)
	uid := composeID(a.id.NodeID, "app")
	for _, test := range []struct {
		n, peer testPeer
		source  bool
	}{{b, a, false}, {a, b, true}} {
		n, source := test.n, test.source
		yaml, exists := "", source
		writes := 0
		var running bool
		if source {
			yaml = "existing self-contained definition"
			running = true
		}
		original := fmt.Sprintf("%x", sha256.Sum256([]byte(yaml)))
		pool := n.s.Config.PoolMountPath()
		f := composeFiles{Data: filepath.Join(pool, "data", "app"), Definition: filepath.Join(pool, "apps", "compose_app", "compose.yaml"), Template: filepath.Join(n.s.Config.StateDir, "templates", uid+".yaml"), YAML: "protected MOS definition"}
		transport := browserMOS(func(req *http.Request) (*http.Response, error) {
			var reply any
			if req.Header.Get("Authorization") != "Bearer fixture" {
				t.Fatal("missing node-local authorization")
			}
			switch {
			case strings.HasSuffix(req.URL.Path, "/templates"):
				installed := []string{}
				if exists {
					installed = append(installed, "app")
				}
				reply = map[string]any{"installed": installed, "removed": []string{}}
			case req.Method == "GET":
				reply = map[string]any{"name": "app", "yaml": yaml, "running": running}
			default:
				writes++
				var input struct{ Name, YAML string }
				must(t, json.NewDecoder(req.Body).Decode(&input))
				if !source && req.Method != "POST" || source && req.Method != "PUT" {
					t.Fatal("wrong update method")
				}
				permit := filepath.Join(pool, ".mos-nodecontrol", "transfers", uid+".permit")
				_, err := os.Stat(permit)
				if (err == nil) != source {
					t.Fatal("unexpected permission state before MOS deployment")
				}
				exists, yaml, running = true, input.YAML, source
				reply = map[string]bool{"success": source}
			}
			raw, e := json.Marshal(reply)
			must(t, e)
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(raw)))}, nil
		})
		n.s.Write = inventory.WithTransport("http://127.0.0.1/api/v1", transport)
		must(t, n.s.Write.Unlock("fixture"))
		n.s.Federation.Inventory = n.s.Write
		n.s.native = func(r runtimeAdapter, op string, _ migration.Grant, _ any) error {
			if source && op != "adopt" || !source && op != "target-check" {
				t.Fatal(op)
			}
			return nil
		}
		placement := composePlacement{ID: uid, Name: "app", Memory: 2, Archive: 5, Expanded: 10}
		for range 2 {
			must(t, n.s.configureStack(context.Background(), placement, test.peer.id.NodeID, f, source, original))
		}
		if writes != 1 || n.s.ledger().MayStart(uid) != source {
			t.Fatal("idempotency or ownership", writes, source)
		}
	}
}
