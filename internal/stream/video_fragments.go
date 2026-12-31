package stream

import (
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph264"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph265"
	"github.com/pion/rtp"

	"github.com/bluenviron/mediamtx/internal/unit"
)

type sequenceReserver interface {
	ReserveSequenceNumbers(uint16) uint16
}

type borrowedVideoEncoder interface {
	EncodeBorrowed([][]byte) ([]*rtp.Packet, error)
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
			if r.AVCCVideo && !r.FrameVideo {
				sf.avccReaders += delta
			}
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

// Keep RTP packets out of the cache and reader queues when all downstream
// consumers accept frames. Only the shared RTSP stream may need them now.
func (sf *streamFormat) deferVideoFragments(u *unit.Unit, hasRTSP bool) bool {
	if !sf.onlyFrameReaders() {
		return false
	}
	c := sf.gopCache
	if c == nil {
		// Without the cache there is no shared-stream idle check. A private
		// PLAY can also outlive a cache configuration change.
		if sf.fragmentReaders != 0 {
			return false
		}
	} else if sf != c.video || c.stream == nil || c.stream.rtspsStream != nil {
		return false
	}
	limit := sf.rtspRTPMaxPayloadSize
	if limit <= 3 {
		return false
	}
	var au [][]byte
	var encoder any
	var ssrc uint32
	var prefix int
	switch e := sf.rtpEncoder.(type) {
	case *rtpEncoderH264:
		au = u.Payload.(unit.PayloadH264)
		if len(au) != 1 || len(au[0]) < limit || au[0][0]&31 != 1 {
			return false
		}
		prefix, encoder, ssrc = 2, (*rtph264.Encoder)(e), *e.SSRC
	case *rtpEncoderH265:
		au = u.Payload.(unit.PayloadH265)
		if len(au) != 1 || len(au[0]) < limit || (au[0][0]>>1)&63 >= 16 {
			return false
		}
		prefix, encoder, ssrc = 3, (*rtph265.Encoder)(e), *e.SSRC
	default:
		return false
	}
	reserve, ok := encoder.(sequenceReserver)
	if !ok {
		return false
	}
	nalu := au[0]
	body := len(nalu) - (prefix - 1)
	count := 1 + (body-1)/(limit-prefix)
	ts := sf.rtpTimeOffset + uint32(u.PTS)
	first := reserve.ReserveSequenceNumbers(0)
	if c != nil && c.stream.rtspStream != nil {
		idle, canUpdate := any(c.stream.rtspStream).(idleVideoStream)
		last := first + uint16(count-1)
		if canUpdate && idle.TryUpdateIdleVideo(c.videoOut, sf.outFormat.PayloadType(), limit+12, last, ts, u.NTP) {
			hasRTSP = false
		}
	}
	if hasRTSP {
		// Both shared batch and per-packet writers serialize synchronously.
		// Never attach borrowed packets to u: an async reader may keep it.
		borrower, canBorrow := encoder.(borrowedVideoEncoder)
		if !canBorrow {
			return false
		}
		pkts, err := borrower.EncodeBorrowed(au)
		if err != nil {
			return false
		}
		for _, p := range pkts {
			p.Timestamp = ts
		}
		sf.writeRTSP(pkts, u.NTP)
	} else {
		reserve.ReserveSequenceNumbers(uint16(count))
	}
	u.VideoFragments = &unit.VideoFragments{
		NALU:           nalu,
		PayloadMaxSize: limit,
		Count:          count,
		Size:           body + count*(12+prefix),
		SSRC:           ssrc,
		Timestamp:      ts,
		Sequence:       first,
	}
	return true
}

// reserveFrameOnlyRTP accounts for a multi-NALU sample without building packets.
// The caller has ruled out shared RTSP, pass-through RTP and MPEG-PS. A cache
// or private RTP reader still needs packets. FrameVideo (e.g. WebRTC)
// can also depend on the RTP timestamp even when it consumes full frames.
func (sf *streamFormat) reserveFrameOnlyRTP(u *unit.Unit) uint64 {
	if !sf.video || sf.gopCache != nil || sf.avccReaders == 0 || sf.avccReaders != len(sf.onDatas) {
		return 0
	}
	var au [][]byte
	var enc any
	var header int
	switch e := sf.rtpEncoder.(type) {
	case *rtpEncoderH264:
		au, enc, header = u.Payload.(unit.PayloadH264), (*rtph264.Encoder)(e), 1
	case *rtpEncoderH265:
		au, enc, header = u.Payload.(unit.PayloadH265), (*rtph265.Encoder)(e), 2
	default:
		return 0
	}
	reserve, ok := enc.(sequenceReserver)
	if !ok || len(au) < 2 || sf.rtspRTPMaxPayloadSize <= 3 {
		return 0
	}
	count, size := videoPacketLayout(au, sf.rtspRTPMaxPayloadSize, header)
	if count == 0 {
		return 0
	}
	reserve.ReserveSequenceNumbers(uint16(count))
	return size
}

// Match the encoder's greedy STAP-A / AP grouping, including its strict
// single-packet boundary. The FU header adds one byte to the NALU header.
func videoPacketLayout(au [][]byte, limit, header int) (int, uint64) {
	count := 0
	var size uint64
	for len(au) > 0 {
		n := len(au[0])
		if n < header {
			return 0, 0
		}
		au = au[1:]
		if n >= limit {
			fu := header + 1
			body := n - header
			packets := 1 + (body-1)/(limit-fu)
			count += packets
			size += uint64(body + packets*(12+fu))
			continue
		}
		aggregate := header + 2 + n
		payload := n
		for len(au) > 0 && aggregate+2+len(au[0]) <= limit {
			if len(au[0]) < header {
				return 0, 0
			}
			aggregate += 2 + len(au[0])
			payload = aggregate
			au = au[1:]
		}
		count++
		size += uint64(12 + payload)
	}
	return count, size
}
