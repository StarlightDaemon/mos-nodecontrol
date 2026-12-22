// Package dockercheck compares a local MOS template with a standalone
// Docker container. It only reports prerequisites. It never launches,
// pulls, stops, modifies or exports a container.
package dockercheck

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"

	"golang.org/x/sys/unix"
)

const (
	limit     = 1 << 20
	templates = "/boot/config/system/docker/templates/"
	index     = "/var/lib/docker/mos/containers"
)

var (
	ErrUnavailable = errors.New("Could not verify the local Docker container. Refresh the workload list and check Docker on this server.")
	namePattern    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
	fullID         = regexp.MustCompile(`^[0-9a-f]{64}$`)
	imageID        = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

type Probe struct {
	Run   func(context.Context, ...string) (string, error)
	Read  func(string) ([]byte, error)
	binds func(context.Context, string, []string) mos.BindStorage
}

type output struct{ b bytes.Buffer }

func (o *output) Write(b []byte) (int, error) {
	if len(b) > limit-o.b.Len() {
		return 0, ErrUnavailable
	}
	return o.b.Write(b)
}

func (p Probe) read(ctx context.Context, args ...string) (string, error) {
	if ctx.Err() != nil {
		return "", ErrUnavailable
	}
	args = append([]string{"--config=/nonexistent", "--host=unix:///run/docker.sock"}, args...)
	var text string
	if p.Run != nil {
		v, err := p.Run(ctx, args...)
		if err != nil {
			return "", ErrUnavailable
		}
		text = v
	} else {
		cmd := exec.CommandContext(ctx, "/usr/bin/docker", args...)
		cmd.Env = []string{"HOME=/nonexistent", "PATH=/usr/bin:/bin", "LC_ALL=C"}
		var out output
		cmd.Stdout = &out
		cmd.Stderr = io.Discard
		cmd.WaitDelay = time.Second
		if cmd.Run() != nil {
			return "", ErrUnavailable
		}
		text = out.b.String()
	}
	if ctx.Err() != nil || len(text) > limit || strings.IndexByte(text, 0) >= 0 {
		return "", ErrUnavailable
	}
	return strings.TrimRight(text, "\r\n"), nil
}

// Paths are restricted to two MOS data files. Reject links, special
// files, redirected ancestors and oversized reads. Never follow paths
// from a template or inspect data, credentials or environment files.
func (p Probe) localFile(path string) ([]byte, error) {
	if path != index {
		name, ok := strings.CutPrefix(path, templates)
		base, ext := strings.CutSuffix(name, ".json")
		if !ok || !ext || !namePattern.MatchString(base) {
			return nil, ErrUnavailable
		}
	}
	if p.Read != nil {
		data, err := p.Read(path)
		if err != nil || len(data) == 0 || len(data) > limit {
			return nil, ErrUnavailable
		}
		return data, nil
	}
	fd, err := unix.Openat2(unix.AT_FDCWD, path, &unix.OpenHow{Flags: unix.O_PATH | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS})
	if err != nil {
		return nil, ErrUnavailable
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || st.Size < 1 || st.Size > limit {
		return nil, ErrUnavailable
	}
	f, err := os.OpenFile(fmt.Sprintf("/proc/self/fd/%d", fd), os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOCTTY, 0)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) != st.Size {
		return nil, ErrUnavailable
	}
	return data, nil
}
