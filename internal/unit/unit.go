// Package unit contains the unit definition.
package unit

import (
	"reflect"
	"time"

	"github.com/pion/rtp"
)

// VideoFragments describes one immutable, non-key video NALU whose
// RTP headers will be written by an opted-in RTSP transport.
type VideoFragments struct {
	NALU                        []byte
	PayloadMaxSize, Count, Size int
	SSRC, Timestamp             uint32
	Sequence                    uint16
}

// Unit is an atomic unit of a stream.
type Unit struct {
	// relative time
	PTS int64

	// absolute time
	NTP time.Time

	// RTP packets
	RTPPackets []*rtp.Packet

	// True when the stream packetized the whole video access unit. An RTP
	// input can instead carry just the last packet of a fragmented frame.
	VideoPacketized bool
	VideoFragments  *VideoFragments

	// codec-dependent payload
	Payload Payload

	// Optional stream-computed H264/H265 timing and random-access metadata
	// shared across downstream muxers.
	HasVideoMeta bool
	RandomAccess bool
	DTS          int64

	avcc      *sharedAVCC
	webrtcRTP *sharedWebRTCRTP
}

// NilPayload checks whether the payload is nil.
func (u Unit) NilPayload() bool {
	return u.Payload == nil || reflect.ValueOf(u.Payload).IsNil()
}
