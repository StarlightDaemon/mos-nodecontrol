package vmguard

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// The boot catalog pins a dedicated VM ledger on the same ext4 mount
// as the disks. Resolve every component before accepting an operation.
// Keep the final directory open through all ledger file operations.
type vault struct {
	dir        *os.File
	pin        string
	protection ProtectedRoot
}

func (v vault) path() string {
	// Lstat of the final dot checks the directory itself. All child lookups
	// are relative to the held descriptor, including atomic replacements.
	return fmt.Sprintf("/proc/self/fd/%d/.", v.dir.Fd())
}

func privateObject(f *os.File, o object, s localSystem, mode uint16) bool {
	if o.Mode != mode || o.UID != s.uid || o.GID != s.gid {
		return false
	}
	n, err := unix.Flistxattr(int(f.Fd()), nil)
	return err == nil && n == 0
}

// trustedBase is fixed to /mnt outside isolated tests. Pool and Anchor
// are single components and never derived from a hook's domain XML.
func (s localSystem) openVault(c catalog, trustedBase string) (vault, error) {
	if !c.layoutOK() {
		return vault{}, ErrLaunch
	}
	pool := filepath.Join(trustedBase, c.Pool)
	mount, line, root, err := s.openPool(pool)
	if err != nil {
		return vault{}, ErrLaunch
	}
	defer mount.Close()
	fd := int(mount.Fd())
	if !accessOK(fd, root.Mode, c.RuntimeUID, true, false) || !s.storageOK(pool, mount, c.Encrypted) {
		return vault{}, ErrLaunch
	}
	var protected ProtectedRoot
	if c.Protection != "" {
		protected, err = s.checkRoot(mount, line, root, ProtectedRoot{name: c.Anchor, uid: c.PoolUID, gid: c.PoolGID}, c.RuntimeUID)
		if err != nil || protected.binding() != c.Protection {
			return vault{}, ErrLaunch
		}
	} else if root.UID != s.uid || root.GID != s.gid {
		return vault{}, ErrLaunch
	}
	top, anchor, err := heldChild(fd, c.Anchor, true, 0)
	if err != nil {
		return vault{}, ErrLaunch
	}
	defer top.Close()
	topFD := int(top.Fd())
	if anchor.Mount != root.Mount || anchor.UID != s.uid || anchor.GID != s.gid ||
		!accessOK(topFD, anchor.Mode, c.RuntimeUID, true, c.Protection != "") ||
		c.Protection != "" && (protected.folder != anchor || !s.locked(topFD)) {
		return vault{}, ErrLaunch
	}
	f, obj, err := heldChild(topFD, "authority", true, 0)
	if err != nil {
		return vault{}, ErrLaunch
	}
	if obj.Mount != root.Mount || !privateObject(f, obj, s, 0700) {
		f.Close()
		return vault{}, ErrLaunch
	}
	data, _ := json.Marshal(struct {
		Protocol, Node, Mount, Anchor string
		Root, Directory, Authority    object
		Encrypted                     bool `json:",omitempty"`
	}{"nodecontrol/vm-ledger/1", c.Node, line, c.Anchor, root, anchor, obj, c.Encrypted})
	digest := sha256.Sum256(data)
	pin := hex.EncodeToString(digest[:])
	if c.Authority != "" && pin != c.Authority {
		f.Close()
		return vault{}, ErrLaunch
	}
	return vault{f, pin, protected}, nil
}
