package migration

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// tests/runtime_test.py holds the same text: the runtime helper and the
// agent must write identical start checks.
const gateGolden = `#!/bin/sh
# MOS NodeControl start check: this container may start only while this server holds its authority.
if [ "$LXC_NAME" != 'web' ]; then
	printf 'MOS NodeControl: start refused: container "%s" carries the MOS NodeControl start check of container "web", so it is a copy, a backup restored under another name, or a renamed container. If web runs on another server, starting this copy would run it twice. See "A copy of a managed container does not start" in the MOS NodeControl troubleshooting guide.\n' "$LXC_NAME" >&2
	exit 1
fi
for p in /usr/bin/nodecontrold '/mnt/p/.mos-nodecontrol/authority/nodecontrold'; do
	if [ -x "$p" ]; then exec "$p" may-start 11111111-2222-4333-8444-555555555555; fi
done
echo 'MOS NodeControl: start refused: the start check program is missing, so this server cannot tell whether it may run this container. See Uninstalling in the MOS NodeControl documentation.' >&2
exit 1
`

const gw = "11111111-2222-4333-8444-555555555555"

func TestGateScriptMatchesTheRuntimeHelper(t *testing.T) {
	if got := string(GateScript("/mnt/p/.mos-nodecontrol", gw, "web")); got != gateGolden {
		t.Fatalf("start check changed:\n%s", got)
	}
}

func gateState(t *testing.T) string {
	t.Helper()
	state := filepath.Join(testutil.TempDir(t), "s")
	if err := os.MkdirAll(filepath.Join(state, "authority"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(state, 0o700); err != nil {
		t.Fatal(err)
	}
	return state
}

func runGate(t *testing.T, script, lxcName string) (string, string, error) {
	t.Helper()
	cmd := exec.Command("/bin/sh", script)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LXC_NAME=" + lxcName}
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	return out.String(), errOut.String(), err
}

// With the plugin uninstalled, the start check must not fail with a bare
// "not found": it uses the kept copy of the decision program, and without
// one it refuses with a reason (HARDENING H2).
func TestStartCheckWithoutTheInstalledProgram(t *testing.T) {
	if _, err := os.Stat(InstalledProgram); err == nil {
		t.Skip(InstalledProgram + " exists on this machine")
	}
	state := gateState(t)
	hook := filepath.Join(state, "authority", gw+".hook")
	if err := os.WriteFile(hook, GateScript(state, gw, "web"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, stderr, err := runGate(t, hook, "web")
	if err == nil || !strings.Contains(stderr, GateRefusal) {
		t.Fatalf("no program: err=%v stderr=%q", err, stderr)
	}
	kept := filepath.Join(state, "authority", KeptProgram)
	if err := os.WriteFile(kept, []byte("#!/bin/sh\necho \"$@\"\nexit 3\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	stdout, _, err := runGate(t, hook, "web")
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 3 || stdout != "may-start "+gw+"\n" {
		t.Fatalf("kept program not used: %v %q", err, stdout)
	}
}

// The script refuses a container with another name before any decision
// program runs, and calls the program with the workload ID alone: the call
// 0.9.20's program accepts, so going back to 0.9.20 keeps an owned container
// starting (C-01) and the name check still holds.
func TestStartCheckBindsTheNameAndKeepsTheOldCall(t *testing.T) {
	state := gateState(t)
	hook := filepath.Join(state, "authority", gw+".hook")
	if err := os.WriteFile(hook, GateScript(state, gw, "web"), 0o700); err != nil {
		t.Fatal(err)
	}
	// A stand-in for 0.9.20's program: exactly one argument after may-start,
	// allow (exit 0) for this workload.
	kept := filepath.Join(state, "authority", KeptProgram)
	old := "#!/bin/sh\n[ \"$#\" = 2 ] && [ \"$1\" = may-start ] && [ \"$2\" = " + gw + " ] || { echo usage >&2; exit 2; }\necho allowed\n"
	if err := os.WriteFile(kept, []byte(old), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(InstalledProgram); err == nil {
		t.Skip(InstalledProgram + " exists on this machine")
	}
	if stdout, stderr, err := runGate(t, hook, "web"); err != nil || stdout != "allowed\n" {
		t.Fatalf("owned container refused by the old program: %v %q %q", err, stdout, stderr)
	}
	for _, other := range []string{"web2", "", "Web", "web%s", "web'x"} {
		stdout, stderr, err := runGate(t, hook, other)
		if err == nil || stdout != "" || !strings.Contains(stderr, "carries the MOS NodeControl start check of container \"web\"") ||
			!strings.Contains(stderr, "container \""+other+"\" carries") {
			t.Fatalf("LXC_NAME=%q: %v %q %q", other, err, stdout, stderr)
		}
	}
	// Without LXC_NAME at all, the start is refused too.
	cmd := exec.Command("/bin/sh", hook)
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "carries") {
		t.Fatalf("no LXC_NAME: %v %q", err, out)
	}
}

func TestKeepGateProgram(t *testing.T) {
	dir := testutil.TempDir(t)
	program := filepath.Join(dir, "program")
	if err := os.WriteFile(program, []byte("version one"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Nothing gated: nothing written.
	bare := filepath.Join(dir, "bare")
	if err := os.Mkdir(bare, 0o700); err != nil {
		t.Fatal(err)
	}
	if copied, err := KeepGateProgram(bare, program); copied || err != nil {
		t.Fatal(copied, err)
	}
	if _, err := os.Stat(filepath.Join(bare, "authority")); err == nil {
		t.Fatal("authority folder created")
	}
	state := gateState(t)
	kept := filepath.Join(state, "authority", KeptProgram)
	if copied, err := KeepGateProgram(state, program); !copied || err != nil {
		t.Fatal(copied, err)
	}
	if b, _ := os.ReadFile(kept); string(b) != "version one" {
		t.Fatalf("copy = %q", b)
	}
	if st, _ := os.Stat(kept); st.Mode().Perm() != 0o700 {
		t.Fatalf("mode %v", st.Mode())
	}
	if copied, err := KeepGateProgram(state, program); copied || err != nil {
		t.Fatal("unchanged program copied again", copied, err)
	}
	if err := os.WriteFile(program, []byte("version two"), 0o755); err != nil {
		t.Fatal(err)
	}
	if copied, err := KeepGateProgram(state, program); !copied || err != nil {
		t.Fatal(copied, err)
	}
	if b, _ := os.ReadFile(kept); string(b) != "version two" {
		t.Fatalf("copy = %q", b)
	}
	// A folder others can enter is not written to.
	if err := os.Chmod(filepath.Join(state, "authority"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := KeepGateProgram(state, program); err == nil {
		t.Fatal("copied into a folder that is not private")
	}
	if _, err := KeepGateProgram(testutil.TempDir(t), filepath.Join(dir, "missing")); err != nil {
		t.Fatal("no authority folder: no error expected", err)
	}
}

func TestRefreshGatesRewritesOnlyChecksItWrote(t *testing.T) {
	state := gateState(t)
	a := "aaaaaaaa-2222-4333-8444-555555555555"
	b := "bbbbbbbb-2222-4333-8444-555555555555"
	c := "cccccccc-2222-4333-8444-555555555555"
	d := "dddddddd-2222-4333-8444-555555555555"
	write := func(id string, body []byte) string {
		p := filepath.Join(state, "authority", id+".hook")
		if err := os.WriteFile(p, body, 0o700); err != nil {
			t.Fatal(err)
		}
		return p
	}
	pa := write(a, legacyGateScript(a))           // old form, name known
	pb := write(b, legacyGateScript(b))           // old form, name not known
	pc := write(c, GateScript(state, c, ""))      // current form without name, name now known
	pd := write(d, []byte("#!/bin/sh\nexit 0\n")) // not written by this program
	e := "eeeeeeee-2222-4333-8444-555555555555"
	f := "ffffffff-2222-4333-8444-555555555555"
	pe := write(e, twoArgumentGateScript(state, e, "app"))  // development builds' two-argument form
	pf := write(f, twoArgumentGateScript(state, f, "old1")) // two-argument form; the profile now names another
	names := map[string]string{a: "web", c: "db", d: "x", b: "bad name", f: "new1"}
	rewritten, unknown, err := RefreshGates(state, names)
	if err != nil || rewritten != 5 || unknown != 1 {
		t.Fatal(rewritten, unknown, err)
	}
	for p, want := range map[string][]byte{pa: GateScript(state, a, "web"), pb: GateScript(state, b, ""), pc: GateScript(state, c, "db"), pd: []byte("#!/bin/sh\nexit 0\n"),
		pe: GateScript(state, e, "app"), pf: GateScript(state, f, "old1")} {
		if got, _ := os.ReadFile(p); !bytes.Equal(got, want) {
			t.Fatalf("%s:\n%s", filepath.Base(p), got)
		}
		if st, _ := os.Stat(p); st.Mode().Perm() != 0o700 {
			t.Fatalf("%s mode %v", p, st.Mode())
		}
	}
	if rewritten, _, _ := RefreshGates(state, names); rewritten != 0 {
		t.Fatal("rewritten twice")
	}
	list, err := Gates(state)
	if err != nil || len(list) != 6 {
		t.Fatal(list, err)
	}
	want := []Gate{{a, "web", "current"}, {b, "", "current"}, {c, "db", "current"}, {d, "", "unknown"}, {e, "app", "current"}, {f, "old1", "current"}}
	for i := range want {
		if list[i] != want[i] {
			t.Fatalf("gates = %+v", list)
		}
	}
	// The forms written before are listed as old.
	write(a, legacyGateScript(a))
	write(e, twoArgumentGateScript(state, e, "app"))
	if list, _ := Gates(state); list[0] != (Gate{a, "", "old"}) || list[4] != (Gate{e, "app", "old"}) {
		t.Fatalf("gates = %+v", list)
	}
	// No authority folder: nothing to do.
	if n, u, err := RefreshGates(testutil.TempDir(t), nil); n != 0 || u != 0 || err != nil {
		t.Fatal(n, u, err)
	}
}
