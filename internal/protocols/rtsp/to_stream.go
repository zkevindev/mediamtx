// Package rtsp provides RTSP utilities.
package rtsp

import (
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"

	"github.com/bluenviron/mediamtx/internal/conf"
	"github.com/bluenviron/mediamtx/internal/logger"
	"github.com/bluenviron/mediamtx/internal/stream"
	"github.com/bluenviron/mediamtx/internal/unit"
)

type ntpState int

const (
	ntpStateInitial ntpState = iota
	ntpStateReplace
	ntpStateAvailable
)

type rtspSource interface {
	PacketPTS(*description.Media, *rtp.Packet) (int64, bool)
	PacketNTP(*description.Media, *rtp.Packet) (time.Time, bool)
	OnPacketRTP(*description.Media, format.Format, gortsplib.OnPacketRTPFunc)
}

// Optional extension of the local gortsplib snapshot. Pull clients and
// upstream gortsplib retain ordinary packet ownership.
type bufferedSource interface {
	OnPacketRTPBuffered(*description.Media, format.Format, func(*rtp.Packet) (bool, bool))
}

// ToStream maps a RTSP stream to a MediaMTX stream.
func ToStream(
	source rtspSource,
	medias []*description.Media,
	pathConf *conf.Path,
	subStream **stream.SubStream,
	log logger.Writer,
) {
	for _, medi := range medias {
		for _, forma := range medi.Formats {
			var ntpStat ntpState

			if !pathConf.UseAbsoluteTimestamp {
				ntpStat = ntpStateReplace
			}

			handleNTP := func(pkt *rtp.Packet) (time.Time, bool) {
				switch ntpStat {
				case ntpStateReplace:
					return time.Time{}, true

				case ntpStateInitial:
					ntp, avail := source.PacketNTP(medi, pkt)
					if !avail {
						log.Log(logger.Warn, "received RTP packet without absolute time, skipping it")
						return time.Time{}, false
					}

					ntpStat = ntpStateAvailable
					return ntp, true

				default: // ntpStateAvailable
					ntp, avail := source.PacketNTP(medi, pkt)
					if !avail {
						panic("should not happen")
					}

					return ntp, true
				}
			}

			handle := func(pkt *rtp.Packet) (bool, bool) {
				pts, ok := source.PacketPTS(medi, pkt)
				if !ok {
					return false, false
				}

				ntp, ok := handleNTP(pkt)
				if !ok {
					return false, false
				}

				return (*subStream).WriteBufferedRTP(medi, forma, &unit.Unit{
					PTS:        pts,
					NTP:        ntp,
					RTPPackets: []*rtp.Packet{pkt},
				})
			}

			if buffered, ok := source.(bufferedSource); ok {
				switch forma.(type) {
				case *format.H264, *format.H265:
					buffered.OnPacketRTPBuffered(medi, forma, handle)
					continue
				}
			}
			source.OnPacketRTP(medi, forma, func(pkt *rtp.Packet) { handle(pkt) })
		}
	}
}
