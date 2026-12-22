package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"golang.org/x/sys/unix"
)

func pipes(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close(); w.Close() })
	return r, w
}

func inputLine(t *testing.T, line string) *os.File {
	t.Helper()
	r, w := pipes(t)
	if _, err := io.WriteString(w, line); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestMonitorReadyAndExit(t *testing.T) {
	for _, mode := range []string{"complete", "disconnect", "absent", "full", "no confirmation", "early failure", "late failure"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			out, writer := pipes(t)
			switch mode {
			case "disconnect":
				out.Close()
			case "absent":
				writer = nil
			case "full":
				fd := int(writer.Fd())
				if err := unix.SetNonblock(fd, true); err != nil {
					t.Fatal(err)
				}
				for {
					_, err := unix.Write(fd, make([]byte, 4096))
					if err == unix.EAGAIN {
						break
					}
					if err != nil {
						t.Fatal(err)
					}
				}
			}
			name := "G9_." + strings.Repeat("v", 122) + "-"
			calls := 0
			var diagnostic bytes.Buffer
			watch := func(c context.Context, n string, ready func()) error {
				calls++
				if c != ctx || n != name {
					t.Fatal("wrong local request")
				}
				private := errors.New("private path and guest")
				if mode == "early failure" {
					return private
				}
				if mode == "no confirmation" {
					return nil
				}
				ready()
				if mode == "late failure" {
					return private
				}
				return nil
			}
			code := run(ctx, true, nil, inputLine(t, name+"\n"), writer, &diagnostic, watch)
			if calls != 1 || ctx.Err() != nil {
				t.Fatal("observer did not finish independently", calls)
			}
			want, diag, status := 0, "", "watching\nexit recorded\n"
			if mode == "no confirmation" || strings.HasSuffix(mode, "failure") {
				want, diag, status = 1, failure+"\n", ""
				if mode == "late failure" {
					status = "watching\n"
				}
			}
			if code != want || diagnostic.String() != diag {
				t.Fatal("unexpected exit status or unsafe error", code)
			}
			if mode == "absent" || mode == "disconnect" || mode == "full" {
				return
			}
			writer.Close()
			got, err := io.ReadAll(out)
			if err != nil || string(got) != status {
				t.Fatal("unexpected receipt", err)
			}
		})
	}
}

func TestMonitorRejectsRequestsBeforeObservation(t *testing.T) {
	bad := func(ctx context.Context, privileged bool, args []string, input *os.File) {
		t.Helper()
		var diagnostic bytes.Buffer
		code := run(ctx, privileged, args, input, nil, &diagnostic, func(context.Context, string, func()) error {
			t.Fatal("unexpected request")
			return nil
		})
		if code != 1 || diagnostic.String() != failure+"\n" {
			t.Fatal("missing fixed refusal")
		}
	}
	ctx := t.Context()
	for _, line := range []string{"", "\n", "orbit", "orbit\r\n", "..\n", "-option\n", "one\ntwo\n", "a\n\n", "a\nb", "/path\n", "guest x\n", "a\x00b\n", "naïve\n", strings.Repeat("a", 128) + "\n", strings.Repeat("a", 600)} {
		bad(ctx, true, nil, inputLine(t, line))
	}
	bad(ctx, true, nil, nil)
	bad(ctx, false, nil, inputLine(t, "orbit\n"))
	bad(ctx, true, []string{"private"}, inputLine(t, "orbit\n"))
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	bad(canceled, true, nil, inputLine(t, "orbit\n"))
	dir, err := os.Open(".")
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	bad(ctx, true, nil, dir)
	r := inputLine(t, "orbit\n")
	if err := r.Chmod(0666); err != nil {
		t.Fatal(err)
	}
	bad(ctx, true, nil, r)
	path := testutil.TempDir(t) + "/input"
	if err := unix.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	fifo, err := os.OpenFile(path, os.O_RDWR|unix.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer fifo.Close()
	if _, err := fifo.WriteString("orbit\n"); err != nil {
		t.Fatal(err)
	}
	bad(ctx, true, nil, fifo)
}

// A broken standard output pipe can kill a process even if it ignores
// the error returned by Write. Run the same signal setup on descriptor 1.
func TestMonitorWithClosedStandardOutput(t *testing.T) {
	if os.Getenv("NC_TEST_WATCH_CHILD") == "1" {
		os.Exit(serve(true, nil, func(ctx context.Context, name string, ready func()) error {
			if name != "orbit" {
				return errors.New("wrong test name")
			}
			ready()
			return ctx.Err()
		}))
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, exe, "-test.run=^TestMonitorWithClosedStandardOutput$")
	child.Env = []string{"NC_TEST_WATCH_CHILD=1", "NODECONTROL_LAN=off", "GORACE=atexit_sleep_ms=0"}
	child.Stdin = inputLine(t, "orbit\n")
	reader, writer := pipes(t)
	reader.Close()
	child.Stdout = writer
	if err := child.Run(); err != nil {
		t.Fatal("lost observer after status reader closed", err)
	}
}

func TestMonitorRequiresEOFWithinDeadline(t *testing.T) {
	for _, part := range []string{"", "orbit", "orbit\n"} {
		input, w := pipes(t)
		if _, err := io.WriteString(w, part); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
		_, ok := request(ctx, input)
		if ok || !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.Fatal("partial or unbounded request")
		}
		cancel()
	}
}
