// Package hostprep describes one local host change. It accepts neither a
// workload grant nor a peer request. Callers obtain hardware facts locally.
package hostprep

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

type Operation string

const (
	Bridge         Operation = "tagged-bridge"
	UntaggedBridge Operation = "untagged-bridge"
	Mount          Operation = "mount-pool"
	Create         Operation = "new-pool"
)

func (op Operation) IsBridge() bool {
	return op == Bridge || op == UntaggedBridge
}

var (
	ErrRequest  = errors.New("choose one local host operation and check its fields")
	portName    = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,14}$`)
	bridgeName  = regexp.MustCompile(`^br[A-Za-z0-9_-]{1,13}$`)
	segmentName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	poolName    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,31}$`)
	blockName   = regexp.MustCompile(`^((sd|vd|xvd)[a-z]{1,3}|nvme[0-9]{1,3}n[1-9][0-9]{0,2})$`)
	wwn         = regexp.MustCompile(`^0x([0-9a-f]{16}|[0-9a-f]{32})$`)
)

// Request is entered on the affected server. Advice in a move plan can
// describe required resources but cannot select a port, bridge or disk.
type Request struct {
	Operation Operation `json:"operation"`
	Network   *Network  `json:"network,omitempty"`
	Pool      *Pool     `json:"pool,omitempty"`
}

type Network struct {
	Segment string `json:"segment"`
	Port    string `json:"port"`
	Bridge  string `json:"bridge"`
	VLAN    int    `json:"vlan"`
	MTU     int    `json:"mtu"`
}

type Pool struct {
	Name        string `json:"name"`
	Disk        string `json:"disk"`
	RequiredMiB uint64 `json:"required_mib"`
}

func (n Network) Tagged() string { return n.Port + "." + strconv.Itoa(n.VLAN) }

func (r Request) Valid() bool {
	switch r.Operation {
	case Bridge, UntaggedBridge:
		n := r.Network
		return r.Pool == nil && n != nil && segmentName.MatchString(n.Segment) &&
			portName.MatchString(n.Port) && n.Port != "lo" && bridgeName.MatchString(n.Bridge) &&
			n.Port != n.Bridge && n.MTU >= 576 && n.MTU <= 9000 &&
			(r.Operation == UntaggedBridge && n.VLAN == 0 ||
				r.Operation == Bridge && n.VLAN >= 1 && n.VLAN <= 4094 && len(n.Tagged()) <= 15)
	case Mount, Create:
		p := r.Pool
		return r.Network == nil && p != nil && poolName.MatchString(p.Name) &&
			blockName.MatchString(p.Disk) && p.RequiredMiB > 0 && p.RequiredMiB <= 1<<40
	}
	return false
}

// Facts never come from the browser. A zero value is unknown, never spare.
// The native provider must check persistent settings and live assignments.
// Kernel observations on their own can only produce a preview.
type Facts struct {
	Node, Boot                          string
	Revision                            string // digest of native settings, roles, identities and live topology
	Complete, Idle, IndependentRecovery bool
	Link                                *Link
	Disk                                *Disk
}

type Link struct {
	Name, MAC                                    string
	Index, MTU                                   int
	Physical, Up, Carrier, Unassigned, NamesFree bool
	// Includes management, storage, migration, cluster and workload traffic.
	UnusedByHost, SwitchVerified, RollbackBeforeRestart bool
	saved                                               savedPort
}

type Disk struct {
	Name, WWN, Filesystem, UUID                              string
	Device, Registration                                     string
	Partition                                                *Partition
	Mounted                                                  *MountedPool `json:"-"`
	atPool                                                   bool
	poolMounts                                               int
	Bytes                                                    uint64
	Whole, Writable, Fixed, Unmounted, NoChildren, NoHolders bool
	Unique, Local, UnusedByHost, PathFree                    bool
	RegisteredPool                                           string
	RegistrationMatches, NameFree, BlankVerified, Disposable bool
}

// A pool on a partition is still selected by the whole disk. Only a
// single verified GPT partition can supply its data filesystem. Keep
// identifiers and kernel device numbers out of the public preview.
type Partition struct {
	Name, Device, TableID, ID string
	Bytes                     uint64
}

func firstPartition(name string) string {
	if strings.HasPrefix(name, "nvme") {
		return name + "p1"
	}
	return name + "1"
}

func (d *Disk) validVolume() bool {
	p := d.Partition
	if p == nil {
		return d.NoChildren && validDevice(d.Device)
	}
	return !d.NoChildren && firstPartition(d.Name) == p.Name &&
		canonicalID(p.TableID) && canonicalID(p.ID) && p.TableID != p.ID && p.ID != d.UUID && p.TableID != d.UUID &&
		p.Device != d.Device && validDevice(p.Device) && validDevice(d.Device) && p.Bytes > 0 && p.Bytes < d.Bytes
}

func (d *Disk) registered(p Pool) bool {
	return d.RegistrationMatches && validDigest(d.Registration) && d.RegisteredPool == p.Name &&
		d.Filesystem == "ext4" && canonicalID(d.UUID) && !d.BlankVerified && !d.Disposable && !d.NameFree
}

// Preview is sent only to the local administrator. Local identity is
// necessary for physical review, but never appears in the move task,
// activity feed, copied report or durable operation receipt.
type Preview struct {
	Request      Request `json:"request"`
	Identity     string  `json:"identity,omitempty"`
	Before       string  `json:"before"`
	After        string  `json:"after"`
	Impact       string  `json:"impact"`
	Recovery     string  `json:"recovery"`
	Irreversible bool    `json:"irreversible"`
	Blocked      string  `json:"blocked,omitempty"`
	NoChange     bool    `json:"no_change,omitempty"`
}

func canonicalID(s string) bool {
	id, err := uuid.Parse(s)
	return err == nil && id != uuid.Nil && id.String() == s
}

func validDigest(s string) bool {
	b, err := hex.DecodeString(s)
	return len(s) == 64 && err == nil && hex.EncodeToString(b) == s && strings.Trim(s, "0") != ""
}

func validMAC(s string) bool {
	m, err := net.ParseMAC(s)
	return err == nil && len(m) == 6 && m.String() == s && m[0]&1 == 0 && s != "00:00:00:00:00:00"
}

func validWWN(s string) bool {
	return wwn.MatchString(s) && strings.Trim(s[2:], "0") != "" && strings.Trim(s[2:], "f") != ""
}

// Evaluate returns at most one proposal. A blocked preview has no proof.
// Explicit, finite messages keep native errors and untrusted text private.
func Evaluate(r Request, f Facts) (Preview, string, error) {
	if !r.Valid() {
		return Preview{}, "", ErrRequest
	}
	v := Preview{Request: r, Before: "Unverified"}
	if r.Network != nil {
		v.Blocked = v.network(*r.Network, f.Link)
	} else {
		v.Blocked = v.storage(*r.Pool, f.Disk)
	}
	if v.NoChange {
		// A measurement is useful even on a preview-only installation.
		// Never turn an existing mount into authorization to submit.
		return v, "", nil
	}
	if v.Blocked == "" {
		switch {
		case !f.Complete || !validDigest(f.Revision) || !canonicalID(f.Node) || !canonicalID(f.Boot):
			v.Blocked = "Persistent MOS settings and live assignments must both be verified before a host change."
		case !f.Idle:
			v.Blocked = "Finish pending host changes, workload tasks and transfers first."
		case !f.IndependentRecovery:
			v.Blocked = "Verify independent recovery access and a recovery plan first."
		}
	}
	if v.Blocked != "" {
		return v, "", nil
	}
	raw, err := json.Marshal(struct {
		View  Preview
		Facts Facts
	}{v, f})
	if err != nil {
		return Preview{}, "", ErrRequest
	}
	d := sha256.Sum256(raw)
	return v, hex.EncodeToString(d[:]), nil
}

func (v *Preview) network(n Network, l *Link) string {
	if n.VLAN == 0 {
		v.After = fmt.Sprintf("Create %s for %s with MTU %d. Attach %s as its only untagged port. Leave both without host addresses, DHCP or routes.", n.Bridge, n.Segment, n.MTU, n.Port)
	} else {
		v.After = fmt.Sprintf("Create %s on %s and attach it to %s for %s with MTU %d. Leave host addresses and routes unchanged.", n.Tagged(), n.Port, n.Bridge, n.Segment, n.MTU)
	}
	v.Impact = "MOS can restart networking and change web access or LXC defaults. Management, peer and storage connections can drop. No workload will move."
	v.Recovery = "Arm rollback before restarting networking. Confirm only after independent checks of access, peers, storage and the intended segment. Otherwise restore the previous configuration."
	switch {
	case l == nil || l.Name != n.Port || !validMAC(l.MAC) || l.Index <= 0 || l.MTU < 576 || l.MTU > 65535:
		return "Verify the selected port and its hardware identity on this server."
	}
	v.Identity = l.MAC
	v.Before = fmt.Sprintf("Port %s has MTU %d.", n.Port, l.MTU)
	if reason := v.savedPort(n, l); reason != "" {
		return reason
	}
	switch {
	case !l.Physical || !l.Up || !l.Carrier || l.MTU < n.MTU:
		return "Use a connected physical Ethernet port with enough MTU."
	case !l.Unassigned:
		return "This port has an assignment or its addresses, routes and attachments could not be ruled out."
	case !l.NamesFree:
		if n.VLAN == 0 {
			return "The bridge name is already in use or could not be checked."
		}
		return "The tagged interface or bridge name is already in use or could not be checked."
	case !l.UnusedByHost:
		return "Verify a spare port outside management, storage, migration and workload paths in MOS."
	case !l.SwitchVerified:
		if n.VLAN == 0 {
			return "Verify the untagged network and MTU on the switch before changing this server."
		}
		return "Verify the requested VLAN and MTU on the switch before changing this server."
	case !l.RollbackBeforeRestart:
		return "Automatic rollback must be armed before networking restarts."
	}
	return ""
}

func (v *Preview) storage(p Pool, d *Disk) string {
	v.Irreversible = v.Request.Operation == Create
	v.After = fmt.Sprintf("Mount the existing single-device ext4 pool %s on this server. Check at least %d MiB free.", p.Name, p.RequiredMiB)
	v.Impact = "Mounting may replay the filesystem journal and change pool directory ownership. No workload will move."
	v.Recovery = "Inspect the MOS registration and actual mount before retrying. Do not format the disk."
	if v.Irreversible {
		v.After = fmt.Sprintf("Initialize %s as a new single-device ext4 pool named %s. Check at least %d MiB free.", p.Disk, p.Name, p.RequiredMiB)
		v.Impact = "Initialization can erase the entire disk. It requires a second confirmation naming its exact identity. No workload will move."
		v.Recovery = "Formatting cannot be undone. Check the disk, MOS registration and mount after an interruption. Never retry initialization automatically."
	}
	if d != nil && d.Name == p.Disk && d.poolMounts > 0 && (v.Irreversible || d.Mounted == nil || d.poolMounts > 1 || !validWWN(d.WWN)) {
		v.Before = "The selected disk already has a filesystem mounted at the requested pool."
		if d.poolMounts > 1 {
			v.Before += fmt.Sprintf(" The filesystem has %d mount points.", d.poolMounts)
		}
		if d.registered(p) {
			v.Before += " The filesystem identity matches the saved MOS pool."
		} else if !v.Irreversible {
			v.Before += " The saved MOS registration could not be verified."
		}
		v.After = "Leave the existing mount and its users unchanged."
		v.Impact = "No storage operation or workload move is approved."
		v.Recovery = "Review the existing pool and its users in MOS. Do not unmount it to clear this warning."
		if d.poolMounts > 1 {
			if !validWWN(d.WWN) {
				return "The filesystem has additional mounts and the disk has no verified worldwide name. Host changes are blocked."
			}
			return "The filesystem has additional mounts. Host changes are blocked."
		}
		if !validWWN(d.WWN) {
			return "The disk has no verified worldwide name. Host changes are blocked."
		}
		return "The disk is in use. Verify the existing pool and available space in MOS."
	}
	if d == nil || d.Name != p.Disk || d.Bytes == 0 || !validWWN(d.WWN) {
		return "Verify the selected whole disk and its stable worldwide name on this server."
	}
	v.Identity = d.WWN
	v.Before = fmt.Sprintf("Disk %s has %d MiB of raw capacity.", p.Disk, d.Bytes>>20)
	capacity := d.Bytes
	if !v.Irreversible && d.validVolume() && d.Partition != nil {
		capacity = d.Partition.Bytes
		v.Before += fmt.Sprintf(" Its only GPT partition has %d MiB.", capacity>>20)
	}
	if !v.Irreversible && d.registered(p) && d.validVolume() {
		v.Before += " The filesystem identity matches the saved MOS pool."
	}
	if !v.Irreversible && d.atPool && !d.Unmounted && d.Mounted != nil && d.Mounted.target != "" && d.Mounted.target == MountTarget(v.Request, d) {
		v.Before += fmt.Sprintf(" The registered pool is already mounted read-write with %d MiB available.", d.Mounted.FreeMiB())
		v.After = "Leave the mounted pool unchanged."
		v.Impact = "This check does not reserve space or move a workload."
		v.Recovery = "Refresh the workload placement check before using this pool."
		if d.Mounted.FreeMiB() < p.RequiredMiB {
			return "The mounted pool has less free space than requested."
		}
		v.NoChange = true
		return ""
	}
	switch {
	case !d.Whole || !d.Fixed || !d.Writable || !d.Unmounted || !d.NoHolders || d.Mounted != nil || d.atPool:
		return "Use a fixed writable disk without mounts or dependent devices."
	case v.Irreversible && (!d.NoChildren || d.Partition != nil):
		return "Creation requires a whole disk without partitions or a partition table."
	case !v.Irreversible && !d.validVolume():
		return "Mount only a whole-disk filesystem or the sole verified GPT partition."
	case capacity>>20 < p.RequiredMiB:
		return "The selected storage is smaller than the requested free space."
	case !v.Irreversible && !d.registered(p):
		return "Verify the saved single-device ext4 pool and its unique filesystem identity in MOS. Encryption or shared mount propagation needs separate review."
	case !d.Unique || !d.Local || !d.UnusedByHost || !d.PathFree:
		return "Rule out shared, boot, system, occupied or ambiguous devices and conflicting mount paths in MOS."
	case v.Irreversible:
		if !d.Disposable || !d.BlankVerified || !d.NameFree || d.Filesystem != "" || d.UUID != "" || d.RegisteredPool != "" || d.RegistrationMatches || d.Registration != "" {
			return "Creation requires an explicitly designated disposable blank disk, verified empty signatures and an unused pool name."
		}
	}
	return ""
}
