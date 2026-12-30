package stream

import (
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph264"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph265"

	"github.com/bluenviron/mediamtx/internal/unit"
)

type sequenceReserver interface {
	ReserveSequenceNumbers(uint16) uint16
}

type idleVideoStream interface {
	TryUpdateIdleVideo(*description.Media, uint8, int, uint16, uint32, time.Time) bool
}

// The transport is known only after Reader.start binds the PLAY queue.
// Count per format: readers can select a subset of the stream's tracks.
func (r *Reader) trackVideoReaders(delta int) {
	if !r.FrameVideo && !r.AVCCVideo && (r.SkipOutboundBytes || !r.FragmentedVideo || r.enqueue == nil) {
		return
	}
	track := func(sf *streamFormat) {
		if sf == nil || !sf.video {
			return
		}
		if r.AVCCVideo || r.FrameVideo {
			sf.frameReaders += delta
			if r.SkipOutboundBytes {
				sf.uncountedFrameReaders += delta
			}
		} else {
			sf.fragmentReaders += delta
		}
	}
	track(r.cbFmt0)
	track(r.cbFmt1)
	for sf := range r.extraCallbacks {
		track(sf)
	}
}

// All readers accept complete frames or deferred video fragments.
func (sf *streamFormat) onlyFrameReaders() bool {
	return sf.video && sf.fragmentReaders+sf.frameReaders == len(sf.onDatas)
}

// An idle track or a mixture of frame consumers and private fragmentation writers
// needs no materialized packets. Reserve the same sequence numbers and bytes
// so that a future RTP subscriber sees a continuous stream.
func (sf *streamFormat) deferVideoFragments(u *unit.Unit, hasRTSP bool) bool {
	if !sf.onlyFrameReaders() {
		return false
	}
	c := sf.gopCache
	if c == nil {
		// Without the cache there is no shared-stream idle check. A private
		// PLAY can also outlive a cache configuration change.
		if hasRTSP || sf.fragmentReaders != 0 {
			return false
		}
	} else if sf != c.video || c.stream == nil || c.stream.rtspsStream != nil {
		return false
	}
	limit := sf.rtspRTPMaxPayloadSize
	if limit <= 3 {
		return false
	}
	var nalu []byte
	var encoder any
	var ssrc uint32
	var prefix int
	switch e := sf.rtpEncoder.(type) {
	case *rtpEncoderH264:
		au := u.Payload.(unit.PayloadH264)
		if len(au) != 1 || len(au[0]) < limit || au[0][0]&31 != 1 {
			return false
		}
		nalu, prefix, encoder, ssrc = au[0], 2, (*rtph264.Encoder)(e), *e.SSRC
	case *rtpEncoderH265:
		au := u.Payload.(unit.PayloadH265)
		if len(au) != 1 || len(au[0]) < limit || (au[0][0]>>1)&63 >= 16 {
			return false
		}
		nalu, prefix, encoder, ssrc = au[0], 3, (*rtph265.Encoder)(e), *e.SSRC
	default:
		return false
	}
	reserve, ok := encoder.(sequenceReserver)
	if !ok {
		return false
	}
	body := len(nalu) - (prefix - 1)
	count := 1 + (body-1)/(limit-prefix)
	ts := sf.rtpTimeOffset + uint32(u.PTS)
	if c != nil && c.stream.rtspStream != nil {
		idle, canUpdate := any(c.stream.rtspStream).(idleVideoStream)
		last := reserve.ReserveSequenceNumbers(0) + uint16(count-1)
		if !canUpdate || !idle.TryUpdateIdleVideo(c.videoOut, sf.outFormat.PayloadType(), limit+12, last, ts, u.NTP) {
			return false
		}
	}
	u.VideoFragments = &unit.VideoFragments{
		NALU:           nalu,
		PayloadMaxSize: limit,
		Count:          count,
		Size:           body + count*(12+prefix),
		SSRC:           ssrc,
		Timestamp:      ts,
		Sequence:       reserve.ReserveSequenceNumbers(uint16(count)),
	}
	return true
}
