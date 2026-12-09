package privsep

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

// The test binary doubles as a confined child: with NC_TEST_CONFINE set it
// confines its own thread to that folder and reports, one word per check,
// what it could still do (OL-063).
func TestMain(m *testing.M) {
	if dir := os.Getenv("NC_TEST_CONFINE"); dir != "" {
		os.Exit(confinedChild(dir))
	}
	os.Exit(m.Run())
}

func confinedChild(dir string) int {
	runtime.LockOSThread()
	if _, _, errno := syscall.RawSyscall6(syscall.SYS_PRCTL, 38, 1, 0, 0, 0, 0); errno != 0 {
		return 3
	}
	binary, err := selfBinary()
	if err != nil {
		return 4
	}
	abi, err := confine(dir, binary)
	if err != nil {
		os.Stdout.WriteString("unconfined " + err.Error() + "\n")
		return 0
	}
	try := func(name string, ok bool) {
		w := "denied"
		if ok {
			w = "allowed"
		}
		os.Stdout.WriteString(name + "=" + w + "\n")
	}
	opens := func(path string, flags int) bool {
		fd, err := syscall.Open(path, flags|syscall.O_CLOEXEC, 0o600)
		if err == nil {
			syscall.Close(fd)
		}
		return err == nil
	}
	_ = abi
	try("write-own", opens(filepath.Join(dir, "own.txt"), syscall.O_WRONLY|syscall.O_CREAT))
	try("read-own", opens(filepath.Join(dir, "own.txt"), syscall.O_RDONLY))
	try("mkdir-own", syscall.Mkdir(filepath.Join(dir, "sub"), 0o700) == nil)
	try("read-outside", opens(os.Getenv("NC_TEST_OUTSIDE"), syscall.O_RDONLY))
	try("write-outside", opens(os.Getenv("NC_TEST_OUTSIDE")+".new", syscall.O_WRONLY|syscall.O_CREAT))
	try("list-root", opens("/", syscall.O_RDONLY|syscall.O_DIRECTORY))
	try("read-proc", opens("/proc/self/status", syscall.O_RDONLY))
	try("read-etc", opens("/etc/hostname", syscall.O_RDONLY) || opens("/etc/passwd", syscall.O_RDONLY))
	try("devnull", opens("/dev/null", syscall.O_WRONLY))
	try("probe", Confinement() != ConfinementPrefix+"none: Landlock could not be applied")
	return 0
}

// A confined network process can work in its own folder and read what the Go
// runtime needs, but cannot read or write anything else: not a pool, not the
// state folder, not the rest of the filesystem.
func TestConfinementKeepsTheNetworkProcessInItsFolder(t *testing.T) {
	if landlockABI() <= 0 {
		t.Skip("this kernel has no Landlock; the network process runs unconfined and says so")
	}
	base := t.TempDir()
	dir := filepath.Join(base, "r-net")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(base, "pool-file")
	if err := os.WriteFile(outside, []byte("state"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/proc/self/exe")
	cmd.Env = []string{"NC_TEST_CONFINE=" + dir, "NC_TEST_OUTSIDE=" + outside}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("confined child: %v %s", err, out)
	}
	got := string(out)
	if strings.HasPrefix(got, "unconfined") {
		t.Fatalf("Landlock is present but confinement failed: %s", got)
	}
	want := map[string]string{
		"write-own": "allowed", "read-own": "allowed", "mkdir-own": "allowed",
		"read-outside": "denied", "write-outside": "denied", "list-root": "denied",
		"read-proc": "allowed", "read-etc": "allowed", "devnull": "allowed", "probe": "allowed",
	}
	for k, v := range want {
		if !strings.Contains(got, k+"="+v+"\n") {
			t.Errorf("%s: want %s; child said:\n%s", k, v, got)
		}
	}
}

// The main process trusts only the fixed lines Confinement writes.
func TestValidConfinement(t *testing.T) {
	for _, ok := range []string{"landlock ABI 1", "landlock ABI 6", "none: kernel has no Landlock", "none: Landlock could not be applied"} {
		if w, valid := ValidConfinement(ConfinementPrefix + ok); !valid || w != ok {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", "landlock ABI 1", ConfinementPrefix, ConfinementPrefix + "landlock ABI 10",
		ConfinementPrefix + "landlock ABI 0", ConfinementPrefix + "none: <b>x</b>", ConfinementPrefix + "landlock ABI 1 ", "x" + ConfinementPrefix + "landlock ABI 1"} {
		if _, valid := ValidConfinement(bad); valid {
			t.Errorf("%q accepted", bad)
		}
	}
	// A process that never confined itself reports so in fixed words.
	if c := Confinement(); c != ConfinementPrefix+"none: kernel has no Landlock" && c != ConfinementPrefix+"none: Landlock could not be applied" {
		t.Errorf("unconfined test process reported %q", c)
	}
}
