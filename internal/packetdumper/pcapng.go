package packetdumper

import (
	"bufio"
	"encoding/binary"
	"io"
	"net"
	"time"
)

// The dumper only emits synthetic Ethernet/IPv6 frames on one interface.
// Keep protocol dissectors and their lookup tables out of the server binary.
type captureWriter struct {
	*bufio.Writer
	frame []byte
}

func newCaptureWriter(dst io.Writer) (*captureWriter, error) {
	// Little-endian Section Header (unknown section size), then Interface
	// Description with Ethernet link type, unlimited snaplen and if_tsresol=9.
	header := []byte{
		0x0a, 0x0d, 0x0d, 0x0a, 28, 0, 0, 0, 0x4d, 0x3c, 0x2b, 0x1a, 1, 0, 0, 0,
		255, 255, 255, 255, 255, 255, 255, 255, 28, 0, 0, 0,
		1, 0, 0, 0, 32, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0,
		9, 0, 1, 0, 9, 0, 0, 0, 0, 0, 0, 0, 32, 0, 0, 0,
	}
	if n, err := dst.Write(header); err != nil {
		return nil, err
	} else if n != len(header) {
		return nil, io.ErrShortWrite
	}
	return &captureWriter{Writer: bufio.NewWriter(dst)}, nil
}

type tcpHeader struct {
	Seq, Ack      uint32
	Window        uint16
	SYN, ACK, PSH bool
}

// transportChecksum covers the IPv6 pseudo-header and the transport segment.
// Both inputs start on even offsets. A trailing odd byte is the high byte.
func transportChecksum(ip []byte) uint16 {
	sum := uint32(len(ip)-40) + uint32(ip[6])
	b := ip[8:]
	for len(b) >= 2 {
		sum += uint32(binary.BigEndian.Uint16(b))
		b = b[2:]
	}
	if len(b) != 0 {
		sum += uint32(b[0]) << 8
	}
	for sum > 0xffff {
		sum = sum>>16 + sum&0xffff
	}
	return ^uint16(sum)
}

// A nil TCP header selects UDP. A single writer goroutine owns the scratch
// buffer. The queue has already copied the application bytes.
func (w *captureWriter) packet(ts time.Time, src, dst net.IP, sport, dport int, tcp *tcpHeader, data []byte) {
	const frameStart = 28 // Enhanced Packet Block header
	headerLen := 8
	if tcp != nil {
		headerLen = 20
	}
	if len(data) > 65535-headerLen {
		return // IPv6 payload length cannot represent a jumbogram here.
	}
	length := 14 + 40 + headerLen + len(data)
	blockLen := frameStart + (length+3)&^3 + 4
	if cap(w.frame) < blockLen {
		w.frame = make([]byte, blockLen)
	}
	buf := w.frame[:blockLen]
	clear(buf[:frameStart+14+40+headerLen])
	clear(buf[frameStart+length:])
	le := binary.LittleEndian
	le.PutUint32(buf, 6)
	le.PutUint32(buf[4:], uint32(blockLen))
	stamp := uint64(ts.UnixNano())
	le.PutUint32(buf[12:], uint32(stamp>>32))
	le.PutUint32(buf[16:], uint32(stamp))
	le.PutUint32(buf[20:], uint32(length))
	le.PutUint32(buf[24:], uint32(length))
	le.PutUint32(buf[blockLen-4:], uint32(blockLen))
	be := binary.BigEndian
	be.PutUint16(buf[frameStart+12:], 0x86dd)
	ip := buf[frameStart+14 : frameStart+length]
	ip[0], ip[7] = 0x60, 64
	be.PutUint16(ip[4:], uint16(len(ip)-40))
	copy(ip[8:24], src.To16())
	copy(ip[24:40], dst.To16())
	segment := ip[40:]
	be.PutUint16(segment, uint16(sport))
	be.PutUint16(segment[2:], uint16(dport))
	copy(segment[headerLen:], data)
	if tcp == nil {
		ip[6] = 17
		be.PutUint16(segment[4:], uint16(len(segment)))
		sum := transportChecksum(ip)
		if sum == 0 {
			sum = 0xffff
		}
		be.PutUint16(segment[6:], sum)
	} else {
		ip[6] = 6
		be.PutUint32(segment[4:], tcp.Seq)
		be.PutUint32(segment[8:], tcp.Ack)
		segment[12] = 5 << 4
		if tcp.SYN {
			segment[13] |= 2
		}
		if tcp.PSH {
			segment[13] |= 8
		}
		if tcp.ACK {
			segment[13] |= 16
		}
		be.PutUint16(segment[14:], tcp.Window)
		be.PutUint16(segment[16:], transportChecksum(ip))
	}
	w.Write(buf) //nolint:errcheck
}
