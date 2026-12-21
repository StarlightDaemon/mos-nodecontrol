package control

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
	"github.com/google/uuid"
)

// A snapshot taken from MOS's page runs lxc-snapshot without marking the
// container in MOS's list; a copy runs lxc-copy. Each move step refuses while
// one names the container (candidate review M-04).
func TestMoveStepsSeeSnapshotsAndCopies(t *testing.T) {
	a, _, ran, workload := invokeFixture(t)
	r, err := a.s.adapter(context.Background(), workload, "")
	must(t, err)
	proc := func(cmdline ...string) {
		t.Helper()
		must(t, os.RemoveAll(filepath.Join(a.s.procRoot, "41")))
		must(t, os.MkdirAll(filepath.Join(a.s.procRoot, "41"), 0o700))
		must(t, os.WriteFile(filepath.Join(a.s.procRoot, "41", "cmdline"), []byte(strings.Join(cmdline, "\x00")+"\x00"), 0o600))
	}
	for tool, cmdline := range map[string][]string{
		"lxc-snapshot":   {"/usr/bin/lxc-snapshot", "-n", "guest"},
		"lxc-snapshot ":  {"lxc-snapshot", "--name=guest", "-c", "note"},
		"lxc-snapshot  ": {"lxc-snapshot", "-nguest"},
		"lxc-copy":       {"/usr/bin/lxc-copy", "-n", "guest", "-N", "guest-copy"},
		"lxc-copy ":      {"lxc-copy", "-n", "base", "--newname", "guest"},
		"lxc-copy  ":     {"/usr/bin/nice", "lxc-copy", "--name", "guest", "-N", "x"},
	} {
		proc(cmdline...)
		want := "MOS is running " + strings.TrimSpace(tool) + " for container guest"
		for _, op := range lxcSteps {
			if err := r.run(op, migration.Grant{}, nil); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("%s during %v: %v", op, cmdline, err)
			}
		}
	}
	if len(*ran) != 0 {
		t.Fatalf("the helper ran during a snapshot or copy: %v", *ran)
	}
	// Other containers and other LXC tools do not stop a move.
	for _, cmdline := range [][]string{{"lxc-snapshot", "-n", "other"}, {"lxc-copy", "-n", "guest2", "-N", "x"}, {"lxc-start", "-n", "guest"}, {"lxc-snapshot", "-L"}} {
		proc(cmdline...)
		must(t, r.run("source-check", migration.Grant{}, nil))
	}
	if name, tool := inventory.AnyCLIOperation(a.s.procRoot); name != "" || tool != "" {
		t.Fatalf("lxc-snapshot -L seen as %s %s", name, tool)
	}
	proc("lxc-snapshot", "-n", "other")
	if name, tool := inventory.AnyCLIOperation(a.s.procRoot); name != "other" || tool != "lxc-snapshot" {
		t.Fatalf("any container: %q %q", name, tool)
	}
}

// The destination's activate needs to know MOS is idle. Without the MOS
// session it says that ownership has passed and how to recover; with either
// session connected it goes on, so resuming finishes the move (candidate
// review M-03).
func TestActivateWithoutTheMOSSession(t *testing.T) {
	a, mos, ran, workload := invokeFixture(t)
	r, err := a.s.adapter(context.Background(), workload, "")
	must(t, err)
	a.s.Federation.Inventory = inventory.New("http://127.0.0.1/api/v1")
	a.s.Write = inventory.New("http://127.0.0.1/api/v1")
	err = r.run("activate", migration.Grant{}, nil)
	if err == nil || !strings.HasPrefix(err.Error(), "this server owns container guest now but does not start it yet: workload controls are locked: connect the MOS session") ||
		!strings.HasSuffix(err.Error(), "It stays stopped on both servers; when this is fixed, resume the move on the source server") {
		t.Fatalf("activate without the session: %v", err)
	}
	if len(*ran) != 0 {
		t.Fatalf("activated without knowing MOS is idle: %v", *ran)
	}
	// The workload-controls session alone is enough.
	a.s.Write = mos.adapter(t)
	must(t, r.run("activate", migration.Grant{}, nil))
	mos.set(`[{"name":"guest","active_operation":"backup"}]`)
	if err := r.run("activate", migration.Grant{}, nil); err == nil || !strings.Contains(err.Error(), "MOS is running a backup of container guest") {
		t.Fatalf("activate during a backup seen by the second session: %v", err)
	}
	if strings.Join(*ran, ",") != "activate" {
		t.Fatalf("helper ran %v", *ran)
	}
}

// The source is checked again right before the fence is recorded: a MOS
// backup that starts while the destination is asked stops the move with the
// container still running and still owned here (candidate review M-02).
func TestMoveChecksTheSourceAgainBeforeTheFence(t *testing.T) {
	a, b := newPeer(t, 1), newPeer(t, 2)
	pair(t, a, b)
	pair(t, b, a)
	workload := uuid.NewString()
	for _, endpoints := range [][2]testPeer{{a, b}, {b, a}} {
		fixture(t, endpoints[0], endpoints[1], workload)
		must(t, os.Mkdir(endpoints[0].s.ledger().Dir, 0o700))
	}
	must(t, a.s.ledger().Adopt(workload))
	var ops []string
	a.s.native = func(_ runtimeAdapter, op string, _ migration.Grant, _ any) error {
		ops = append(ops, op)
		if op == "source-check" && len(ops) == 2 {
			return errors.New("MOS is running a backup of container guest; try the move again when it has finished")
		}
		return nil
	}
	b.s.native = func(_ runtimeAdapter, op string, _ migration.Grant, out any) error {
		if op != "target-check" {
			return errors.New("unexpected destination operation")
		}
		*out.(*migration.Target) = migration.Target{Architecture: "amd64", CPU: []string{}, Memory: 1000, Space: 16384, Filesystem: "ext4", Pool: "pool", Mounted: true, Names: []string{}, MACs: []string{}, Networks: []string{"guestnet"}}
		return nil
	}
	cmd, err := json.Marshal(taskFor(t, a, b.id.NodeID, Command{Operation: "move", Workload: workload, Destination: b.id.NodeID}))
	must(t, err)
	var lines []string
	err = a.s.Execute(context.Background(), tasks.Task{ID: uuid.NewString(), Actor: b.id.NodeID}, string(cmd), func(_ int, line string) error { lines = append(lines, line); return nil })
	if err == nil || !strings.Contains(err.Error(), "MOS is running a backup of container guest") {
		t.Fatalf("move during a backup that started after the first check: %v", err)
	}
	// The task record does not say starts were being denied (R-09).
	for _, line := range lines {
		if strings.Contains(line, "denying source starts") {
			t.Fatalf("progress before the refusal: %q", lines)
		}
	}
	if strings.Join(ops, ",") != "source-check,source-check" {
		t.Fatalf("source steps %v", ops)
	}
	phase, _, _, err := a.s.ledger().Status(workload)
	must(t, err)
	if phase != "owner" || !a.s.ledger().MayStart(workload) || b.s.ledger().MayStart(workload) {
		t.Fatalf("fence recorded although the second check refused: %s", phase)
	}
}
