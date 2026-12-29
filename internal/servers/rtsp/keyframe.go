package rtsp

import (
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/liberrors"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/pion/rtp"

	"github.com/bluenviron/mediamtx/internal/stream"
	"github.com/bluenviron/mediamtx/internal/unit"
)

// A shared ServerStream cannot delay video for just one late joiner.
// Use a private stream for GB28181/JT1078 receivers and WHEP/MoQ relay sources.
func waitForKeyframe(st *stream.Stream, source string) bool {
	if !st.CameraSource && !strings.HasPrefix(source, "whep://") &&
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
		for j, f := range media.Formats {
			gate := keyframeGate{ready: true}
			var packetize stream.VideoPacketizer
			switch f.(type) {
			case *format.H264, *format.H265:
				gate.ready = false
				if s.fastSend {
					if s.videoPacketizer == nil {
						s.videoPacketizer = s.stream.NewVideoPacketizer(out.Formats[j])
					}
					packetize = s.videoPacketizer
				}
			}
			s.reader.OnData(media, f, func(u *unit.Unit) error {
				if packetize != nil {
					pkts, err := packetize(u)
					if err != nil {
						s.Close()
						return err
					}
					local := *u
					local.RTPPackets = pkts
					u = &local
				}
				for _, pkt := range gate.filter(u) {
					// gortsplib assigns a session-specific SSRC.
					local := *pkt
					if err := s.writePacket(out, &local, u.NTP); err != nil {
						s.Close()
						return err
					}
				}
				return nil
			})
		}
	}
	if s.fastSend && !s.played {
		s.stream.AddLiveReader(s.reader, s.rsession.Query())
	} else {
		// Resuming a paused session must never send history a second time.
		s.stream.AddReader(s.reader)
	}
	s.played = true
}

func (s *session) writePacket(media *description.Media, pkt *rtp.Packet, ntp time.Time) error {
	if !s.fastSend {
		return s.rtspStream.WritePacketRTPWithNTP(media, pkt, ntp)
	}

	// The session queue exists during PLAY, before ServerStream marks the
	// session active. A burst can exceed that queue. Wait only on this reader.
	err := s.rsession.WritePacketRTPWithNTP(media, pkt, ntp)
	if err == nil {
		return nil
	}
	deadline := time.Now().Add(s.rserver.WriteTimeout)
	for errors.Is(err, liberrors.ErrServerWriteQueueFull{}) && time.Now().Before(deadline) {
		select {
		case <-s.reader.Done():
			return nil
		case <-time.After(time.Millisecond):
		}
		err = s.rsession.WritePacketRTPWithNTP(media, pkt, ntp)
	}
	return err
}
