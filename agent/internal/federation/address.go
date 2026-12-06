package federation

import (
	"bufio"
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// PeerPort is the TCP peer port and the UDP discovery port.
const PeerPort = 9443

// NetInterface is the part of a network interface the agent reasons about.
type NetInterface struct {
	Name     string
	Index    int
	Prefixes []netip.Prefix
}

// Network reads the host's interfaces and IPv4 routes. Tests replace it so
// they never depend on the machine's real addresses.
type Network struct {
	Interfaces func() ([]NetInterface, error)
	RoutePath  string
	// Save stores the chosen cluster address; nil writes the file in the
	// state directory. The network process asks the main process instead.
	Save func(dir, addr string) error
}

func (n Network) save(dir, addr string) error {
	if n.Save != nil {
		return n.Save(dir, addr)
	}
	return writeAddress(dir, addr)
}

// System is the real host network.
var System = Network{Interfaces: systemInterfaces, RoutePath: "/proc/net/route"}

func systemInterfaces() ([]NetInterface, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var out []NetInterface
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			return nil, err
		}
		n := NetInterface{Name: iface.Name, Index: iface.Index}
		for _, a := range addrs {
			if p, err := netip.ParsePrefix(a.String()); err == nil {
				n.Prefixes = append(n.Prefixes, netip.PrefixFrom(p.Addr().Unmap(), p.Bits()))
			}
		}
		out = append(out, n)
	}
	return out, nil
}

// Container, virtual-machine and overlay interfaces never carry the address
// other MOS servers should use.
var internalInterfaces = []string{"docker", "br-", "veth", "lxcbr", "virbr", "cni", "flannel", "tailscale", "wg", "zt"}

func internalInterface(name string) bool {
	for _, prefix := range internalInterfaces {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

func (n Network) candidates() ([]NetInterface, error) {
	all, err := n.Interfaces()
	if err != nil {
		return nil, err
	}
	var out []NetInterface
	for _, iface := range all {
		if !internalInterface(iface.Name) {
			out = append(out, iface)
		}
	}
	return out, nil
}

// Endpoints offers only assigned private addresses on real LAN interfaces,
// never a wildcard bind.
func (n Network) Endpoints() ([]string, error) {
	ifaces, err := n.candidates()
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, iface := range ifaces {
		for _, p := range iface.Prefixes {
			if p.Addr().IsPrivate() {
				out = append(out, netip.AddrPortFrom(p.Addr(), PeerPort).String())
			}
		}
	}
	sort.Strings(out)
	return out, nil
}

// Subnet returns the interface and on-link prefix that hold addr.
func (n Network) Subnet(addr netip.Addr) (NetInterface, netip.Prefix, error) {
	ifaces, err := n.candidates()
	if err != nil {
		return NetInterface{}, netip.Prefix{}, err
	}
	for _, iface := range ifaces {
		for _, p := range iface.Prefixes {
			if p.Addr() == addr {
				return iface, p.Masked(), nil
			}
		}
	}
	return NetInterface{}, netip.Prefix{}, errors.New("cluster address is not assigned to a LAN interface")
}

// DefaultEndpoint returns the one sensible cluster address: the single private
// IPv4 address on the interface holding the lowest-metric IPv4 default route.
// It returns "" when there is no such route or the answer is ambiguous.
func (n Network) DefaultEndpoint() (string, error) {
	f, err := os.Open(n.RoutePath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	best, name, tie := uint64(0), "", false
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		// Iface Destination Gateway Flags RefCnt Use Metric Mask ...
		fields := strings.Fields(sc.Text())
		if len(fields) < 8 || fields[1] != "00000000" || fields[7] != "00000000" {
			continue
		}
		flags, err := strconv.ParseUint(fields[3], 16, 32)
		if err != nil || flags&1 == 0 { // RTF_UP
			continue
		}
		metric, err := strconv.ParseUint(fields[6], 10, 32)
		if err != nil {
			continue
		}
		switch {
		case name == "" || metric < best:
			best, name, tie = metric, fields[0], false
		case metric == best && fields[0] != name:
			tie = true
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	if name == "" || tie || internalInterface(name) {
		return "", nil
	}
	ifaces, err := n.candidates()
	if err != nil {
		return "", err
	}
	var found []netip.Addr
	for _, iface := range ifaces {
		if iface.Name != name {
			continue
		}
		for _, p := range iface.Prefixes {
			if p.Addr().Is4() && p.Addr().IsPrivate() {
				found = append(found, p.Addr())
			}
		}
	}
	if len(found) != 1 {
		return "", nil
	}
	return netip.AddrPortFrom(found[0], PeerPort).String(), nil
}

// LocalEndpoints lists the addresses an administrator may choose from.
func LocalEndpoints() ([]string, error) { return System.Endpoints() }

func ListenAddress(dir, configured string) string {
	data, e := os.ReadFile(filepath.Join(dir, "peer-address"))
	if e == nil {
		return strings.TrimSpace(string(data))
	}
	if !errors.Is(e, os.ErrNotExist) {
		return ""
	}
	return configured
}

func writeAddress(dir, addr string) error {
	f, e := os.CreateTemp(dir, ".address-")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if _, e = f.WriteString(addr); e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e != nil {
		return e
	}
	if ce != nil {
		return ce
	}
	return os.Rename(f.Name(), filepath.Join(dir, "peer-address"))
}

// AutoSelect saves the default cluster address when none was chosen yet and
// exactly one sensible answer exists. While the node has no peers it also
// replaces a saved address that is no longer assigned to this server (a new
// DHCP lease, a replaced network card) when there is one clear new answer.
// It reports the address it saved, or "".
func (n Network) AutoSelect(dir, configured string) (string, error) {
	saved, err := os.ReadFile(filepath.Join(dir, "peer-address"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err != nil && configured != "" {
		return "", nil
	}
	if err == nil {
		peers, e := Peers(dir)
		if e != nil || len(peers) != 0 {
			return "", e
		}
		assigned, e := n.Endpoints()
		if e != nil || slices.Contains(assigned, strings.TrimSpace(string(saved))) {
			return "", e
		}
	}
	addr, err := n.DefaultEndpoint()
	if err != nil || addr == "" {
		return "", err
	}
	return addr, n.save(dir, addr)
}

// Lost reports whether a paired server's saved cluster address is no longer
// assigned to it. It costs one interface listing.
func (n Network) Lost(dir string) (bool, error) {
	saved, err := os.ReadFile(filepath.Join(dir, "peer-address"))
	if err != nil {
		return false, nil
	}
	assigned, err := n.Endpoints()
	return err == nil && !slices.Contains(assigned, strings.TrimSpace(string(saved))), err
}

// Follow replaces the saved cluster address of a paired server when the
// server no longer has it (a new DHCP lease) and exactly one sensible new
// answer exists. The paired servers are then told (TellEndpoint). It reports
// the address it saved, or "". A server without peers is AutoSelect's work.
func (n Network) Follow(dir string) (string, error) {
	saved, err := os.ReadFile(filepath.Join(dir, "peer-address"))
	if err != nil {
		return "", nil
	}
	assigned, err := n.Endpoints()
	if err != nil || slices.Contains(assigned, strings.TrimSpace(string(saved))) {
		return "", err
	}
	if peers, err := Peers(dir); err != nil || len(peers) == 0 {
		return "", err
	}
	addr, err := n.DefaultEndpoint()
	if err != nil || addr == "" || !slices.Contains(assigned, addr) {
		return "", err
	}
	return addr, n.save(dir, addr)
}

func SelectAddress(dir, addr, configured string) error {
	return System.SelectAddress(dir, addr, configured)
}

func (n Network) SelectAddress(dir, addr, configured string) error {
	current := ListenAddress(dir, configured)
	if current == addr && LANEndpoint(addr) == nil {
		return nil
	}
	peers, e := Peers(dir)
	if e != nil {
		return e
	}
	if len(peers) != 0 {
		return errors.New("remove existing peer links before changing the node address")
	}
	options, e := n.Endpoints()
	if e != nil {
		return e
	}
	for _, option := range options {
		if addr == option {
			return n.save(dir, addr)
		}
	}
	return errors.New("select an assigned private LAN address")
}
