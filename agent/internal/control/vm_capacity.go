package control

import (
	"context"
	"math"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/hostprep"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmcheck"
)

// Use MemAvailable rather than adding caches or including swap. Both
// fields must come from the same bounded read. Zero is a known result.
func availableVMMemory(data []byte) *uint64 {
	var total, available *uint64
	for _, line := range strings.Split(string(data), "\n") {
		key, value, found := strings.Cut(line, ":")
		if !found || key != "MemAvailable" && key != "MemTotal" {
			continue
		}
		fields := strings.Fields(value)
		if len(fields) != 2 || fields[1] != "kB" {
			return nil
		}
		kib, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil || kib > math.MaxUint64>>10 || strconv.FormatUint(kib, 10) != fields[0] {
			return nil
		}
		field := &available
		if key == "MemTotal" {
			field = &total
		}
		if *field != nil {
			return nil
		}
		*field = &kib
	}
	if total == nil || *total == 0 || available == nil || *available > *total {
		return nil
	}
	mib := *available >> 10
	return &mib
}

// No guest information is needed here. Report only whole MiB to an
// authorized inventory peer. Missing storage never implies a zero-size
// guest or a safe alternative location.
func (s *Service) vmAvailable(ctx context.Context) vmcheck.Available {
	h := s.hooks()
	var a vmcheck.Available
	if ctx.Err() != nil {
		return a
	}
	if s.plan == nil || h.proc != "" {
		if raw, err := readSmall(filepath.Join(s.root(h.proc, "/proc"), "meminfo"), 1<<20); err == nil {
			a.MemoryMiB = availableVMMemory(raw)
		}
	}
	pool := s.Config.PoolMountPath()
	measure := hostprep.PoolAvailableMiB
	if h.vmSpace != nil {
		measure = h.vmSpace
	}
	if pool != "" && ctx.Err() == nil {
		if free, err := measure(s.Config.MountInfoPath, pool); err == nil && free <= math.MaxUint64>>20 {
			a.PoolMiB = &free
		}
	}
	if ctx.Err() != nil {
		return vmcheck.Available{}
	}
	return a
}
