package control

import (
	"context"
	"errors"
	"strconv"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmguard"
)

// The local read-only storage check takes one optional directory name.
// The pool, both accounts and the system libvirt connection are fixed
// locally. Never return an identifier, path, native error or approval.
type vmStorageQuery struct {
	Folder string `json:"folder"`
}
type vmStorageResult struct {
	Status string `json:"status"`
}

var errVMFolder = errors.New("enter one existing VM folder name or leave it empty to check the selected pool")

func (s *Service) vmIdentity(ctx context.Context, name string) (uint32, uint32, bool) {
	if name != "mos" && name != "libvirt-qemu" {
		return 0, 0, false
	}
	var ids [2]uint32
	for i, flag := range []string{"-u", "-g"} {
		raw, e := s.nativeRead(ctx, "/usr/bin/id", flag, name)
		n, err := strconv.ParseUint(raw, 10, 32)
		if e != nil || err != nil || n == 0 || n >= 65534 || strconv.FormatUint(n, 10) != raw || ctx.Err() != nil {
			return 0, 0, false
		}
		ids[i] = uint32(n)
	}
	return ids[0], ids[1], true
}

func (s *Service) vmStorage(ctx context.Context, q *vmStorageQuery) (vmStorageResult, error) {
	if q == nil || len(q.Folder) > 128 || (q.Folder != "" && !poolName.MatchString(q.Folder)) ||
		q.Folder == "lxc" || q.Folder == "docker" || q.Folder == "nodecontrol-apps" {
		return vmStorageResult{}, errVMFolder
	}
	pool := s.Config.PoolMountPath()
	if pool == "" || ctx.Err() != nil {
		return vmStorageResult{"unknown"}, nil
	}
	uid, gid, ok := s.vmIdentity(ctx, "mos")
	if !ok {
		return vmStorageResult{"unknown"}, nil
	}
	needs, inspect := vmguard.NeedsProtection, inspectVMFolder
	if h := s.hooks().vmPool; h != nil {
		needs, inspect = h.needs, h.inspect
	}
	protected, err := needs(pool, uid, gid)
	if err != nil || ctx.Err() != nil {
		return vmStorageResult{"unknown"}, nil
	}
	if !protected {
		if q.Folder != "" {
			return vmStorageResult{"wrong-policy"}, nil
		}
		return vmStorageResult{"root-owned"}, nil
	}
	if q.Folder == "" {
		return vmStorageResult{"protection-required"}, nil
	}
	runtime, group, ok := s.vmIdentity(ctx, "libvirt-qemu")
	if !ok || runtime == uid || !s.vm.RuntimeMatches(ctx, runtime, group) {
		return vmStorageResult{"runtime-unknown"}, nil
	}
	if !inspect(pool, q.Folder, uid, gid, runtime) || ctx.Err() != nil {
		return vmStorageResult{"unverified-folder"}, nil
	}
	return vmStorageResult{"verified-folder"}, nil
}

func inspectVMFolder(pool, folder string, uid, gid, runtime uint32) bool {
	root, err := vmguard.InspectProtectedRoot(pool, folder, uid, gid, runtime)
	return err == nil && root != (vmguard.ProtectedRoot{})
}

type vmPoolProbes struct {
	needs   func(string, uint32, uint32) (bool, error)
	inspect func(string, string, uint32, uint32, uint32) bool
}
