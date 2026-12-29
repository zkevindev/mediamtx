package stream

import (
	"errors"
	"fmt"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"

	"github.com/bluenviron/mediamtx/internal/logger"
	"github.com/bluenviron/mediamtx/internal/protocols/rtpmpegps"
	"github.com/bluenviron/mediamtx/internal/unit"
)

type subStreamFormat struct {
	inFormat      format.Format
	streamFormat  *streamFormat
	useRTPPackets bool

	ps         *rtpmpegps.Repacketizer
	rtpDecoder rtpDecoder
	rtpSeen    bool
	rtpSSRC    uint32
	rtpNextSeq uint16
}

func (ssf *subStreamFormat) initialize() error {
	if ssf.useRTPPackets {
		if rtpmpegps.IsFormat(ssf.inFormat) {
			ssf.ps = &rtpmpegps.Repacketizer{MaxPacketSize: ssf.streamFormat.rtspRTPMaxUnencryptedPacketSize}
		}
		var err error
		ssf.rtpDecoder, err = newRTPDecoder(ssf.inFormat)
		if err != nil {
			return err
		}
	}

	if ssf.streamFormat.rtpEncoder == nil && (!ssf.useRTPPackets ||
		ssf.streamFormat.alwaysAvailable ||
		ssf.streamFormat.forceRemux) {
		var err error
		ssf.streamFormat.rtpEncoder, err = newRTPEncoder(
			ssf.streamFormat.outFormat,
			ssf.streamFormat.rtspRTPMaxPayloadSize,
			nil,
			nil)
		if err != nil {
			return err
		}

		ssf.streamFormat.rtpTimeOffset, err = randUint32()
		if err != nil {
			return err
		}
	}

	return nil
}

// initialize2 is called when the first unit of the sub stream is received.
// firstPTS is the PTS of the first unit.
func (ssf *subStreamFormat) initialize2(
	timeInitialized bool,
	lastPTS time.Duration,
	lastSystemTime time.Time,
	firstPTS time.Duration,
) {
	if ssf.streamFormat.alwaysAvailable {
		clockRate := int64(ssf.streamFormat.outFormat.ClockRate())

		// continue from the end of the previous sub stream, including the time elapsed since then.
		if timeInitialized {
			ptsOffsetGo := lastPTS + time.Since(lastSystemTime)
			ssf.streamFormat.ptsOffset = multiplyAndDivide(int64(ptsOffsetGo), clockRate, int64(time.Second))
		}

		// transfer parameters from inFormat to outFormat by writing them in the stream.
		switch inFormat := ssf.inFormat.(type) {
		case *format.H265:
			if inFormat.VPS != nil && inFormat.SPS != nil && inFormat.PPS != nil {
				ssf.writeUnit(&unit.Unit{
					PTS:        0,
					NTP:        time.Time{},
					RTPPackets: nil,
					Payload:    unit.PayloadH265([][]byte{inFormat.VPS, inFormat.SPS, inFormat.PPS}),
				}, false, false)
			}

		case *format.H264:
			if inFormat.SPS != nil && inFormat.PPS != nil {
				ssf.writeUnit(&unit.Unit{
					PTS:        0,
					NTP:        time.Time{},
					RTPPackets: nil,
					Payload:    unit.PayloadH264([][]byte{inFormat.SPS, inFormat.PPS}),
				}, false, false)
			}
		}

		// timestamps of sub streams need to start from zero.
		// Subtract the first timestamp from every subsequent timestamp.
		ssf.streamFormat.ptsOffset -= multiplyAndDivide(int64(firstPTS), clockRate, int64(time.Second))
	}
}

func (ssf *subStreamFormat) writeUnit(u *unit.Unit, inbound, hasRTSP bool) {
	err := ssf.writeUnitInner(u, inbound, hasRTSP)
	if err != nil {
		if ssf.streamFormat.gopCache != nil && ssf.streamFormat.video {
			ssf.streamFormat.gopCache.reset()
		}
		ssf.streamFormat.inboundFramesInError.Add(err)
		return
	}
}

func (ssf *subStreamFormat) writeUnitInner(u *unit.Unit, inbound, hasRTSP bool) error {
	var rtpTimestamp uint32

	if len(u.RTPPackets) != 0 {
		pkt := u.RTPPackets[0]
		rtpTimestamp = pkt.Timestamp

		if c := ssf.streamFormat.gopCache; c != nil && ssf.streamFormat.video {
			// A lost whole frame is invisible to the depacketizer.
			if ssf.rtpSeen && (pkt.SSRC != ssf.rtpSSRC || pkt.SequenceNumber != ssf.rtpNextSeq) {
				c.reset()
			}
			ssf.rtpSeen = true
			ssf.rtpSSRC = pkt.SSRC
			ssf.rtpNextSeq = u.RTPPackets[len(u.RTPPackets)-1].SequenceNumber + 1
		}

		if ssf.rtpDecoder != nil {
			var err error
			u.Payload, rtpTimestamp, err = ssf.rtpDecoder.decode(pkt)
			if err != nil {
				return err
			}

			// the decoded payload can belong to a previous RTP timestamp.
			delta := int32(rtpTimestamp - pkt.Timestamp)
			u.PTS += int64(delta)

			if !u.NTP.IsZero() {
				u.NTP = u.NTP.Add(time.Duration(multiplyAndDivide(int64(delta),
					int64(time.Second), int64(ssf.streamFormat.outFormat.ClockRate()))))
			}
		}
	}

	if ssf.streamFormat.alwaysAvailable {
		u.PTS += ssf.streamFormat.ptsOffset

		ssf.streamFormat.timeInitialized = true
		ssf.streamFormat.lastPTS = max(ssf.streamFormat.lastPTS,
			multiplyAndDivide2(time.Duration(u.PTS),
				time.Second, time.Duration(ssf.streamFormat.outFormat.ClockRate())))
		ssf.streamFormat.lastSystemTime = time.Now()
	}

	if ssf.streamFormat.replaceNTP {
		u.NTP = ssf.streamFormat.ntpEstimator.Estimate(u.PTS)
	}

	if len(u.RTPPackets) != 0 && ssf.ps == nil {
		if ssf.streamFormat.rtpEncoder == nil {
			maxPacketSize := ssf.streamFormat.rtspRTPMaxUnencryptedPacketSize
			for _, pkt := range u.RTPPackets {
				if packetSize := pkt.MarshalSize(); packetSize > maxPacketSize {
					var err error
					ssf.streamFormat.rtpEncoder, err = newRTPEncoder(ssf.streamFormat.outFormat,
						ssf.streamFormat.rtspRTPMaxPayloadSize,

						new(pkt.SSRC), new(pkt.SequenceNumber))
					if err != nil {
						if _, ok := errors.AsType[rtpEncoderNotAvailableError](err); ok {
							return fmt.Errorf("RTP packet size (%d) is greater than maximum allowed (%d)",
								packetSize, maxPacketSize)
						}
						return err
					}

					ssf.streamFormat.rtpTimeOffset = rtpTimestamp - uint32(u.PTS)

					ssf.streamFormat.parent.Log(logger.Info,
						"RTP packets are too big (%d > %d), remuxing them into smaller ones",
						packetSize, maxPacketSize)
					break
				}
			}
		}

		if ssf.streamFormat.rtpEncoder != nil {
			u.RTPPackets = nil
		}
	}

	if !u.NilPayload() {
		ssf.streamFormat.formatUpdater(ssf.streamFormat.outFormat, u.Payload, ssf.streamFormat.updateOutDesc)

		u.Payload = ssf.streamFormat.unitRemuxer(ssf.streamFormat.outFormat, u.Payload)

		if ssf.streamFormat.rtpEncoder != nil && !u.NilPayload() {
			var err error
			u.RTPPackets, err = ssf.streamFormat.rtpEncoder.encode(u.Payload)
			if err != nil {
				return err
			}

			for _, pkt := range u.RTPPackets {
				pkt.Timestamp += ssf.streamFormat.rtpTimeOffset + uint32(u.PTS)
			}
		}
	}

	size := unitSize(u)
	if inbound {
		marked := ssf.rtpDecoder == nil && len(u.RTPPackets) > 0 && u.RTPPackets[len(u.RTPPackets)-1].Marker
		if ssf.streamFormat.video && (!u.NilPayload() || marked) {
			ssf.streamFormat.videoFrames.Add(1)
		}
		ssf.streamFormat.inboundBytes.Add(size)
	}

	if ssf.ps != nil {
		return ssf.writeMPEGPS(u, size, hasRTSP)
	}

	ssf.streamFormat.writeRTSP(u.RTPPackets, u.NTP)

	if ssf.streamFormat.gopCache != nil {
		ssf.streamFormat.gopCache.write(ssf.streamFormat, u, size)
	}

	if ssf.streamFormat.audio != nil {
		ssf.streamFormat.pushAudio(u, size)
	}

	for sr, onData := range ssf.streamFormat.onDatas {
		ssf.push(sr, onData, u, size)
	}

	return nil
}

// PS has no elementary-stream decoder. Keep the input available to independent
// cascade senders even when a header cannot fit in an RTSP packet.
func (ssf *subStreamFormat) writeMPEGPS(u *unit.Unit, size uint64, hasRTSP bool) error {
	hasLimitedReader := false
	for sr, onData := range ssf.streamFormat.onDatas {
		if sr.PreserveMPEGPSPackets {
			ssf.push(sr, onData, u, size)
		} else {
			hasLimitedReader = true
		}
	}
	if !hasRTSP && !hasLimitedReader {
		return nil
	}

	pkts, err := ssf.ps.Process(u.RTPPackets)
	if err != nil {
		return err
	}
	if hasRTSP {
		// gortsplib rewrites the SSRC. The original headers may already
		// be in use by asynchronous cascade senders.
		local := make([]*rtp.Packet, len(pkts))
		for i, pkt := range pkts {
			headerCopy := *pkt
			local[i] = &headerCopy
		}
		ssf.streamFormat.writeRTSP(local, u.NTP)
	}
	if hasLimitedReader {
		out := *u
		out.RTPPackets = pkts
		outSize := unitSize(&out)
		for sr, onData := range ssf.streamFormat.onDatas {
			if !sr.PreserveMPEGPSPackets {
				ssf.push(sr, onData, &out, outSize)
			}
		}
	}
	return nil
}

func (ssf *subStreamFormat) push(sr *Reader, onData OnDataFunc, u *unit.Unit, size uint64) {
	sr.push(func() error {
		if !sr.SkipOutboundBytes {
			ssf.streamFormat.outboundBytes.Add(size)
		}
		return onData(u)
	})
}
