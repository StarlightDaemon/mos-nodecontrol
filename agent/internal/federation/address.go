package federation

import (
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// LocalEndpoints offers only assigned private addresses, never a wildcard bind.
func LocalEndpoints() ([]string, error) {
	ifaces, e := net.Interfaces()
	if e != nil {
		return nil, e
	}
	var out []string
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, e := iface.Addrs()
		if e != nil {
			return nil, e
		}
		for _, a := range addrs {
			prefix, e := netip.ParsePrefix(a.String())
			if e == nil && prefix.Addr().IsPrivate() {
				out = append(out, netip.AddrPortFrom(prefix.Addr(), 9443).String())
			}
		}
	}
	sort.Strings(out)
	return out, nil
}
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
func SelectAddress(dir, addr, configured string) error {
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
	options, e := LocalEndpoints()
	if e != nil {
		return e
	}
	for _, option := range options {
		if addr == option {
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
	}
	return errors.New("select an assigned private LAN address")
}
