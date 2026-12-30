package jt1078

import (
	"time"

	"github.com/bluenviron/mediamtx/internal/protocols/jt1078"
	"github.com/bluenviron/mediamtx/internal/protocols/tcp"
	"github.com/bluenviron/mediamtx/internal/protocols/udp"
)

// A sequence number can be reused for a different frame. Keep the full
// millisecond timestamp and fragment identity when checking TCP copies.
type packetTag struct {
	timestamp         uint64
	typ, pt, fragment byte
}

// Each independent sequence space owns its fragment buffer and gap timer.
type packetStream struct {
	decoder  jt1078.Decoder
	sequence tcp.Sequence[packetTag]
	reorder  udp.Reorderer[jt1078.Packet]
	timer    *time.Timer
	gap      <-chan time.Time
}

func (s *packetStream) stop() {
	if s.timer != nil {
		s.timer.Stop()
	}
}

func (s *packetStream) reset() {
	s.stop()
	s.decoder = jt1078.Decoder{}
	s.sequence = tcp.Sequence[packetTag]{}
	s.reorder = udp.Reorderer[jt1078.Packet]{IsStart: func(p *jt1078.Packet) bool {
		return p.Fragment <= 1
	}}
}

func (s *packetStream) push(dst []*jt1078.Packet, p *jt1078.Packet, datagram bool) (
	[]*jt1078.Packet, udp.ReorderCounts,
) {
	if !datagram {
		lost, duplicate := s.sequence.Observe(p.Sequence, packetTag{
			p.Timestamp, p.Type, p.PT, p.Fragment,
		})
		if duplicate {
			return dst, udp.ReorderCounts{Late: 1}
		}
		return append(dst, p), udp.ReorderCounts{Missing: uint64(lost)}
	}

	var seq uint16
	if p != nil {
		seq = p.Sequence
	}
	prev := s.reorder.Deadline
	ready, counts := s.reorder.Push(dst, seq, p)
	if deadline := s.reorder.Deadline; deadline != prev {
		switch {
		case deadline.IsZero():
			s.stop()
		case s.timer == nil:
			s.timer = time.NewTimer(time.Until(deadline))
			s.gap = s.timer.C
		default:
			s.timer.Reset(time.Until(deadline))
		}
	}
	return ready, counts
}
