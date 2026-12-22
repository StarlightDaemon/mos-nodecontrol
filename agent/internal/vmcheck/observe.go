package vmcheck

import (
	"context"
	"strconv"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmguard"
)

// ObserveVM is a stricter local interface than the informational guest
// view. Do not infer an offline VM from an absent or failed query.
func (p Probe) ObserveVM(parent context.Context, name, id string, running bool) (vmguard.LocalState, error) {
	state := "shut off"
	if running {
		state = "running"
	}
	return p.observeVM(parent, name, id, state)
}

// ObserveIncomingVM requires a stable migration pause. A user pause,
// post-copy or an I/O fault must never qualify as an incoming replica.
// This observation alone cannot establish exclusion or authorize resume.
func (p Probe) ObserveIncomingVM(parent context.Context, name, id string) (vmguard.LocalState, error) {
	return p.observeVM(parent, name, id, "paused")
}

func (p Probe) observeVM(parent context.Context, name, id, state string) (vmguard.LocalState, error) {
	if !guestName.MatchString(name) || !uuidPattern.MatchString(id) {
		return vmguard.LocalState{}, ErrGuest
	}
	kvm, socket := p.platform()
	if !kvm || !socket {
		return vmguard.LocalState{}, ErrGuest
	}
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	info, ok := p.info(ctx, id)
	if !ok || info.name != name || info.id != id || info.persistent != "yes" || info.saved != "no" || info.autostart != "disable" && info.autostart != "no" {
		return vmguard.LocalState{}, ErrGuest
	}
	verifyPause := func() bool {
		if state != "paused" {
			return true
		}
		status, err := p.read(ctx, "domstate", id, "--reason")
		return err == nil && status == "paused (migrating)"
	}
	if info.state != state || !verifyPause() {
		return vmguard.LocalState{}, ErrGuest
	}
	active := state == "running" || state == "paused"
	if active {
		instance, err := strconv.ParseUint(info.instance, 10, 31)
		if err != nil || instance == 0 || strconv.FormatUint(instance, 10) != info.instance {
			return vmguard.LocalState{}, ErrGuest
		}
	} else if info.state != "shut off" || info.instance != "-" {
		return vmguard.LocalState{}, ErrGuest
	}
	var err error
	s := vmguard.LocalState{Instance: info.instance}
	s.Inactive, err = p.read(ctx, "dumpxml", id, "--inactive")
	if err != nil || s.Inactive == "" {
		return vmguard.LocalState{}, ErrGuest
	}
	if active {
		s.Active, err = p.read(ctx, "dumpxml", id)
		if err != nil || s.Active == "" {
			return vmguard.LocalState{}, ErrGuest
		}
	}
	for _, cmd := range []string{"snapshot-list", "checkpoint-list"} {
		if list, e := p.read(ctx, cmd, id, "--name"); e != nil || list != "" {
			return vmguard.LocalState{}, ErrGuest
		}
	}
	if after, ok := p.info(ctx, id); !ok || after != info || !verifyPause() || ctx.Err() != nil {
		return vmguard.LocalState{}, ErrGuest
	}
	return s, nil
}
