// Package jt1078 implements the JT/T 1078 elementary stream transport.
package jt1078

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
)

// Payload types from JT/T 1078, table 12.
const (
	PCMA = 6
	PCMU = 7
	AAC  = 19
	H264 = 98
	H265 = 99

	Audio       = 3
	Transparent = 4

	maxBody = 950
)

// Sequence modes for terminals that number distinct kinds of data differently.
const (
	SequenceShared   = "shared"   // video and audio
	SequenceSeparate = "separate" // video and audio independently
	SequenceAll      = "all"      // video, audio and transparent data
)

// Route identifies a stream on a listener. SIM is left-padded to the wire width.
type Route struct {
	SIM     string
	Channel uint8
}

// NewRoute validates the logical channel and the six or ten byte BCD SIM.
func NewRoute(sim string, channel uint8) (Route, error) {
	if channel == 0 || len(sim) == 0 || len(sim) > 20 || strings.Trim(sim, "0") == "" ||
		strings.Trim(sim, "0123456789") != "" {
		return Route{}, errors.New("expected a nonzero decimal SIM (1..20 digits) and a channel (1..255)")
	}
	width := 12
	if len(sim) > 12 {
		width = 20
	}
	return Route{strings.Repeat("0", width-len(sim)) + sim, channel}, nil
}

// URL describes a passive JT/T 1078 listener and route.
type URL struct {
	Network      string
	Address      netip.AddrPort
	SequenceMode string
	Route
}

// ParseURL parses a tcp+jt1078 or udp+jt1078 source.
func ParseURL(raw string) (*URL, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "tcp+jt1078" && u.Scheme != "udp+jt1078") ||
		u.User != nil || u.Path != "" || u.Fragment != "" {
		return nil, errors.New("invalid JT1078 URL")
	}
	addr, err := netip.ParseAddrPort(u.Host)
	if err != nil || addr.Addr().IsMulticast() || addr.Addr().Zone() != "" {
		return nil, errors.New("expected a JT1078 listener IP and port")
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil || len(q["sim"]) != 1 || len(q["channel"]) != 1 ||
		len(q["sequenceMode"]) > 1 || len(q) != 2+len(q["sequenceMode"]) {
		return nil, errors.New("expected sim and channel parameters")
	}
	mode := SequenceShared
	if q.Has("sequenceMode") {
		mode = q.Get("sequenceMode")
		switch mode {
		case SequenceShared, SequenceSeparate, SequenceAll:
		default:
			return nil, errors.New("invalid JT1078 sequenceMode")
		}
	}
	channel, err := strconv.ParseUint(q.Get("channel"), 10, 8)
	if err != nil {
		return nil, errors.New("invalid JT1078 channel")
	}
	route, err := NewRoute(q.Get("sim"), uint8(channel))
	if err != nil {
		return nil, err
	}
	return &URL{Network: u.Scheme[:3], Address: addr, Route: route, SequenceMode: mode}, nil
}

// Packet contains one JT/T 1078 fragment. Timestamp is in milliseconds.
type Packet struct {
	Route
	Sequence           uint16
	Type, PT, Fragment byte
	Timestamp          uint64
	Body               []byte
}

// WireSize includes the variable SIM, timestamp and video interval fields.
func (p *Packet) WireSize() int {
	n := 12 + len(p.SIM)/2 + len(p.Body)
	if p.Type != Transparent {
		n += 8
	}
	if p.Type < Audio {
		n += 4
	}
	return n
}

// Once the first part of a header has been read, EOF is a truncated packet.
func readRemaining(r io.Reader, b []byte) error {
	_, err := io.ReadFull(r, b)
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
}

// ReadPacket reads exactly one packet. There is no RFC 4571 length prefix.
// The SIM width belongs to the listener, it is not signaled in the header.
func ReadPacket(r io.Reader, simBytes int) (*Packet, error) {
	if simBytes != 6 && simBytes != 10 {
		return nil, errors.New("invalid SIM width")
	}
	var h [34]byte
	n := 10 + simBytes
	if _, err := io.ReadFull(r, h[:n]); err != nil {
		return nil, err
	}
	if binary.BigEndian.Uint32(h[:]) != 0x30316364 || h[4] != 0x81 {
		return nil, errors.New("invalid JT1078 header")
	}
	t, frag := h[n-1]>>4, h[n-1]&15
	if t > Transparent || frag > 3 {
		return nil, errors.New("invalid JT1078 data type or fragment")
	}
	sim := hex.EncodeToString(h[8 : n-2])
	route, err := NewRoute(sim, h[n-2])
	if err != nil {
		return nil, err
	}
	p := &Packet{Route: route, Sequence: binary.BigEndian.Uint16(h[6:]), Type: t, PT: h[5] & 127, Fragment: frag}
	end := n + 2
	if t != Transparent {
		end += 8
	}
	if t < Audio {
		end += 4
	}
	if err = readRemaining(r, h[n:end]); err != nil {
		return nil, err
	}
	if t != Transparent {
		p.Timestamp = binary.BigEndian.Uint64(h[n:])
	}
	size := binary.BigEndian.Uint16(h[end-2:])
	if size == 0 || size > maxBody {
		return nil, fmt.Errorf("invalid JT1078 payload size: %d", size)
	}
	p.Body = make([]byte, size)
	if err = readRemaining(r, p.Body); err != nil {
		return nil, err
	}
	return p, nil
}

// MarshalAudio packetizes one 8 kHz mono G.711 block for the return channel.
func (r Route) MarshalAudio(seq uint16, timestamp uint64, pt byte, samples []byte) ([]byte, error) {
	if pt != PCMA && pt != PCMU {
		return nil, errors.New("expected G.711 A-law or mu-law")
	}
	if len(samples) == 0 || len(samples) > maxBody {
		return nil, errors.New("expected 1..950 G.711 samples")
	}
	sim, err := hex.DecodeString(r.SIM)
	if err != nil || (len(sim) != 6 && len(sim) != 10) {
		return nil, errors.New("invalid JT1078 SIM")
	}
	b := []byte{0x30, 0x31, 0x63, 0x64, 0x81, 0x80 | pt}
	b = binary.BigEndian.AppendUint16(b, seq)
	b = append(b, sim...)
	b = append(b, r.Channel, Audio<<4)
	b = binary.BigEndian.AppendUint64(b, timestamp)
	b = binary.BigEndian.AppendUint16(b, uint16(len(samples)))
	return append(b, samples...), nil
}

// ErrSequenceDiscontinuity signals a gap in this decoder's sequence space.
var ErrSequenceDiscontinuity = errors.New("JT1078 sequence discontinuity")

// Decoder reassembles frames within one sequence space.
type Decoder struct {
	seen    bool
	last    uint16
	pending [2]*Packet
}

// Decode returns a complete frame, or nil until the last fragment arrives.
// A discontinuity discards incomplete frames, including across sequence wrap.
func (d *Decoder) Decode(p *Packet) (*Packet, error) {
	var err error
	if d.seen && p.Sequence != d.last+1 {
		d.pending = [2]*Packet{}
		err = ErrSequenceDiscontinuity
	}
	d.seen, d.last = true, p.Sequence
	if p.Type == Transparent {
		return nil, err
	}
	i := 0
	if p.Type == Audio {
		i = 1
	}
	prev := d.pending[i]
	d.pending[i] = nil
	if prev != nil && p.Fragment <= 1 {
		// A new frame implicitly abandons the previous one. Keep the new
		// frame so an immediately following keyframe can restore video.
		err = errors.New("incomplete JT1078 frame")
	}
	switch p.Fragment {
	case 0:
		return p, err
	case 1:
		d.pending[i] = p
	case 2, 3:
		if err != nil {
			return nil, err
		}
		if prev == nil || prev.Timestamp != p.Timestamp || prev.PT != p.PT ||
			prev.Type != p.Type || prev.Route != p.Route ||
			len(prev.Body)+len(p.Body) > h264.MaxAccessUnitSize {
			return nil, errors.New("invalid JT1078 fragment sequence or frame size")
		}
		prev.Body = append(prev.Body, p.Body...)
		if p.Fragment == 2 {
			return prev, err
		}
		d.pending[i] = prev
	}
	return nil, err
}
