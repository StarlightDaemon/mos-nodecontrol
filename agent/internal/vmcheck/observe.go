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
	if running {
		instance, err := strconv.ParseUint(info.instance, 10, 31)
		if info.state != "running" || err != nil || instance == 0 || strconv.FormatUint(instance, 10) != info.instance {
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
	if running {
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
	if after, ok := p.info(ctx, id); !ok || after != info || ctx.Err() != nil {
		return vmguard.LocalState{}, ErrGuest
	}
	return s, nil
}
