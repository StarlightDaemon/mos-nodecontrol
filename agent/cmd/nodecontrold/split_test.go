package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/health"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// The test binary doubles as the agent, so that the tests below run the real
// two-process arrangement: the main process starts /proc/self/exe network,
// exactly as the installed agent does.
func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == "network" {
		os.Exit(run())
	}
	if os.Getenv("NC_TEST_RUN_AGENT") == "1" {
		os.Args = []string{"nodecontrold", "-foreground"}
		os.Exit(run())
	}
	os.Exit(m.Run())
}

type agentProcess struct {
	cmd  *exec.Cmd
	sock string
	dir  string
}

func startAgent(t *testing.T, settings string) *agentProcess {
	t.Helper()
	return startAgentIn(t, settings, testutil.TempDir(t))
}

func startAgentIn(t *testing.T, settings, dir string) *agentProcess {
	t.Helper()
	release, mounts := filepath.Join(dir, "release.json"), filepath.Join(dir, "mountinfo")
	testutil.WriteFile(t, release, `{"mos":{"version":"0.6.3","channel":"stable"}}`)
	testutil.WriteFile(t, mounts, "28 1 0:25 / / rw - rootfs rootfs rw\n")
	testutil.WriteFile(t, filepath.Join(dir, "settings.json"), settings)
	cmd := exec.Command("/proc/self/exe")
	cmd.Env = []string{"NC_TEST_RUN_AGENT=1", "NODECONTROL_LAN=off",
		config.EnvSettings + "=" + filepath.Join(dir, "settings.json"),
		config.EnvStateDir + "=" + filepath.Join(dir, "state"), config.EnvRunDir + "=" + filepath.Join(dir, "r"),
		config.EnvLogDir + "=" + filepath.Join(dir, "log"), config.EnvRelease + "=" + release,
		config.EnvMountInfo + "=" + mounts, config.EnvPoolsRoot + "=" + filepath.Join(dir, "mnt")}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	a := &agentProcess{cmd: cmd, sock: filepath.Join(dir, "r", config.SocketName), dir: dir}
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		done := make(chan struct{})
		go func() { _, _ = cmd.Process.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			_ = cmd.Process.Kill()
		}
	})
	return a
}

func (a *agentProcess) report() (health.Report, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var r health.Report
	raw, err := health.Query(ctx, a.sock)
	if err == nil {
		err = json.Unmarshal(raw, &r)
	}
	return r, err
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(25 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("timed out waiting for " + what)
}

// children lists the live processes whose parent is pid.
func children(t *testing.T, pid int) []int {
	t.Helper()
	var out []int
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		child, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile(filepath.Join("/proc", e.Name(), "stat"))
		if err != nil {
			continue
		}
		// pid (comm) state ppid ...; comm may hold spaces, so cut at the last ')'.
		fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
		if len(fields) > 1 && fields[0] != "Z" && fields[1] == strconv.Itoa(pid) {
			out = append(out, child)
		}
	}
	return out
}

func alive(pid int) bool {
	stat, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return false
	}
	fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
	return len(fields) > 0 && fields[0] != "Z"
}

func (a *agentProcess) networkProcess(t *testing.T) int {
	t.Helper()
	var pid int
	eventually(t, "a running network process", func() bool {
		r, err := a.report()
		if err != nil || !strings.HasPrefix(r.NetworkProcess, "running") {
			return false
		}
		for _, c := range children(t, a.cmd.Process.Pid) {
			if raw, _ := os.ReadFile(filepath.Join("/proc", strconv.Itoa(c), "cmdline")); string(raw) == "nodecontrold\x00network\x00" {
				status, _ := os.ReadFile(filepath.Join("/proc", strconv.Itoa(c), "status"))
				if strings.Contains(string(status), "NoNewPrivs:\t1") {
					pid = c // the second start, after no_new_privs was set
				}
			}
		}
		return pid != 0
	})
	return pid
}

// The installed arrangement: two processes of the same binary. The network
// process can never regain privileges, knows nothing but its few settings,
// and holds no descriptor to a file: only the two channels, a log pipe and
// what the Go runtime opens for itself.
func TestNetworkProcessIsSeparateAndLockedDown(t *testing.T) {
	a := startAgent(t, "{}")
	pid := a.networkProcess(t)
	proc := filepath.Join("/proc", strconv.Itoa(pid))

	environ, err := os.ReadFile(filepath.Join(proc, "environ"))
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range strings.Split(strings.TrimRight(string(environ), "\x00"), "\x00") {
		if !strings.HasPrefix(v, "NODECONTROL_NETWORK=") && v != "NODECONTROL_NETWORK_LOCKED=1" {
			t.Errorf("the network process inherited %q", strings.SplitN(v, "=", 2)[0])
		}
	}
	fds, err := os.ReadDir(filepath.Join(proc, "fd"))
	if err != nil {
		t.Fatal(err)
	}
	sockets := 0
	for _, fd := range fds {
		target, err := os.Readlink(filepath.Join(proc, "fd", fd.Name()))
		if err != nil {
			continue // closed meanwhile
		}
		switch {
		case target == "/dev/null", strings.HasPrefix(target, "pipe:"), strings.HasPrefix(target, "anon_inode:"):
		case strings.HasPrefix(target, "socket:"):
			sockets++
		default:
			t.Errorf("the network process holds descriptor %s -> %s", fd.Name(), target)
		}
	}
	if sockets < 2 {
		t.Errorf("expected the two channels, found %d sockets", sockets)
	}
	if cwd, _ := os.Readlink(filepath.Join(proc, "cwd")); cwd != "/" {
		t.Errorf("working directory %q", cwd)
	}
	// Its working folder holds copies of public facts only.
	entries, err := os.ReadDir(filepath.Join(a.dir, "r-net"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() == "node.key" || e.Name() == "identity.json" {
			t.Errorf("working folder holds %s", e.Name())
		}
	}
	// The local page's data comes through it.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if raw, err := health.QueryPath(ctx, a.sock, "/discovery"); err != nil || !strings.Contains(string(raw), `"servers"`) {
		t.Fatalf("discovery state through the network process: %v %s", err, raw)
	}
}

// Killing the network process: the main process stays up and starts another.
// Killing the main process: the network process ends by itself.
func TestEitherProcessCanDie(t *testing.T) {
	a := startAgent(t, "{}")
	first := a.networkProcess(t)
	if err := syscall.Kill(first, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if _, err := a.report(); err != nil {
		t.Fatal("the main process stopped answering:", err)
	}
	var second int
	eventually(t, "a new network process", func() bool {
		if alive(first) {
			return false
		}
		second = a.networkProcess(t)
		return second != first
	})
	log, _ := os.ReadFile(filepath.Join(a.dir, "log", config.LogFileName))
	if !strings.Contains(string(log), "network process stopped; starting it again") {
		t.Errorf("the restart is not in the log:\n%s", log)
	}
	if err := a.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_, _ = a.cmd.Process.Wait()
	eventually(t, "the network process to end with the main process", func() bool { return !alive(second) })
}

// An orderly stop ends both, and the switch gives one process.
func TestStopEndsBothAndTheSwitchGivesOne(t *testing.T) {
	a := startAgent(t, "{}")
	pid := a.networkProcess(t)
	if err := a.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	state, err := a.cmd.Process.Wait()
	if err != nil || !state.Success() {
		t.Fatalf("stop: %v %v", state, err)
	}
	if alive(pid) {
		t.Fatal("the network process outlived an orderly stop")
	}

	single := startAgent(t, `{"privsep": false}`)
	eventually(t, "the single process", func() bool {
		r, err := single.report()
		return err == nil && r.Status == health.StatusOK && r.NetworkProcess == "off (single process)"
	})
	if got := children(t, single.cmd.Process.Pid); len(got) != 0 {
		t.Fatalf("\"privsep\": false still started %v", got)
	}
}

// Started by hand, the network process refuses.
func TestNetworkSubcommandRefusesByHand(t *testing.T) {
	cmd := exec.Command("/proc/self/exe", "network")
	cmd.Env = []string{}
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "started by the agent") {
		t.Fatalf("%v: %s", err, out)
	}
}
