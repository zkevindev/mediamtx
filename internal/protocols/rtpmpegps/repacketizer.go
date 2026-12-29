// Package rtpmpegps handles MPEG-PS over RTP without parsing the program stream.
package rtpmpegps

import (
	"fmt"
	"strings"

	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"
)

// RTPMap identifies an MPEG-PS track in SDP.
const RTPMap = "PS/90000"

// IsFormat checks the RTP mapping, independently of the dynamic payload type.
func IsFormat(f format.Format) bool {
	g, ok := f.(*format.Generic)
	return ok && strings.EqualFold(g.RTPMap(), RTPMap)
}

// Bound the fan-out even if the configured packet size barely fits the headers.
const maxFragments = 512

// Repacketizer fits ordered PS packets to one output's RTP size limit.
// The returned packets can share immutable payloads and headers with the input.
type Repacketizer struct {
	MaxPacketSize int

	// Add only the extra fragments to preserve source gaps and uint16 wrap.
	offset uint16
}

// Process only changes packet boundaries when required by the output.
// A failed batch emits nothing and does not advance the sequence offset.
func (r *Repacketizer) Process(pkts []*rtp.Packet) ([]*rtp.Packet, error) {
	if len(pkts) == 1 && r.offset == 0 && pkts[0].MarshalSize() <= r.MaxPacketSize {
		return pkts, nil
	}

	offset := r.offset
	out := make([]*rtp.Packet, 0, len(pkts))
	for _, pkt := range pkts {
		if pkt.MarshalSize() <= r.MaxPacketSize {
			local := *pkt
			local.SequenceNumber += offset
			out = append(out, &local)
			continue
		}

		// Padding carries no PS bytes. Keep a header extension just once, on
		// the first fragment, and retain the CSRC list on every fragment.
		h := pkt.Header
		h.Padding, h.PaddingSize = false, 0
		headerSize := h.MarshalSize()
		if r.MaxPacketSize <= headerSize || len(pkt.Payload) == 0 {
			return nil, fmt.Errorf("PS RTP header leaves no payload space in %d bytes", r.MaxPacketSize)
		}
		first := r.MaxPacketSize - headerSize
		h.SequenceNumber += offset
		h.Marker = pkt.Marker && len(pkt.Payload) <= first
		n := min(first, len(pkt.Payload))
		out = append(out, &rtp.Packet{Header: h, Payload: pkt.Payload[:n:n]})
		data := pkt.Payload[n:]
		h.ClearExtensions()
		budget := r.MaxPacketSize - h.MarshalSize()
		if len(data) > budget*(maxFragments-1) {
			return nil, fmt.Errorf("PS RTP packet requires more than %d fragments", maxFragments)
		}

		for len(data) != 0 {
			n = min(budget, len(data))
			offset++
			h.SequenceNumber++
			h.Marker = pkt.Marker && n == len(data)
			out = append(out, &rtp.Packet{Header: h, Payload: data[:n:n]})
			data = data[n:]
		}
	}
	r.offset = offset
	return out, nil
}
