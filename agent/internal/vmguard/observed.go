package vmguard

import (
	"context"
	"errors"
	"strings"
)

var ErrObservation = errors.New("cannot verify this VM process and its approved disk")

// LocalState is consumed in memory. The two domain documents can include
// sensitive device or path information. Never serialize or log them.
type LocalState struct {
	Instance string `json:"-"`
	Inactive string `json:"-"`
	Active   string `json:"-"`
}

func (LocalState) String() string     { return "[private local VM state]" }
func (s LocalState) GoString() string { return s.String() }

// DomainReader only queries a local, read-only connection. It must prove
// stable identity and the requested state, no saved state, autostart or
// external checkpoints, and a persistent definition.
type DomainReader interface {
	ObserveVM(ctx context.Context, name, uuid string, running bool) (LocalState, error)
}

// Fully active XML can contain generated terminals. Accept only a matching
// pair of pseudoterminals after admission. Neither registration nor either
// pre-start callback accepts these generated source paths.
func observedDefinition(raw string, instance string, uid, gid uint32) (Definition, error) {
	root, err := decode(raw)
	if err != nil || root.Tag != "domain" || !root.attrs("type=kvm", "id") || !number(instance, 1, 1<<31-1) ||
		root.Attr["id"] != instance || root.one("seclabel") == nil {
		return Definition{}, ErrObservation
	}
	dev := root.one("devices")
	serial, console := dev.one("serial"), dev.one("console")
	if serial != nil || console != nil {
		if serial == nil || console == nil || !console.attrs("type=pty", "tty") {
			return Definition{}, ErrObservation
		}
		pts := console.Attr["tty"]
		n, prefix := strings.CutPrefix(pts, "/dev/pts/")
		if !prefix || !number(n, 0, 1<<24-1) || !serial.one("source").empty("path="+pts) || !console.one("source").empty("path="+pts) ||
			!removeGenerated(serial, "source") || !removeGenerated(console, "source") {
			return Definition{}, ErrObservation
		}
		delete(console.Attr, "tty")
	}
	d, _, err := parseInvocation(root, true, uid, gid)
	if err != nil {
		return Definition{}, ErrObservation
	}
	return d, nil
}

// VerifiedDefinition compares the approved guest with both definitions
// in memory. It grants no access to the disk or authority to start.
func (s LocalState) VerifiedDefinition(a Approval, gid uint32, running bool) (Definition, error) {
	d, err := Parse(s.Inactive)
	if err != nil || !d.approved(a) || d.bridge != "" {
		return Definition{}, ErrObservation
	}
	if running {
		live, e := observedDefinition(s.Active, s.Instance, a.RuntimeUID, gid)
		if e != nil || live != d {
			return Definition{}, ErrObservation
		}
	} else if s.Instance != "-" || s.Active != "" {
		return Definition{}, ErrObservation
	}
	return d, nil
}
