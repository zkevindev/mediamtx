package rtsp

import (
	"slices"
	"strings"

	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/pion/rtp"

	"github.com/bluenviron/mediamtx/internal/stream"
	"github.com/bluenviron/mediamtx/internal/unit"
)

// A shared ServerStream cannot delay video for just one late joiner.
// Use a private stream for GB receivers and WHEP/MoQ relay sources.
func waitForKeyframe(st *stream.Stream, source string) bool {
	if !st.GB28181 && !strings.HasPrefix(source, "whep://") &&
		!strings.HasPrefix(source, "wheps://") && !strings.HasPrefix(source, "moqt://") {
		return false
	}
	var avc *format.H264
	var hevc *format.H265
	return st.OrigDesc.FindFormat(&avc) != nil || st.OrigDesc.FindFormat(&hevc) != nil
}

type keyframeGate struct {
	ready    bool
	pending  []*rtp.Packet
	overflow bool
}

// WHEP delivers fragmented RTP. Only the final fragment carries the decoded
// access unit, so retain the packets of that timestamp until we can decide.
func (g *keyframeGate) filter(u *unit.Unit) []*rtp.Packet {
	pkts := u.RTPPackets
	if g.ready || len(pkts) == 0 {
		return pkts
	}
	if len(g.pending) != 0 && g.pending[0].Timestamp != pkts[0].Timestamp {
		g.pending = nil
		g.overflow = false
	}
	if u.NilPayload() {
		if len(g.pending)+len(pkts) <= 4096 {
			g.pending = append(g.pending, pkts...)
		} else {
			g.overflow = true
		}
		return nil
	}
	if g.overflow {
		g.pending = nil
		g.overflow = false
		return nil
	}
	switch p := u.Payload.(type) {
	case unit.PayloadH264:
		g.ready = h264.IsRandomAccess(p)
	case unit.PayloadH265:
		g.ready = h265.IsRandomAccess(p)
	}
	if g.ready && len(g.pending) != 0 {
		pkts = append(g.pending, pkts...)
	}
	g.pending = nil
	if !g.ready {
		return nil
	}
	return pkts
}

func (s *session) startReader() {
	s.reader = &stream.Reader{Parent: s}
	selected := s.rsession.Medias()
	for i, media := range s.stream.OrigDesc.Medias {
		out := s.rtspStream.Desc.Medias[i]
		if !slices.Contains(selected, out) {
			continue
		}
		for _, f := range media.Formats {
			gate := keyframeGate{ready: true}
			switch f.(type) {
			case *format.H264, *format.H265:
				gate.ready = false
			}
			s.reader.OnData(media, f, func(u *unit.Unit) error {
				for _, pkt := range gate.filter(u) {
					// gortsplib assigns a session-specific SSRC.
					local := *pkt
					if err := s.rtspStream.WritePacketRTPWithNTP(out, &local, u.NTP); err != nil {
						s.Close()
						return err
					}
				}
				return nil
			})
		}
	}
	s.stream.AddReader(s.reader)
}
