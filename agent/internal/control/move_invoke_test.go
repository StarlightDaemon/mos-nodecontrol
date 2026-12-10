package control

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/google/uuid"
)

type mosAnswer func(*http.Request) (*http.Response, error)

func (f mosAnswer) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// mosList answers MOS's container list with body; it can be changed between steps.
type mosList struct {
	mu   sync.Mutex
	body string
}

func (f *mosList) set(body string) { f.mu.Lock(); f.body = body; f.mu.Unlock() }
func (f *mosList) adapter(t *testing.T) *inventory.Adapter {
	a := inventory.WithTransport("http://127.0.0.1/api/v1", mosAnswer(func(r *http.Request) (*http.Response, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.URL.Path != "/api/v1/lxc/containers" {
			return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader(""))}, nil
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(f.body))}, nil
	}))
	must(t, a.Unlock("fixture"))
	return a
}

// invokeFixture is one server with an LXC profile whose move steps go through
// invoke without the whole-step stand-in: only runtime.py is replaced.
func invokeFixture(t *testing.T) (testPeer, *mosList, *[]string, string) {
	t.Helper()
	a, b := newPeer(t, 1), newPeer(t, 2)
	workload := uuid.NewString()
	fixture(t, a, b, workload)
	must(t, os.Mkdir(a.s.ledger().Dir, 0o700))
	python := filepath.Join(testutil.TempDir(t), "python3")
	must(t, os.WriteFile(python, []byte("#!/bin/sh\nexit 1\n"), 0o755))
	old := Python
	Python = python
	t.Cleanup(func() { Python = old })
	mos := &mosList{body: `[{"name":"guest","active_operation":null}]`}
	a.s.Federation.Inventory = mos.adapter(t)
	a.s.procRoot = testutil.TempDir(t)
	var ran []string
	a.s.helper = func(op string, _ []byte, _ []*os.File) ([]byte, error) {
		ran = append(ran, op)
		return []byte("{}"), nil
	}
	program := filepath.Join(testutil.TempDir(t), "nodecontrold")
	must(t, os.WriteFile(program, []byte("decision program"), 0o755))
	a.s.gateProgram = program
	return a, mos, &ran, workload
}

var lxcSteps = []string{"source-check", "target-check", "adopt", "quarantine", "activate"}

// Every LXC move step is refused while MOS works on the container, through
// the move path itself (HARDENING H4), and the helper is not run.
func TestMoveStepsAskMOSFirst(t *testing.T) {
	a, mos, ran, workload := invokeFixture(t)
	ctx := context.Background()
	r, err := a.s.adapter(ctx, workload, "")
	must(t, err)
	mos.set(`[{"name":"guest","active_operation":"backup"}]`)
	for _, op := range lxcSteps {
		if err := r.run(op, migration.Grant{}, nil); err == nil || !strings.Contains(err.Error(), "MOS is running a backup of container guest; try the move again when it has finished") ||
			(op != "activate" && err.Error() != "MOS is running a backup of container guest; try the move again when it has finished") {
			t.Fatalf("%s during a MOS backup: %v", op, err)
		}
	}
	mos.set(`[{"name":"guest","active_operation":null}]`)
	must(t, os.MkdirAll(filepath.Join(a.s.procRoot, "77"), 0o700))
	must(t, os.WriteFile(filepath.Join(a.s.procRoot, "77", "cmdline"), []byte("node\x00/usr/local/bin/mos-api_cli\x00lxc:snapshot\x00guest\x00"), 0o600))
	for _, op := range lxcSteps {
		if err := r.run(op, migration.Grant{}, nil); err == nil || !strings.Contains(err.Error(), "MOS is running lxc:snapshot for container guest") {
			t.Fatalf("%s during a command-line snapshot: %v", op, err)
		}
	}
	must(t, os.RemoveAll(filepath.Join(a.s.procRoot, "77")))
	a.s.Federation.Inventory = inventory.New("http://127.0.0.1/api/v1")
	a.s.Write = inventory.New("http://127.0.0.1/api/v1")
	for _, op := range lxcSteps {
		if err := r.run(op, migration.Grant{}, nil); err == nil || !strings.Contains(err.Error(), "connect the MOS session") {
			t.Fatalf("%s without the MOS session: %v", op, err)
		}
	}
	if len(*ran) != 0 {
		t.Fatalf("the helper ran while MOS was busy or unknown: %v", *ran)
	}
}

// When MOS is idle the step runs, and after adopt and activate the decision
// program is kept beside the start checks (HARDENING H2).
func TestMoveStepsKeepTheDecisionProgram(t *testing.T) {
	a, _, ran, workload := invokeFixture(t)
	r, err := a.s.adapter(context.Background(), workload, "")
	must(t, err)
	kept := filepath.Join(a.s.ledger().Dir, migration.KeptProgram)
	must(t, r.run("source-check", migration.Grant{}, nil))
	if _, err := os.Stat(kept); err == nil {
		t.Fatal("program kept after a check that writes no start check")
	}
	for _, op := range []string{"adopt", "activate"} {
		must(t, os.RemoveAll(kept))
		must(t, r.run(op, migration.Grant{}, nil))
		if b, err := os.ReadFile(kept); err != nil || string(b) != "decision program" {
			t.Fatalf("after %s: %q %v", op, b, err)
		}
	}
	if strings.Join(*ran, ",") != "source-check,adopt,activate" {
		t.Fatalf("helper ran %v", *ran)
	}
}
