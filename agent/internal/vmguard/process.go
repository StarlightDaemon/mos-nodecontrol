package vmguard

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Restrict process probes to a single local daemon and the precise approved
// VM. Never read a process command line, environment or descriptor contents.
const qemuProgram = "/usr/bin/qemu-system-x86_64"

func guestPIDPath(name string) string { return filepath.Join("/run/libvirt/qemu", name+".pid") }

// Always use a fixed local path, not an XML attribute. Open a path-only
// handle first so a substituted device or FIFO is never opened for I/O.
func processFile(path string) (int, error) {
	fd, err := unix.Openat2(unix.AT_FDCWD, path, &unix.OpenHow{Flags: unix.O_PATH | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS})
	if err != nil {
		return 0, err
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Size < 1 || st.Size > 24 || st.Uid != 0 || st.Mode&0022 != 0 || st.Nlink != 1 {
		return 0, ErrObservation
	}
	f, err := os.OpenFile(fmt.Sprintf("/proc/self/fd/%d", fd), os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOCTTY, 0)
	if err != nil {
		return 0, ErrObservation
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 25))
	if err != nil || int64(len(raw)) != st.Size {
		return 0, ErrObservation
	}
	x := strings.TrimSuffix(string(raw), "\n")
	n, err := strconv.Atoi(x)
	if err != nil || n <= 1 || strconv.Itoa(n) != x {
		return 0, ErrObservation
	}
	return n, nil
}

func localDaemon() (launchProcess, error) {
	var found launchProcess
	for _, name := range []string{"libvirtd", "virtqemud"} {
		pid, err := processFile("/run/" + name + ".pid")
		if errors.Is(err, unix.ENOENT) {
			continue
		}
		if err != nil || found.valid() {
			return launchProcess{}, ErrObservation
		}
		p, err := inspectDaemon(pid)
		if err != nil || p.Daemon != "/usr/sbin/"+name {
			return launchProcess{}, ErrObservation
		}
		found = p
	}
	if !found.valid() {
		return launchProcess{}, ErrObservation
	}
	return found, nil
}

func runtimeIDs(status string, uid, gid uint32) bool {
	if uid == 0 || uid >= 65534 || gid == 0 || gid >= 65534 {
		return false
	}
	for _, v := range []struct {
		name string
		id   uint32
	}{{"Uid:", uid}, {"Gid:", gid}} {
		found := false
		for _, line := range strings.Split(status, "\n") {
			if !strings.HasPrefix(line, v.name) {
				continue
			}
			fields := strings.Fields(line)
			if found || len(fields) != 5 || fields[0] != v.name {
				return false
			}
			for _, x := range fields[1:] {
				if x != strconv.FormatUint(uint64(v.id), 10) {
					return false
				}
			}
			found = true
		}
		if !found {
			return false
		}
	}
	return true
}

func processIdentity(pid int, uid, gid uint32) (uint64, error) {
	proc := "/proc/" + strconv.Itoa(pid)
	exe, err := os.Readlink(proc + "/exe")
	if err != nil || exe != qemuProgram {
		return 0, ErrObservation
	}
	installed, err := os.Lstat(qemuProgram)
	if err != nil || !installed.Mode().IsRegular() || installed.Sys().(*syscall.Stat_t).Uid != 0 || installed.Mode().Perm()&0022 != 0 {
		return 0, ErrObservation
	}
	actual, err := os.Stat(proc + "/exe")
	if err != nil || !os.SameFile(installed, actual) {
		return 0, ErrObservation
	}
	status, err := smallProcessFile(proc + "/status")
	if err != nil || !runtimeIDs(status, uid, gid) {
		return 0, ErrObservation
	}
	line, err := smallProcessFile(proc + "/stat")
	if err != nil {
		return 0, ErrObservation
	}
	since := processTicks(line, pid)
	if since == 0 {
		return 0, ErrObservation
	}
	return since, nil
}

func holdsDisk(pid int, disk *os.File) bool {
	st, err := disk.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	base := fmt.Sprintf("/proc/%d/fd", pid)
	dir, err := os.Open(base)
	if err != nil {
		return false
	}
	defer dir.Close()
	list, err := dir.ReadDir(4097)
	if err != nil || len(list) > 4096 {
		return false
	}
	for _, entry := range list {
		if !number(entry.Name(), 0, 1<<30) {
			return false
		}
		info, e := os.Stat(filepath.Join(base, entry.Name()))
		if e == nil && os.SameFile(st, info) {
			return true
		}
	}
	return false
}

// A PID file or disappearance from a process list is never an exit proof.
// The retained kernel reference is to one process, even after PID reuse.
type lifetime struct{ f *os.File }

func openLifetime(pid int) (lifetime, error) {
	if pid <= 1 {
		return lifetime{}, ErrObservation
	}
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return lifetime{}, ErrObservation
	}
	return lifetime{os.NewFile(uintptr(fd), "VM execution")}, nil
}
func (l lifetime) close() {
	if l.f != nil {
		_ = l.f.Close()
	}
}
func (l lifetime) poll(wait int) (bool, error) {
	return l.pollUsing(wait, unix.Poll)
}

func (l lifetime) pollUsing(wait int, poll func([]unix.PollFd, int) (int, error)) (bool, error) {
	if l.f == nil || wait < 0 {
		return false, ErrObservation
	}
	raw, err := l.f.SyscallConn()
	if err != nil {
		return false, ErrObservation
	}
	var revents int16
	var n int
	var e error
	err = raw.Control(func(fd uintptr) {
		// A signal interrupting poll says nothing about the process.
		// Retry on the same pinned descriptor with fresh event bits.
		// Keep a nonblocking probe nonblocking and never extend a wait.
		end := time.Now().Add(time.Duration(wait) * time.Millisecond)
		for attempt := 0; attempt < 8; attempt++ {
			p := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
			n, e = poll(p, wait)
			if e != unix.EINTR {
				revents = p[0].Revents
				return
			}
			wait = max(0, int(time.Until(end).Milliseconds()))
		}
	})
	if err != nil || e != nil || n < 0 || n > 1 || revents & ^int16(unix.POLLIN|unix.POLLHUP) != 0 {
		return false, ErrObservation
	}
	if n == 0 && revents == 0 {
		return false, nil
	}
	if n != 1 || revents == 0 {
		return false, ErrObservation
	}
	return true, nil
}
func (l lifetime) alive() bool { done, err := l.poll(0); return err == nil && !done }
func (l lifetime) exited() error {
	done, err := l.poll(0)
	if err != nil || !done {
		return ErrObservation
	}
	return nil
}
func (l lifetime) wait(ctx context.Context) error {
	for ctx.Err() == nil {
		done, err := l.poll(200)
		if err != nil {
			return err
		}
		if done {
			return ctx.Err()
		}
	}
	return ctx.Err()
}
