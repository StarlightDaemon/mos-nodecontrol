// Command nodecontrol-vmwatch is an uninstalled local qualification tool.
// It has no enrollment, start, stop, release or migration operation.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"regexp"
	"runtime"
	"syscall"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmcheck"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmguard"
	"golang.org/x/sys/unix"
)

const failure = "VM exit unconfirmed. Keep the start restriction in place."

var oneName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,126}\n$`)

func main() {
	os.Exit(serve(os.Geteuid() == 0, os.Args[1:], func(ctx context.Context, name string, ready func()) error {
		return vmguard.WatchExitReady(ctx, vmcheck.Probe{}, name, ready)
	}))
}

func serve(privileged bool, args []string, watch observer) int {
	// A caller closing its status pipe must not discard the process handle.
	signal.Ignore(syscall.SIGPIPE)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return run(ctx, privileged, args, os.Stdin, os.Stdout, os.Stderr, watch)
}

type observer func(context.Context, string, func()) error

func run(ctx context.Context, privileged bool, args []string, input, output *os.File, diagnostic io.Writer, watch observer) int {
	if privileged && len(args) == 0 && watch != nil {
		if name, ok := request(ctx, input); ok {
			ready := false
			err := watch(ctx, name, func() {
				ready = true
				report(output, "watching\n")
			})
			if err == nil && ready {
				report(output, "exit recorded\n")
				return 0
			}
		}
	}
	fmt.Fprintln(diagnostic, failure)
	return 1
}

func privatePipe(fd int) bool {
	var st unix.Stat_t
	var fs unix.Statfs_t
	return unix.Fstat(fd, &st) == nil && st.Mode == unix.S_IFIFO|0600 && st.Uid == uint32(os.Geteuid()) &&
		unix.Fstatfs(fd, &fs) == nil && fs.Type == unix.PIPEFS_MAGIC && unix.SetNonblock(fd, true) == nil
}

// Status is advisory. Never hold up exit recording for a slow or absent
// reader. The launcher supplies dedicated anonymous pipes in each direction.
func report(output *os.File, message string) {
	if output == nil {
		return
	}
	defer runtime.KeepAlive(output)
	fd := int(output.Fd())
	if privatePipe(fd) {
		_, _ = unix.Write(fd, []byte(message))
	}
}

// Require one complete ASCII name in a private pipe. Do not put guest
// names in arguments or environment variables. Bound both input and time
// even if a launcher vanishes before writing the terminating newline.
func request(parent context.Context, input *os.File) (string, bool) {
	if input == nil || parent == nil || parent.Err() != nil {
		return "", false
	}
	defer runtime.KeepAlive(input)
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	fd := int(input.Fd())
	if !privatePipe(fd) {
		return "", false
	}
	var buf [129]byte
	n := 0
	for n < len(buf) && ctx.Err() == nil {
		p := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		count, err := unix.Poll(p, 100)
		if err == unix.EINTR || err == nil && count == 0 {
			continue
		}
		if err != nil || count != 1 || p[0].Revents == 0 || p[0].Revents & ^int16(unix.POLLIN|unix.POLLHUP) != 0 {
			return "", false
		}
		got, err := unix.Read(fd, buf[n:])
		if err == unix.EINTR || err == unix.EAGAIN {
			continue
		}
		if err != nil || got < 0 {
			return "", false
		}
		if got == 0 {
			if ctx.Err() != nil || !oneName.Match(buf[:n]) {
				return "", false
			}
			return string(buf[:n-1]), true
		}
		n += got
	}
	return "", false
}
