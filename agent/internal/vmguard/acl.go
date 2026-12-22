package vmguard

import (
	"encoding/binary"

	"golang.org/x/sys/unix"
)

// Linux system.posix_acl_access, little endian version 2. Only the owner,
// one local runtime UID, an empty owning group, the exact mask and empty
// other permissions are accepted. No named group or inherited default ACL.
func accessList(uid uint32, directory bool) [44]byte {
	if directory {
		return namedAccess(uid, 7, 1)
	}
	return namedAccess(uid, 6, 6)
}

func namedAccess(uid uint32, owner, user uint16) [44]byte {
	return maskedAccess(uid, owner, user, user)
}

func maskedAccess(uid uint32, owner, user, mask uint16) [44]byte {
	const (
		aclUserObject  = 1
		aclUser        = 2
		aclGroupObject = 4
		aclMask        = 16
		aclOther       = 32
		undefined      = ^uint32(0)
	)
	want := []struct {
		tag, access uint16
		id          uint32
	}{
		{aclUserObject, owner, undefined}, {aclUser, user, uid}, {aclGroupObject, 0, undefined}, {aclMask, mask, undefined}, {aclOther, 0, undefined},
	}
	var encoded [44]byte
	binary.LittleEndian.PutUint32(encoded[:], 2)
	data := encoded[4:]
	for _, v := range want {
		binary.LittleEndian.PutUint16(data, v.tag)
		binary.LittleEndian.PutUint16(data[2:], v.access)
		binary.LittleEndian.PutUint32(data[4:], v.id)
		data = data[8:]
	}
	return encoded
}

func runtimeACL(data []byte, uid uint32, directory bool) bool {
	return uid > 0 && uid < 65534 && len(data) == 44 && [44]byte(data) == accessList(uid, directory)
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
