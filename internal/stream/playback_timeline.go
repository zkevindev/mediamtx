package stream

import (
	"time"

	"github.com/pion/rtp"

	"github.com/bluenviron/mediamtx/internal/unit"
)

// One timeline per player. All callbacks run serially, including the handoff
// from cached to live units. Absolute source timestamps stay untouched.
type playbackTimeline struct {
	ready     bool
	ntpOrigin time.Time
}

func (t *playbackTimeline) wrap(r *Reader, sf *streamFormat, cb OnDataFunc) OnDataFunc {
	f := sf.origFormat
	conversion, converted := r.audioTranscoders[f]
	if converted {
		f = conversion.output
	}
	rate := int64(f.ClockRate())
	if rate <= 0 {
		return cb
	}

	var scratch *unit.Unit
	if r.BorrowUnit {
		scratch = new(unit.Unit)
	}
	var initialized bool
	var last, offset int64
	step := max(rate/1000, 1)
	return func(u *unit.Unit) error {
		if sf.video && u.NilPayload() {
			return nil
		}
		if initialized {
			delta := u.PTS - last
			switch {
			case ptsJump(multiplyAndDivide2(time.Duration(last), time.Second, time.Duration(rate)),
				multiplyAndDivide2(time.Duration(u.PTS), time.Second, time.Duration(rate))):
				// Resume one sample after the previous high-water mark. Keep
				// the source timeline intact for the cache and other consumers.
				offset += step - delta
				if sf.video {
					t.ready = false
				}
				initialized = false
			case converted && delta <= 0:
				// The shared encoder can still be draining the same audio
				// samples that the replay encoder just emitted.
				return nil
			case delta > 0 && delta <= rate/2:
				step = delta
			}
		}
		if !initialized || u.PTS >= last {
			initialized, last = true, u.PTS
		}
		if !t.ready {
			if !sf.video || !randomAccess(u) {
				return nil
			}
			t.ready = true
		}
		if offset == 0 && !sf.replaceNTP {
			return cb(u)
		}

		out := scratch
		if out == nil {
			out = new(unit.Unit)
		}
		*out = *u
		out.PTS += offset
		if out.HasVideoMeta {
			out.DTS += offset
		}
		if offset != 0 && u.VideoFragments != nil {
			f := *u.VideoFragments
			f.Timestamp += uint32(offset)
			out.VideoFragments = &f
		}
		if offset != 0 && len(u.RTPPackets) != 0 {
			out.RTPPackets = make([]*rtp.Packet, len(u.RTPPackets))
			for i, p := range u.RTPPackets {
				pkt := *p
				pkt.Timestamp += uint32(offset)
				out.RTPPackets[i] = &pkt
			}
		}
		if sf.replaceNTP {
			// Keep RTCP sender reports for audio and video on one clock,
			// even when several seconds of media are sent in one burst.
			pts := multiplyAndDivide2(time.Duration(out.PTS), time.Second, time.Duration(rate))
			if t.ntpOrigin.IsZero() {
				t.ntpOrigin = u.NTP.Add(-pts)
			}
			out.NTP = t.ntpOrigin.Add(pts)
		}
		err := cb(out)
		if scratch != nil {
			*scratch = unit.Unit{} // release the last payload even when the source stalls
		}
		return err
	}
}
