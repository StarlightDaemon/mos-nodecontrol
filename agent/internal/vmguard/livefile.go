package vmguard

import (
	"os"

	"golang.org/x/sys/unix"
)

// During execution the DAC driver changes just the file owner and group.
// Match the original mount, ancestors, birth time, inode, size, link count,
// access list and the file actually held by this QEMU. The usual stopped
// inspection remains strict and never accepts a runtime-owned disk.
func (s localSystem) runningFile(d Definition, a Approval, gid uint32, pid int) (Registration, error) {
	if !d.approved(a) || gid == 0 || gid >= 65534 || pid <= 1 {
		return Registration{}, ErrObservation
	}
	root, _, pool, err := s.openPool(a.Pool)
	if err != nil {
		return Registration{}, ErrObservation
	}
	defer root.Close()
	file, o, err := heldChild(int(root.Fd()), a.RelativeDisk, false, a.Bytes)
	if err != nil {
		return Registration{}, ErrObservation
	}
	defer file.Close()
	if o.Mount != pool.Mount || !liveAccess(file, o, a.RuntimeUID, gid) || !holdsDisk(pid, file) {
		return Registration{}, ErrObservation
	}
	prior := o
	prior.UID, prior.GID = s.uid, s.gid
	current, err := s.inspectPath(d, a, true, nil, &prior)
	if err != nil {
		return Registration{}, ErrObservation
	}
	same, after, e := heldChild(int(root.Fd()), a.RelativeDisk, false, a.Bytes)
	if e != nil {
		return Registration{}, ErrObservation
	}
	defer same.Close()
	if after != o || !liveAccess(same, after, a.RuntimeUID, gid) || !holdsDisk(pid, same) {
		return Registration{}, ErrObservation
	}
	return current, nil
}

func liveAccess(f *os.File, o object, uid, gid uint32) bool {
	if o.UID != uid || o.GID != gid || o.Mode != 0660 || uid == 0 || gid == 0 {
		return false
	}
	// Security drivers can add their own private tracking attributes
	// during execution. Only compare the POSIX access rules here. After
	// shutdown the original closed list of attributes is required again.
	var acl [44]byte
	n, err := unix.Fgetxattr(int(f.Fd()), "system.posix_acl_access", acl[:])
	return err == nil && runtimeACL(acl[:n], uid, false)
}
