package jt1078

import (
	"errors"
	"sync/atomic"
	"time"

	"github.com/bluenviron/mediamtx/internal/conf"
	"github.com/bluenviron/mediamtx/internal/defs"
	"github.com/bluenviron/mediamtx/internal/logger"
	"github.com/bluenviron/mediamtx/internal/protocols/jt1078"
	"github.com/bluenviron/mediamtx/internal/protocols/tcp"
	"github.com/bluenviron/mediamtx/internal/protocols/udp"
)

type parent interface {
	logger.Writer
	SetReady(defs.PathSourceStaticSetReadyReq) defs.PathSourceStaticSetReadyRes
	SetNotReady()
}

// A sequence number can be reused for a different frame. Keep the full
// millisecond timestamp and fragment identity when checking TCP copies.
type packetTag struct {
	timestamp         uint64
	typ, pt, fragment byte
}

// Source receives an explicitly configured SIM and channel.
type Source struct {
	Parent            parent
	Pool              *Pool
	Receiver          *Receiver
	ReadTimeout       conf.Duration
	UDPReadBufferSize uint
	active            atomic.Pointer[Receiver]
}

// Log implements logger.Writer.
func (s *Source) Log(level logger.Level, format string, args ...any) {
	s.Parent.Log(level, "[JT1078 source] "+format, args...)
}

// APISourceDescribe returns the path's source type and media statistics.
func (s *Source) APISourceDescribe() *defs.APIPathSource {
	item := &defs.APIPathSource{Type: defs.APIPathSourceTypeJT1078Source}
	if r := s.active.Load(); r != nil {
		item.JT1078 = r.Status()
	}
	return item
}

// Info implements staticSource.
func (s *Source) Info() defs.StaticSourceInfo {
	if r := s.active.Load(); r != nil {
		return defs.StaticSourceInfo{TypeSpecific: r.Status()}
	}
	return defs.StaticSourceInfo{}
}

// Run starts receiving and isolates decoder state across TCP connections and UDP timeouts.
func (s *Source) Run(params defs.StaticSourceRunParams) error {
	u, err := jt1078.ParseURL(params.ResolvedSource)
	if err != nil {
		return err
	}
	r := s.Receiver
	if r == nil {
		if s.Pool == nil {
			return errors.New("JT1078 listener pool unavailable")
		}
		r, err = s.Pool.Subscribe(u, time.Duration(s.ReadTimeout), s.UDPReadBufferSize)
		if err != nil {
			return err
		}
	}
	defer r.Close()
	s.active.Store(r)
	defer s.active.Store(nil)
	s.Log(logger.Info, "listening on %s (%s)", r.l.addr, u.Network)

	var decoder jt1078.Decoder
	var sequence tcp.Sequence[packetTag]
	initial := udp.Reorderer[jt1078.Packet]{IsStart: func(p *jt1078.Packet) bool {
		return p.Fragment <= 1
	}}
	reorder := initial
	var gapTimer *time.Timer
	var gap <-chan time.Time
	ready := make([]*jt1078.Packet, 0, 1)
	ss := &session{parent: s.Parent, receiver: r}
	var sawVideo bool
	reset := func() {
		if r.online.Swap(false) {
			s.Parent.SetNotReady()
		}
		decoder = jt1078.Decoder{}
		sequence = tcp.Sequence[packetTag]{}
		reorder = initial
		if gapTimer != nil {
			gapTimer.Stop()
		}
		ss = &session{parent: s.Parent, receiver: r}
		sawVideo = false
		r.mu.Lock()
		r.info.WaitingKeyFrame = false
		r.mu.Unlock()
	}
	idle := time.NewTimer(time.Hour)
	idle.Stop()
	defer idle.Stop()
	var probe <-chan time.Time
	for {
		var input *jt1078.Packet
		select {
		case <-params.Context.Done():
			return params.Context.Err()
		case <-params.ReloadConf:
			continue
		case <-r.l.done:
			return r.l.err
		case <-r.renew:
			idle.Reset(r.l.timeout)
			continue
		case <-idle.C:
			r.mu.Lock()
			remaining := r.l.timeout - time.Since(r.activity)
			if remaining > 0 || len(r.packets) > 0 {
				r.mu.Unlock()
				idle.Reset(max(remaining, time.Millisecond))
				continue
			}
			r.info.RemoteAddr = ""
			r.mu.Unlock()
			probe = nil
			reset()
			continue
		case <-probe:
			probe = nil
			if err = ss.start(); err != nil {
				return err
			}
			r.online.Store(true)
			continue
		case <-gap:
			// Drain even if the missing fragment was the last datagram.
		case input = <-r.packets:
			if input == nil {
				probe = nil
				reset()
				continue
			}
			if u.Network == "udp" {
				idle.Reset(r.l.timeout)
			}
		}
		var counts udp.ReorderCounts
		if u.Network == "udp" {
			var seq uint16
			if input != nil {
				seq = input.Sequence
			}
			prevDeadline := reorder.Deadline
			ready, counts = reorder.Push(ready[:0], seq, input)
			if prevDeadline != reorder.Deadline {
				switch {
				case reorder.Deadline.IsZero():
					gapTimer.Stop()
				case gapTimer == nil:
					gapTimer = time.NewTimer(time.Until(reorder.Deadline))
					defer gapTimer.Stop()
					gap = gapTimer.C
				default:
					gapTimer.Reset(time.Until(reorder.Deadline))
				}
			}
		} else {
			lost, duplicate := sequence.Observe(input.Sequence, packetTag{
				input.Timestamp, input.Type, input.PT, input.Fragment,
			})
			counts.Missing = uint64(lost)
			ready = ready[:0]
			if duplicate {
				counts.Late = 1
			} else {
				ready = append(ready, input)
			}
		}
		if counts != (udp.ReorderCounts{}) {
			r.mu.Lock()
			r.info.MissingPackets += counts.Missing
			r.info.ReorderedPackets += counts.Reordered
			r.info.LatePackets += counts.Late
			r.mu.Unlock()
		}
		for _, p := range ready {
			sawVideo = sawVideo || p.Type < jt1078.Audio
			frame, decodeErr := decoder.Decode(p)
			if decodeErr != nil {
				gapDetected := errors.Is(decodeErr, jt1078.ErrSequenceDiscontinuity)
				if gapDetected || p.Type == jt1078.Audio {
					ss.audioClock = audioClock{}
				}
				r.decodeError(sawVideo && (gapDetected || p.Type < jt1078.Audio))
			}
			if frame == nil {
				continue
			}
			f, parseErr := parseFrame(frame)
			if parseErr != nil {
				r.decodeError(frame.Type < jt1078.Audio)
				continue
			}
			if err = ss.write(f); err != nil {
				return err
			}
			if ss.stream != nil {
				probe = nil
				r.online.Store(true)
			} else if len(ss.pending) != 0 && probe == nil {
				// JT1078 has no track map. Keep the first keyframe while probing for audio.
				probe = time.After(400 * time.Millisecond)
			}
		}
		clear(ready)
	}
}

func (r *Receiver) decodeError(waitKey bool) {
	r.mu.Lock()
	r.info.DecodeErrors++
	if waitKey {
		r.info.WaitingKeyFrame = true
	}
	r.mu.Unlock()
}

// Audio can be online while video is waiting for its first or next random access frame.
func (r *Receiver) acceptVideo(key, changed bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.info.WaitingKeyFrame = !key && (changed || r.info.WaitingKeyFrame)
	if r.info.WaitingKeyFrame {
		r.info.SkippedVideoFrames++
		return false
	}
	return true
}
