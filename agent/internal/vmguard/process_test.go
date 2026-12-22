package vmguard

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"golang.org/x/sys/unix"
)

func TestProcessLifetimePinsOneRunningChild(t *testing.T) {
	// A real child with a known file descriptor. No hypervisor or signals.
	path := filepath.Join(testutil.TempDir(t), "temporary")
	disk, err := os.Create(path)
	must(t, err)
	defer disk.Close()
	other, err := os.Create(path + ".other")
	must(t, err)
	defer other.Close()
	input, release, err := os.Pipe()
	must(t, err)
	defer input.Close()
	child := exec.Command("/bin/sh", "-c", "read -r word || exit 0")
	child.Stdin = input
	child.ExtraFiles = []*os.File{disk}
	must(t, child.Start())
	waited := false
	defer func() {
		release.Close()
		if !waited {
			child.Wait()
		}
	}()
	handle, err := openLifetime(child.Process.Pid)
	must(t, err)
	defer handle.close()
	if !handle.alive() || handle.exited() == nil || !holdsDisk(child.Process.Pid, disk) || holdsDisk(child.Process.Pid, other) {
		t.Fatal("child lifetime or file identity")
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if !errors.Is(handle.wait(cancelled), context.Canceled) || handle.exited() == nil {
		t.Fatal("cancelled observation cleared the process")
	}
	must(t, release.Close())
	ctx, stop := context.WithTimeout(t.Context(), 3*time.Second)
	defer stop()
	must(t, handle.wait(ctx))
	must(t, handle.exited())
	must(t, child.Wait())
	waited = true
	if handle.alive() {
		t.Fatal("reaped process alive")
	}
	must(t, handle.exited())
	handle.close()
	if handle.alive() || handle.exited() == nil || (lifetime{}).exited() == nil {
		t.Fatal("closed handle proved exit")
	}
}

func TestProcessLifetimeInterruptedPoll(t *testing.T) {
	handle, err := openLifetime(os.Getpid())
	must(t, err)
	defer handle.close()
	for _, wait := range []int{0, 200} {
		for _, end := range []bool{false, true} {
			calls, original := 0, int32(-1)
			done, err := handle.pollUsing(wait, func(p []unix.PollFd, ms int) (int, error) {
				calls++
				if len(p) != 1 || p[0].Events != unix.POLLIN || p[0].Revents != 0 || ms < 0 || ms > wait {
					t.Fatal("invalid poll after interruption")
				}
				if calls == 1 {
					original = p[0].Fd
					p[0].Revents = unix.POLLIN
					return -1, unix.EINTR
				}
				if p[0].Fd != original {
					t.Fatal("changed process handle")
				}
				if end {
					p[0].Revents = unix.POLLIN
					return 1, nil
				}
				return 0, nil
			})
			if err != nil || calls != 2 || done != end {
				t.Fatal("interruption replaced the actual process observation", wait, end, calls, err)
			}
		}
	}
	for _, failure := range []error{unix.EBADF, unix.EINTR} {
		calls := 0
		done, err := handle.pollUsing(0, func(p []unix.PollFd, ms int) (int, error) {
			calls++
			if calls > 8 {
				t.Fatal("unbounded signal retry")
			}
			return -1, failure
		})
		if done || err != ErrObservation || calls < 1 || (failure == unix.EBADF && calls != 1) {
			t.Fatal("failed poll supplied evidence")
		}
	}
}

func TestProcessMetadataRejectsAmbiguity(t *testing.T) {
	s := "Name:\tqemu\nUid:\t61001 61001 61001 61001\nGid:\t61002 61002 61002 61002\n"
	if !runtimeIDs(s, 61001, 61002) || runtimeIDs(s, 61002, 61001) || runtimeIDs(s+s, 61001, 61002) || runtimeIDs(strings.Replace(s, "61001", "0", 1), 61001, 61002) {
		t.Fatal("runtime identity")
	}
	dir := testutil.TempDir(t)
	p := filepath.Join(dir, "pid")
	must(t, os.WriteFile(p, []byte("42\n"), 0600))
	if _, err := processFile(p); os.Geteuid() != 0 && err == nil {
		t.Fatal("untrusted process file")
	}
	must(t, os.Symlink(p, p+".link"))
	must(t, unix.Mkfifo(p+".fifo", 0600))
	for _, x := range []string{p + ".link", p + ".fifo", dir, p + ".missing"} {
		if _, err := processFile(x); err == nil {
			t.Fatal("substitution")
		}
	}
}
