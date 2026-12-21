package vmguard

import (
	"encoding/binary"

	"golang.org/x/sys/unix"
)

// Linux system.posix_acl_access, little endian version 2. Only the owner,
// one local runtime UID, an empty owning group, the exact mask and empty
// other permissions are accepted. No named group or inherited default ACL.
func runtimeACL(data []byte, uid uint32, directory bool) bool {
	const (
		aclUserObject  = 1
		aclUser        = 2
		aclGroupObject = 4
		aclMask        = 16
		aclOther       = 32
		undefined      = ^uint32(0)
	)
	if uid == 0 || uid == undefined || len(data) != 4+5*8 || binary.LittleEndian.Uint32(data) != 2 {
		return false
	}
	user, owner := uint16(6), uint16(6)
	if directory {
		user, owner = 1, 7
	}
	want := []struct {
		tag, access uint16
		id          uint32
	}{
		{aclUserObject, owner, undefined}, {aclUser, user, uid}, {aclGroupObject, 0, undefined}, {aclMask, user, undefined}, {aclOther, 0, undefined},
	}
	data = data[4:]
	for _, v := range want {
		if binary.LittleEndian.Uint16(data) != v.tag || binary.LittleEndian.Uint16(data[2:]) != v.access ||
			binary.LittleEndian.Uint32(data[4:]) != v.id {
			return false
		}
		data = data[8:]
	}
	return true
}

func accessOK(fd int, mode uint16, uid uint32, directory, dedicated bool) bool {
	var names [256]byte
	n, err := unix.Flistxattr(fd, names[:])
	if err != nil {
		return false
	}
	if directory && !dedicated {
		// Ancestors must permit traversal but no group or other writes.
		return n == 0 && (mode == 0755 || mode == 0711)
	}
	if string(names[:n]) != "system.posix_acl_access\x00" {
		return false
	}
	if (directory && mode != 0710) || (!directory && mode != 0660) {
		return false
	}
	var acl [44]byte
	n, err = unix.Fgetxattr(fd, "system.posix_acl_access", acl[:])
	return err == nil && runtimeACL(acl[:n], uid, directory)
}
