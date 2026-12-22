package hostprep

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"
)

// Stop a real process after the arm notification, without cancellation,
// defers or a cooperative unlock. The supervisor restarts from the local
// records. No native service, network or machine settings participate.
func TestBridgeWatchProcessLoss(t *testing.T) {
	type example struct {
		Dir       string
		Operation Receipt
		Proposal  Request
		Original  Facts
		Snapshot  BridgeSnapshot
	}
	if os.Getenv("NC_WATCH_EXIT_TEST") == "1" {
		var input example
		if json.NewDecoder(os.Stdin).Decode(&input) != nil {
			os.Exit(81)
		}
		n := &watchNative{req: input.Proposal, f: input.Original, snapshot: input.Snapshot, original: input.Operation, receipt: input.Operation}
		w := BridgeWatch{input.Dir, n, n}
		ready := make(chan *BridgeWindow)
		go func() {
			if <-ready != nil && n.submit() {
				os.Exit(82)
			}
			os.Exit(83)
		}()
		_ = w.Run(t.Context(), n.original, n.req, ready)
		os.Exit(84)
	}

	n, w := watchFixture(t, Bridge)
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "-test.run=^TestBridgeWatchProcessLoss$")
	cmd.Env = []string{"NODECONTROL_LAN=off", "NC_WATCH_EXIT_TEST=1"}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	writeErr := json.NewEncoder(stdin).Encode(example{w.Directory, n.original, n.req, n.f, n.snapshot})
	stdin.Close()
	var code *exec.ExitError
	if err := cmd.Wait(); writeErr != nil || !errors.As(err, &code) || code.ExitCode() != 82 {
		t.Fatal("watch did not reach simulated application", writeErr, err)
	}
	watchState(t, w, watchArmed)
	n.changed = true
	n.staged = 1
	w.Journal = nil // neither the submitting service nor task storage is available
	if err := w.Recover(t.Context(), n.original); err != nil || n.changed || n.restores != 1 || n.submit() {
		t.Fatal("independent supervisor did not restore", err)
	}
	watchState(t, w, watchUndone)
}
