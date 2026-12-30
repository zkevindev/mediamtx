package main

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

var (
	be       = binary.BigEndian
	errFrame = errors.New("invalid JT808 frame")
)

const maxFragments = 256

type message struct {
	id, serial   uint16
	sim          string // BCD digits, including header padding
	total, index uint16
	body         []byte
}

func (m message) encode() []byte {
	attr := uint16(len(m.body))
	if len(m.sim) == 20 {
		attr |= 0x4000
	}
	if m.total != 0 {
		attr |= 0x2000
	}
	b := be.AppendUint16(nil, m.id)
	b = be.AppendUint16(b, attr)
	if len(m.sim) == 20 {
		b = append(b, 1)
	}
	sim, _ := hex.DecodeString(m.sim)
	b = append(b, sim...)
	b = be.AppendUint16(b, m.serial)
	if m.total != 0 {
		b = be.AppendUint16(b, m.total)
		b = be.AppendUint16(b, m.index)
	}
	b = append(b, m.body...)
	var sum byte
	for _, v := range b {
		sum ^= v
	}
	out := []byte{0x7e}
	for _, v := range append(b, sum) {
		switch v {
		case 0x7d, 0x7e:
			out = append(out, 0x7d, v-0x7c)
		default:
			out = append(out, v)
		}
	}
	return append(out, 0x7e)
}

// Consume through the next delimiter even on bad escapes, length or parity.
// A frame has at most 1023 payload, 21 header and one checksum byte.
func readMessage(rd *bufio.Reader) (message, error) {
	var m message
	for {
		v, err := rd.ReadByte()
		if err != nil {
			return m, err
		}
		if v == 0x7e {
			break
		}
	}
	var b []byte
	var sum byte
	var escaped, invalid bool
	for {
		v, err := rd.ReadByte()
		if err != nil {
			return m, err
		}
		if v == 0x7e {
			if len(b) == 0 && !escaped && !invalid {
				continue
			}
			break
		}
		if invalid || len(b) >= 1045 {
			invalid = true
			continue
		}
		if escaped {
			if v != 1 && v != 2 {
				invalid = true
				continue
			}
			v += 0x7c
			escaped = false
		} else if v == 0x7d {
			escaped = true
			continue
		}
		sum ^= v
		b = append(b, v)
	}
	if invalid || escaped || sum != 0 || len(b) < 13 {
		return m, errFrame
	}
	m.id = be.Uint16(b)
	attr := be.Uint16(b[2:])
	if attr&0x9c00 != 0 {
		return m, errFrame
	}
	offset, width := 4, 6
	if attr&0x4000 != 0 {
		if len(b) < 18 || b[4] != 1 {
			return m, errFrame
		}
		offset, width = 5, 10
	}
	m.sim = hex.EncodeToString(b[offset : offset+width])
	if strings.Trim(m.sim, "0123456789") != "" || strings.Trim(m.sim, "0") == "" {
		return m, errFrame
	}
	offset += width
	m.serial = be.Uint16(b[offset:])
	offset += 2
	if attr&0x2000 != 0 {
		if len(b) < offset+5 {
			return m, errFrame
		}
		m.total, m.index = be.Uint16(b[offset:]), be.Uint16(b[offset+2:])
		if m.total == 0 || m.total > maxFragments || m.index == 0 || m.index > m.total {
			return m, errFrame
		}
		offset += 4
	}
	if len(b) != offset+int(attr&1023)+1 {
		return m, errFrame
	}
	m.body = b[offset : len(b)-1]
	return m, nil
}

func bcdTime(t time.Time) []byte {
	b, _ := hex.DecodeString(t.Format("060102150405"))
	return b
}

type mediaRequest struct {
	transport             string
	sequenceMode          string
	port                  uint16
	record                bool
	channel, kind, stream byte
	start, end            time.Time
}

// Both 0x9101 and 0x9201 have separate TCP and UDP ports. Only advertise
// the bound transport, using the actual port returned by MediaMTX.
func (r mediaRequest) command(ip string, port uint16) (uint16, []byte) {
	b := append([]byte{byte(len(ip))}, ip...)
	if r.transport == "udp" {
		b = be.AppendUint16(append(b, 0, 0), port)
	} else {
		b = append(be.AppendUint16(b, port), 0, 0)
	}
	b = append(b, r.channel, r.kind, r.stream)
	if r.start.IsZero() {
		return 0x9101, b
	}
	b = append(b, 0, 0, 0)
	b = append(b, bcdTime(r.start)...)
	return 0x9201, append(b, bcdTime(r.end)...)
}
