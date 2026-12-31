package srt

import (
	"net"
	"net/netip"
	"runtime"

	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

const maxUDPSendBatch = 64

// this is net.PacketConn with two additional methods
// that allow to get and set local IP.
type packetConn struct {
	net.PacketConn

	pc4      *ipv4.PacketConn
	pc6      *ipv6.PacketConn
	batchPC4 *ipv4.PacketConn
	batchPC6 *ipv6.PacketConn

	// listener.send holds sndMutex across writeToFrom. Cache just one
	// encoded source address, independent of the number of peers.
	source  netip.Addr
	control []byte
}

func newPacketConn(wrapped net.PacketConn) *packetConn {
	c := &packetConn{
		PacketConn: wrapped,
	}

	if runtime.GOOS == "linux" {
		if udp, ok := wrapped.(*net.UDPConn); ok {
			if addr, aok := udp.LocalAddr().(*net.UDPAddr); aok && addr.IP != nil && addr.IP.To4() != nil {
				c.batchPC4 = ipv4.NewPacketConn(wrapped)
			} else {
				c.batchPC6 = ipv6.NewPacketConn(wrapped)
				c.batchPC4 = ipv4.NewPacketConn(wrapped)
			}
		}
	}

	// A socket bound to one unicast address already fixes the source IP.
	// Wildcard and multicast sockets still need per-datagram selection.
	if addr, ok := wrapped.LocalAddr().(*net.UDPAddr); ok && (addr.IP.IsGlobalUnicast() || addr.IP.IsLoopback() || addr.IP.IsLinkLocalUnicast()) {
		return c
	}

	// Enable PKTINFO to capture the destination IP of incoming packets.
	// Both pc4 and pc6 are attempted independently: on a dual-stack AF_INET6
	// socket pc6 delivers the destination (IPv4-mapped for IPv4 packets) while
	// pc4.WriteTo is still needed to pin the IPv4 source address on replies.
	pc6 := ipv6.NewPacketConn(wrapped)
	if err := pc6.SetControlMessage(ipv6.FlagDst, true); err == nil {
		c.pc6 = pc6
	}
	pc4 := ipv4.NewPacketConn(wrapped)
	if err := pc4.SetControlMessage(ipv4.FlagDst, true); err == nil {
		c.pc4 = pc4
	}

	return c
}

func (c *packetConn) supportsBatch() bool {
	return c.batchPC4 != nil || c.batchPC6 != nil
}

func (c *packetConn) oobFor(localAddr net.Addr) []byte {
	if c.pc4 == nil && c.pc6 == nil {
		return nil
	}
	src, ok := localAddr.(*net.UDPAddr)
	if !ok || src == nil {
		return nil
	}
	return c.sourceControl(src.IP)
}

func (c *packetConn) writeBatch(msgs []ipv4.Message) {
	if len(msgs) == 0 {
		return
	}
	if c.batchPC4 != nil {
		for sent := 0; sent < len(msgs); {
			n, err := c.batchPC4.WriteBatch(msgs[sent:], 0)
			if err != nil || n == 0 {
				for _, m := range msgs[sent:] {
					if len(m.Buffers) > 0 {
						_, _ = c.WriteTo(m.Buffers[0], m.Addr)
					}
				}
				return
			}
			sent += n
		}
		return
	}
	if c.batchPC6 != nil {
		for sent := 0; sent < len(msgs); {
			n, err := c.batchPC6.WriteBatch(msgs[sent:], 0)
			if err != nil || n == 0 {
				for _, m := range msgs[sent:] {
					if len(m.Buffers) > 0 {
						_, _ = c.WriteTo(m.Buffers[0], m.Addr)
					}
				}
				return
			}
			sent += n
		}
	}
}

func (c *packetConn) readFromTo(buffer []byte) (int, net.Addr, net.IP, error) {
	switch {
	case c.pc6 != nil:
		n, cm, addr, err := c.pc6.ReadFrom(buffer)
		if cm != nil && cm.Dst != nil {
			// Normalize IPv4-mapped addresses (::ffff:x.x.x.x) to plain IPv4
			if ip4 := cm.Dst.To4(); ip4 != nil {
				return n, addr, ip4, err
			}
			return n, addr, cm.Dst, err
		}
		return n, addr, nil, err

	case c.pc4 != nil:
		n, cm, addr, err := c.pc4.ReadFrom(buffer)
		if cm != nil {
			return n, addr, cm.Dst, err
		}
		return n, addr, nil, err

	default:
		n, addr, err := c.ReadFrom(buffer)
		return n, addr, nil, err
	}
}

// sourceControl reuses the same pktinfo encoding as x/net. Include the
// address family in the key and never retain a caller-owned IP slice.
func (c *packetConn) sourceControl(ip net.IP) []byte {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok || addr.IsUnspecified() {
		return nil
	}
	addr = addr.Unmap()
	if addr == c.source {
		return c.control
	}
	switch {
	case addr.Is4() && c.pc4 != nil:
		c.control = (&ipv4.ControlMessage{Src: ip.To4()}).Marshal()
	case c.pc6 != nil:
		c.control = (&ipv6.ControlMessage{Src: ip}).Marshal()
	default:
		return nil
	}
	c.source = addr
	return c.control
}

// writeToFrom sends buffer to remoteAddr, preferring to pin the source address
// to localAddr so a multi-homed host answers from the address the peer used.
//
// Pinning is best-effort. On some platforms the ancillary-data send is rejected
// for a destination whose family differs from the socket's -- notably an IPv4
// destination on a dual-stack AF_INET6 socket on Darwin, where sendmsg returns
// EINVAL. When that happens the packet is sent unpinned rather than dropped: an
// unpinned reply reaches the peer on any single-homed host, whereas a dropped
// one strands the handshake with no error anywhere.
func (c *packetConn) writeToFrom(buffer []byte, remoteAddr net.Addr, localAddr net.Addr) error {
	src, srcOK := localAddr.(*net.UDPAddr)
	dst, dstOK := remoteAddr.(*net.UDPAddr)
	if !srcOK || src == nil || !dstOK || dst == nil || (c.pc4 == nil && c.pc6 == nil) {
		_, err := c.WriteTo(buffer, remoteAddr)
		return err
	}

	if udp, ok := c.PacketConn.(*net.UDPConn); ok && (runtime.GOOS == "linux" || runtime.GOOS == "darwin") {
		if oob := c.sourceControl(src.IP); len(oob) > 0 {
			if _, _, err := udp.WriteMsgUDP(buffer, oob, dst); err == nil {
				return nil
			}
		}
	} else if ip4 := src.IP.To4(); ip4 != nil && c.pc4 != nil {
		if _, err := c.pc4.WriteTo(buffer, &ipv4.ControlMessage{Src: ip4}, dst); err == nil {
			return nil
		}
	} else if c.pc6 != nil {
		if _, err := c.pc6.WriteTo(buffer, &ipv6.ControlMessage{Src: src.IP}, dst); err == nil {
			return nil
		}
	}

	_, err := c.WriteTo(buffer, remoteAddr)
	return err
}
