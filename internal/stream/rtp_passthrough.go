package stream

import (
	"bytes"

	"github.com/pion/rtp"

	"github.com/bluenviron/mediamtx/internal/unit"
)

// Collect at most one bounded access unit. Only retain packet references
// while a reader can use them. The decoder remains authoritative for loss,
// malformed NALUs, Annex B normalization and parameter set insertion.
func (ssf *subStreamFormat) originalVideoPackets(u *unit.Unit, timestamp uint32) []*rtp.Packet {
	sf := ssf.streamFormat
	if sf.gopCache == nil || ssf.rtpDecoder == nil || sf.rtpEncoder != nil ||
		len(sf.onDatas) == 0 || len(u.RTPPackets) != 1 {
		ssf.pendingRTP = nil
		return nil
	}
	p := u.RTPPackets[0]
	if p.Timestamp != timestamp || p.Extension || p.Padding || len(p.CSRC) != 0 ||
		p.PayloadType != sf.outFormat.PayloadType() {
		ssf.pendingRTP = nil
		return nil
	}
	if len(ssf.pendingRTP) != 0 && ssf.pendingRTP[0].Timestamp != timestamp {
		ssf.pendingRTP = nil
	}
	if len(ssf.pendingRTP) == 0 {
		wanted := false
		for r := range sf.onDatas {
			if r.SharedVideoRTP {
				wanted = true
				break
			}
		}
		if !wanted {
			return nil
		}
	}
	if len(ssf.pendingRTP) >= 128 {
		ssf.pendingRTP = nil
		return nil
	}
	if !p.Marker {
		if !u.NilPayload() {
			ssf.pendingRTP = nil
			return nil
		}
		ssf.pendingRTP = append(ssf.pendingRTP, p)
		return nil
	}
	packets := u.RTPPackets
	if len(ssf.pendingRTP) > 0 {
		packets = ssf.pendingRTP
		packets = append(packets, p)
		ssf.pendingRTP = nil // backing array now belongs to the readers
	}
	if !matchesVideoPackets(packets, u.Payload) {
		return nil
	}
	return packets
}

// Only single NALUs and simple FU-A / HEVC FU chains are eligible.
// Compare against the post-remux AU so input framing cannot change output.
func matchesVideoPackets(packets []*rtp.Packet, payload unit.Payload) bool {
	var nalu []byte
	var prefix int
	switch au := payload.(type) {
	case unit.PayloadH264:
		if len(au) != 1 {
			return false
		}
		nalu, prefix = au[0], 2
	case unit.PayloadH265:
		if len(au) != 1 {
			return false
		}
		nalu, prefix = au[0], 3
	default:
		return false
	}
	if len(packets) == 1 {
		return bytes.Equal(packets[0].Payload, nalu)
	}
	if len(nalu) < prefix-1 {
		return false
	}
	rest := nalu[prefix-1:]
	for i, p := range packets {
		d := p.Payload
		if len(d) <= prefix || p.SequenceNumber != packets[0].SequenceNumber+uint16(i) {
			return false
		}
		flags := d[prefix-1]
		if (flags&0x80 != 0) != (i == 0) || (flags&0x40 != 0) != (i == len(packets)-1) {
			return false
		}
		if prefix == 2 {
			if d[0]&31 != 28 || flags&0x20 != 0 || (d[0]&0xe0|flags&31) != nalu[0] {
				return false
			}
		} else if (d[0]>>1)&63 != 49 || (d[0]&0x81|(flags&63)<<1) != nalu[0] || d[1] != nalu[1] {
			return false
		}
		if !bytes.HasPrefix(rest, d[prefix:]) {
			return false
		}
		rest = rest[len(d)-prefix:]
	}
	return len(rest) == 0
}
