package federation

import (
	"errors"
	"net"
	"net/netip"

	"golang.org/x/sys/unix"
)

// udpConn is the real discovery transport: one socket joined to the group on
// the cluster interface for receiving, and one bound to the cluster address
// for sending, so the source address of every packet is the announced one.
type udpConn struct {
	recv, send *net.UDPConn
}

func openMulticast(iface NetInterface, local netip.Addr) (PacketConn, error) {
	if !local.Is4() {
		return nil, errors.New("discovery needs an IPv4 cluster address")
	}
	ni, err := net.InterfaceByIndex(iface.Index)
	if err != nil {
		return nil, err
	}
	recv, err := net.ListenMulticastUDP("udp4", ni, &net.UDPAddr{IP: GroupAddress.AsSlice(), Port: PeerPort})
	if err != nil {
		return nil, err
	}
	send, err := net.ListenUDP("udp4", &net.UDPAddr{IP: local.AsSlice()})
	if err != nil {
		recv.Close()
		return nil, err
	}
	raw, err := send.SyscallConn()
	if err == nil {
		var opt error
		err = raw.Control(func(fd uintptr) {
			// Stay on this LAN segment: chosen interface, TTL 1, no local echo.
			opt = unix.SetsockoptInet4Addr(int(fd), unix.IPPROTO_IP, unix.IP_MULTICAST_IF, local.As4())
			if opt == nil {
				opt = unix.SetsockoptInt(int(fd), unix.IPPROTO_IP, unix.IP_MULTICAST_TTL, 1)
			}
			if opt == nil {
				opt = unix.SetsockoptInt(int(fd), unix.IPPROTO_IP, unix.IP_MULTICAST_LOOP, 0)
			}
		})
		if err == nil {
			err = opt
		}
	}
	if err != nil {
		recv.Close()
		send.Close()
		return nil, err
	}
	return &udpConn{recv, send}, nil
}

func (c *udpConn) Receive(buf []byte) (int, netip.Addr, error) {
	n, from, err := c.recv.ReadFromUDPAddrPort(buf)
	return n, from.Addr().Unmap(), err
}

func (c *udpConn) Send(packet []byte) error {
	_, err := c.send.WriteToUDPAddrPort(packet, netip.AddrPortFrom(GroupAddress, PeerPort))
	return err
}

func (c *udpConn) Close() error {
	err := c.recv.Close()
	if e := c.send.Close(); err == nil {
		err = e
	}
	return err
}
