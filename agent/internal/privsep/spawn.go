package privsep

import (
	"bufio"
	"errors"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
)

// The network process is this same program, started again with one argument.
// It is always started through /proc/self/exe, so it is the very binary that
// is running even if the file on disk has been replaced by an update.
const (
	selfExe = "/proc/self/exe"
	// Subcommand is the argument that selects the network process.
	Subcommand = "network"
	// EnvSpec carries the network process's few settings as JSON. Its
	// environment holds nothing else.
	EnvSpec = "NODECONTROL_NETWORK"
	// envLocked marks the second start, after no_new_privs was set.
	envLocked = "NODECONTROL_NETWORK_LOCKED"
	// HelperFD and ServeFD are where the two channels arrive.
	HelperFD = 3
	ServeFD  = 4
)

// Attributes returns how the network process is started: as owner's user and
// group with an empty supplementary group list. With a nil owner (the agent
// was not started as root) the user is not changed.
func Attributes(owner *Owner) *syscall.SysProcAttr {
	if owner == nil {
		return &syscall.SysProcAttr{}
	}
	return &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(owner.UID), Gid: uint32(owner.GID), Groups: []uint32{}}}
}

// Command prepares the network process. helper and serve are its ends of the
// two channels; they are the only descriptors it inherits besides /dev/null
// on standard input and output and a pipe on standard error.
func Command(spec string, owner *Owner, helper, serve *os.File, stderr io.Writer) *exec.Cmd {
	cmd := exec.Command(selfExe, Subcommand)
	cmd.Args[0] = "nodecontrold"
	cmd.Env = []string{EnvSpec + "=" + spec}
	cmd.Dir = "/"
	cmd.Stderr = stderr
	cmd.ExtraFiles = []*os.File{helper, serve}
	cmd.SysProcAttr = Attributes(owner)
	return cmd
}

// NoNewPrivs reports whether the calling process has no_new_privs set.
func NoNewPrivs() (bool, error) { return noNewPrivs("/proc/self/status") }

func noNewPrivs(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	for s := bufio.NewScanner(f); s.Scan(); {
		if v, ok := strings.CutPrefix(s.Text(), "NoNewPrivs:"); ok {
			return strings.TrimSpace(v) == "1", nil
		}
	}
	return false, errors.New("privsep: no NoNewPrivs line in " + path)
}

// LockDown makes sure the network process can never gain privileges through
// a set-user-ID program. The flag is set per thread and kept across exec, so
// the first start sets it on one thread and starts the program again from
// that thread; the second start finds it set for the whole process. It
// returns only when the flag is set, or with an error.
//
// Before it starts again it also confines itself to its own folder dir with
// Landlock where the kernel has it (OL-063, D-053): the restriction is made on
// the thread that calls exec, so the restarted program and all its threads
// carry it. Where Landlock is missing or refuses, it starts again unconfined;
// the restarted process reports which (Confinement).
func LockDown(dir string) error {
	set, err := NoNewPrivs()
	if err != nil {
		return err
	}
	if os.Getenv(envLocked) != "" {
		if !set {
			return errors.New("privsep: no_new_privs could not be set")
		}
		return nil
	}
	runtime.LockOSThread()
	const prSetNoNewPrivs = 38
	if _, _, errno := syscall.RawSyscall6(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0, 0, 0, 0); errno != 0 {
		return errno
	}
	if binary, err := selfBinary(); err == nil && dir != "" {
		_, _ = confine(dir, binary) // the restarted process reports the outcome
	}
	return syscall.Exec(selfExe, os.Args, append(os.Environ(), envLocked+"=1"))
}

// Links opens the two channels a network process was started with.
func Links() (helper, serve *Link, err error) {
	if helper, err = NewLink(os.NewFile(HelperFD, "privsep-helper")); err != nil {
		return nil, nil, err
	}
	if serve, err = NewLink(os.NewFile(ServeFD, "privsep-serve")); err != nil {
		helper.Close()
		return nil, nil, err
	}
	return helper, serve, nil
}
