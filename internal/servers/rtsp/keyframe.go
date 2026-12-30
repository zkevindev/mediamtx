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
func (g *keyframeGate) filter(u *unit.Unit, pkts []*rtp.Packet) []*rtp.Packet {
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

// Audio arriving after a cached IDR can still precede it on the media
// clock (e.g. several AAC samples in one packet). Sending it as the first
// audio packet can make the initial RTCP clock correction move DTS backwards.
// Only gate startup, never a later clock reset or a track with no usable NTP.
type audioStartGate struct {
	started bool
}

func (g *audioStartGate) accept(videoStart, audio time.Time) bool {
	if !g.started {
		if !audio.IsZero() && audio.Before(videoStart) && videoStart.Sub(audio) <= 500*time.Millisecond {
			return false
		}
		g.started = true
	}
	return true
}

// Optional so builds against unmodified gortsplib keep the per-packet path.
type rtpBatchWriter interface {
	WriteRTPBatch(*description.Media, []*rtp.Packet, uint16, time.Time) error
}

// Optional for builds with unmodified upstream gortsplib.
type playbackBinder interface {
	BindPlayback(func(any) error) (func(int, any) bool, func(*description.Media, []*rtp.Packet, uint16, time.Time) error,
		func(*description.Media, uint8, []byte, int, uint32, uint16, time.Time) error)
}

func (s *session) startReader(selected []*description.Media) {
	s.reader = &stream.Reader{Parent: s, SharedVideoRTP: s.rtpBatch != nil, BorrowUnit: s.rtpBatch != nil}
	var direct func(*description.Media, []*rtp.Packet, uint16, time.Time) error
	var fragments func(*description.Media, uint8, []byte, int, uint32, uint16, time.Time) error
	if binder, ok := s.rtpBatch.(playbackBinder); ok {
		s.reader.BindPlayback = func(consume func(any) error) func(int, any) bool {
			enqueue, write, fu := binder.BindPlayback(consume)
			direct, fragments = write, fu
			s.reader.FragmentedVideo = enqueue != nil && fu != nil && write != nil
			return enqueue
		}
	}
	var videoStart time.Time
	replay := s.fastSend && !s.played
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
			var audioGate audioStartGate
			s.reader.OnData(media, f, func(u *unit.Unit) error {
				if replay {
					if packetize != nil && videoStart.IsZero() && !u.NilPayload() {
						videoStart = u.NTP
					} else if media.Type == description.MediaTypeAudio && !audioGate.accept(videoStart, u.NTP) {
						return nil
					}
				}
				pkts := u.RTPPackets
				if packetize != nil {
					var err error
					pkts, err = packetize(u)
					if err != nil {
						s.Close()
						return err
					}
				}
				if v := u.VideoFragments; v != nil && len(pkts) == 0 {
					// Only non-key NALUs can be deferred. The opening IDR always
					// goes through the normal gate and starts the session sequence.
					if !gate.ready {
						return nil
					}
					err := fragments(out, out.Formats[j].PayloadType(), v.NALU, v.PayloadMaxSize, v.Timestamp, s.videoSequence, u.NTP)
					s.videoSequence += uint16(v.Count)
					return err
				}
				pkts = gate.filter(u, pkts)
				if packetize != nil && len(pkts) != 0 {
					if !s.videoSequenceStarted {
						s.videoSequence = pkts[0].SequenceNumber
						s.videoSequenceStarted = true
					}
					if direct != nil {
						err := direct(out, pkts, s.videoSequence, u.NTP)
						s.videoSequence += uint16(len(pkts))
						return err
					}
					if s.rtpBatch != nil {
						for len(pkts) != 0 {
							n := min(len(pkts), s.rserver.WriteQueueSize)
							err := s.retryWrite(func() error {
								return s.rtpBatch.WriteRTPBatch(out, pkts[:n], s.videoSequence, u.NTP)
							})
							if err != nil {
								s.Close()
								return err
							}
							s.videoSequence += uint16(n)
							pkts = pkts[n:]
						}
						return nil
					}
				}
				if direct != nil {
					// Other tracks retain the original sequence space, including
					// discontinuities and audio packets sharing one Unit.
					for i, p := range pkts {
						if err := direct(out, pkts[i:i+1], p.SequenceNumber, u.NTP); err != nil {
							return err
						}
					}
					return nil
				}
				if s.rtpBatch != nil && media.Type == description.MediaTypeAudio && len(pkts) == 1 {
					err := s.retryWrite(func() error {
						return s.rtpBatch.WriteRTPBatch(out, pkts, pkts[0].SequenceNumber, u.NTP)
					})
					if err != nil {
						s.Close()
					}
					return err
				}
				for _, pkt := range pkts {
					// gortsplib assigns a session-specific SSRC.
					local := *pkt
					if packetize != nil {
						// Keep sequence numbers continuous across PAUSE/PLAY even
						// when reusing fragments from the live publisher.
						local.SequenceNumber = s.videoSequence
						s.videoSequence++
					}
					if err := s.writePacket(out, &local, u.NTP); err != nil {
						s.Close()
						return err
					}
				}
				return nil
			})
		}
	}
	if replay {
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

	return s.retryWrite(func() error {
		return s.rsession.WritePacketRTPWithNTP(media, pkt, ntp)
	})
}

func (s *session) retryWrite(write func() error) error {
	// The session queue exists during PLAY, before ServerStream marks the
	// session active. A burst can exceed that queue. Wait only on this reader.
	err := write()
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
		err = write()
	}
	return err
}
