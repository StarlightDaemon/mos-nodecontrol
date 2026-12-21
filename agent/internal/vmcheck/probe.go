// Package vmcheck inspects a local system libvirt connection without changing
// the MOS VM index. Its results describe prerequisites, never start authority.
package vmcheck

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	maxOutput   = 1 << 20
	maxGuests   = 256
	maxDisks    = 16
	maxNICs     = 16
	maxMachines = 256
)

var (
	ErrInventory = errors.New("VM inventory unavailable. Check the local system libvirt service in MOS.")
	ErrGuest     = errors.New("Could not verify this VM. Refresh the VM list and check the guest in MOS.")
	errOutput    = errors.New("VM observation unavailable")
	guestName    = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9_. -]{0,126}[A-Za-z0-9_.-])?$`)
	identifier   = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.+-]{0,95}$`)
	uuidPattern  = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	diskName     = regexp.MustCompile(`^(vd|sd|hd|xvd)[a-z]{1,2}$`)
)

// Probe's zero value uses only fixed local commands. Tests supply a synthetic
// platform and replies without launching a hypervisor or opening a port.
type Probe struct {
	Platform func() (kvm, socket bool)
	Run      func(context.Context, ...string) (string, error)
	RunInput func(context.Context, string, ...string) (string, error)
}

func (p Probe) platform() (bool, bool) {
	if p.Platform != nil {
		return p.Platform()
	}
	device, err := os.Stat("/dev/kvm")
	kvm := err == nil && device.Mode()&os.ModeCharDevice != 0
	for _, socket := range []string{"libvirt-sock-ro", "libvirt-sock", "virtqemud-sock-ro", "virtqemud-sock"} {
		if fi, err := os.Lstat("/run/libvirt/" + socket); err == nil && fi.Mode()&os.ModeSocket != 0 {
			return kvm, true
		}
	}
	return kvm, false
}

// Drop native diagnostics. They can include local paths or secrets and must
// never become part of a task, desktop error, or peer reply.
type limitedOutput struct{ b bytes.Buffer }

func (o *limitedOutput) Write(p []byte) (int, error) {
	if len(p) > maxOutput-o.b.Len() {
		return 0, errOutput
	}
	return o.b.Write(p)
}

func (p Probe) read(ctx context.Context, args ...string) (string, error) {
	return p.readInput(ctx, "", args...)
}

func (p Probe) readInput(ctx context.Context, input string, args ...string) (string, error) {
	if ctx.Err() != nil {
		return "", errOutput
	}
	command := append([]string{"--readonly", "--connect", "qemu:///system"}, args...)
	var text string
	if p.Run != nil || p.RunInput != nil {
		var err error
		switch {
		case input == "" && p.Run != nil:
			text, err = p.Run(ctx, command...)
		case input != "" && p.RunInput != nil:
			text, err = p.RunInput(ctx, input, command...)
		default:
			return "", errOutput
		}
		if err != nil {
			return "", errOutput
		}
	} else {
		cmd := exec.CommandContext(ctx, "/usr/bin/virsh", command...)
		cmd.Env = []string{"LC_ALL=C", "PATH=/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/nonexistent"}
		if input != "" {
			cmd.Stdin = strings.NewReader(input)
		}
		var out limitedOutput
		cmd.Stdout = &out
		cmd.Stderr = io.Discard
		cmd.WaitDelay = time.Second
		if cmd.Run() != nil {
			return "", errOutput
		}
		text = out.b.String()
	}
	if ctx.Err() != nil || len(text) > maxOutput || strings.IndexByte(text, 0) >= 0 {
		return "", errOutput
	}
	return strings.TrimRight(text, "\r\n"), nil
}

// Names deliberately rejects ambiguous output. In particular, a failed
// query, an oversized list or malformed names must not mean an empty node.
func (p Probe) Names(parent context.Context) ([]string, error) {
	if _, socket := p.platform(); !socket {
		return nil, ErrInventory
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	raw, err := p.read(ctx, "list", "--all", "--name")
	if err != nil {
		return nil, ErrInventory
	}
	if raw == "" {
		return []string{}, nil
	}
	names := strings.Split(raw, "\n")
	if len(names) > maxGuests {
		return nil, ErrInventory
	}
	slices.Sort(names)
	for i, n := range names {
		if !guestName.MatchString(n) || (i > 0 && n == names[i-1]) {
			return nil, ErrInventory
		}
	}
	return names, nil
}
