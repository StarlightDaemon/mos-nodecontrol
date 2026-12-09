package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// Wake-on-LAN (D-071): one magic packet to the cluster interface's IPv4
// broadcast address, port 9, from an ordinary UDP socket (no privilege).

var macText = regexp.MustCompile(`^[0-9a-f]{2}(:[0-9a-f]{2}){5}$`)

// sendMagic sends the packet. Tests replace it: they never send one.
var sendMagic = func(ctx context.Context, broadcast net.IP, mac net.HardwareAddr) error {
	packet := magicPacket(mac)
	d := net.Dialer{Control: func(_, _ string, c syscall.RawConn) error {
		var serr error
		if err := c.Control(func(fd uintptr) {
			serr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_BROADCAST, 1)
		}); err != nil {
			return err
		}
		return serr
	}}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, err := d.DialContext(ctx, "udp4", net.JoinHostPort(broadcast.String(), "9"))
	if err != nil {
		return err
	}
	defer conn.Close()
	_, err = conn.Write(packet)
	return err
}

// magicPacket is six 0xff bytes and the MAC address sixteen times.
func magicPacket(mac net.HardwareAddr) []byte {
	packet := make([]byte, 0, 102)
	for range 6 {
		packet = append(packet, 0xff)
	}
	for range 16 {
		packet = append(packet, mac...)
	}
	return packet
}

// broadcastOf finds the IPv4 broadcast address of an interface.
func broadcastOf(name string) (net.IP, error) {
	iface, err := net.InterfaceByName(name)
	if err != nil {
		return nil, err
	}
	addrs, err := iface.Addrs()
	if err != nil {
		return nil, err
	}
	for _, a := range addrs {
		n, ok := a.(*net.IPNet)
		if !ok || n.IP.To4() == nil {
			continue
		}
		ip, mask := n.IP.To4(), net.IP(n.Mask).To4()
		if mask == nil {
			continue
		}
		b := make(net.IP, 4)
		for i := range 4 {
			b[i] = ip[i] | ^mask[i]
		}
		return b, nil
	}
	return nil, errors.New("the cluster interface has no IPv4 address")
}

// wakeVia sends the packet on the named interface.
func wakeVia(ctx context.Context, iface, mac string) error {
	if !macText.MatchString(mac) {
		return errors.New("invalid MAC address")
	}
	hw, err := net.ParseMAC(mac)
	if err != nil {
		return err
	}
	if iface == "" || strings.ContainsAny(iface, "/.") {
		return errors.New("the cluster interface is not known")
	}
	b, err := broadcastOf(iface)
	if err != nil {
		return err
	}
	return sendMagic(ctx, b, hw)
}

// Wake on the in-process network side.
func (n *netSide) Wake(ctx context.Context, mac string) error {
	return wakeVia(ctx, n.overview.PrimaryInterface(), mac)
}

type wakeRequest struct {
	MAC string `json:"mac"`
}

// Wake through the network process.
func (s *splitNetwork) Wake(ctx context.Context, mac string) error {
	body, _ := json.Marshal(wakeRequest{MAC: mac})
	_, err := s.call(ctx, http.MethodPost, "/wake", body, 4096)
	return err
}

// serveWake is the network process's route for the main process.
func serveWake(side network) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req wakeRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil || !macText.MatchString(req.MAC) {
			http.Error(w, "invalid wake request", http.StatusBadRequest)
			return
		}
		if err := side.Wake(r.Context(), req.MAC); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusOK)
	}
}

// offlineFor says how long a linked server has not answered, from the
// network side's observation.
func offlineFor(nw network) func(context.Context, string) (time.Duration, bool) {
	return func(ctx context.Context, node string) (time.Duration, bool) {
		obs, err := nw.Observe(ctx)
		if err != nil {
			return 0, false
		}
		for _, o := range obs {
			if o.Peer.NodeID != node {
				continue
			}
			if o.Reachable {
				return 0, true
			}
			if o.LastSeen == nil {
				return 24 * time.Hour, true // not seen since this agent started
			}
			return time.Since(*o.LastSeen), true
		}
		return 0, false
	}
}
