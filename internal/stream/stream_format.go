package stream

import (
	"crypto/rand"
	"encoding/binary"
	"sync/atomic"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/pion/rtp"

	"github.com/bluenviron/mediamtx/internal/errordumper"
	"github.com/bluenviron/mediamtx/internal/logger"
	"github.com/bluenviron/mediamtx/internal/ntpestimator"
	"github.com/bluenviron/mediamtx/internal/unit"
)

func multiplyAndDivide(v, m, d int64) int64 {
	secs := v / d
	dec := v % d
	return (secs*m + dec*m/d)
}

func unitSize(u *unit.Unit) uint64 {
	if f := u.VideoFragments; f != nil {
		return uint64(f.Size)
	}
	n := uint64(0)
	for _, pkt := range u.RTPPackets {
		n += uint64(pkt.MarshalSize())
	}
	return n
}

func randUint32() (uint32, error) {
	var b [4]byte
	_, err := rand.Read(b[:])
	if err != nil {
		return 0, err
	}
	return binary.BigEndian.Uint32(b[:]), nil
}

type streamFormat struct {
	origFormat                      format.Format
	video                           bool
	videoFrames                     atomic.Uint64
	alwaysAvailable                 bool
	rtspRTPMaxUnencryptedPacketSize int
	rtspRTPMaxPayloadSize           int
	replaceNTP                      bool
	inboundFramesInError            *errordumper.Dumper
	inboundBytes                    *atomic.Uint64
	outboundBytes                   *atomic.Uint64
	writeRTSP                       func([]*rtp.Packet, time.Time)
	updateOutDesc                   func(func())
	parent                          logger.Writer

	outFormat     format.Format
	forceRemux    bool
	ptsOffset     int64
	formatUpdater formatUpdater
	unitRemuxer   unitRemuxer
	rtpEncoder    rtpEncoder
	rtpTimeOffset uint32
	ntpEstimator  *ntpestimator.Estimator
	onDatas       map[*Reader]OnDataFunc
	// Subset of onDatas bound to RTSP writers that accept deferred video
	// and account for outbound bytes. Updated under the stream write lock.
	fragmentReaders int
	// Readers that only consume complete video frames, disjoint from fragmentReaders.
	frameReaders int
	// Only AVCC readers can also dispense with RTP timestamps.
	avccReaders int
	// Frame consumers that leave byte accounting to their downstream sessions.
	uncountedFrameReaders int
	// Sessions consuming a shared muxer, without individual media queues.
	muxerViewers int
	batches      [batchKinds]*audioVideoBatch
	audio        *sharedAudio
	gopCache     *gopCache
	dtsH264      *h264.DTSExtractor
	dtsH265      *h265.DTSExtractor

	timeInitialized bool
	lastPTS         time.Duration
	lastSystemTime  time.Time
}

func (sf *streamFormat) initialize() error {
	sf.outFormat = cloneFormatShallow(sf.origFormat)

	if forma, ok := sf.outFormat.(*format.H264); ok && forma.PacketizationMode == 0 {
		sf.parent.Log(logger.Info, "remuxing in order to change H264 packetization-mode from 0 to 1")
		forma.PacketizationMode = 1
		sf.forceRemux = true
	}

	sf.formatUpdater = newFormatUpdater(sf.outFormat)
	sf.unitRemuxer = newUnitRemuxer(sf.outFormat)

	if sf.replaceNTP {
		sf.ntpEstimator = &ntpestimator.Estimator{
			ClockRate: sf.outFormat.ClockRate(),
		}
	}

	sf.onDatas = make(map[*Reader]OnDataFunc)

	return nil
}
