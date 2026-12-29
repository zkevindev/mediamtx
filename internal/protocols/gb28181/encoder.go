package gb28181

import (
	"encoding/binary"
	"fmt"

	"github.com/pion/rtp"
)

const (
	// DefaultPayloadType is the standard GB/T 28181 PS RTP payload type.
	DefaultPayloadType = 96
	// DefaultMaxPayloadSize leaves room for IP, UDP and RTP headers within a 1500-byte MTU.
	DefaultMaxPayloadSize = 1400

	videoStreamID    = 0xe0
	audioStreamID    = 0xc0
	maxPESPayload    = 65000
	audioPSMInterval = 50
)

var mpegCRC32Table = func() [256]uint32 {
	var table [256]uint32
	for i := range 256 {
		crc := uint32(i) << 24
		for range 8 {
			if crc&0x80000000 != 0 {
				crc = (crc << 1) ^ 0x04c11db7
			} else {
				crc <<= 1
			}
		}
		table[i] = crc
	}
	return table
}()

func mpegCRC32(b []byte) uint32 {
	crc := uint32(0xffffffff)
	for _, v := range b {
		crc = (crc << 8) ^ mpegCRC32Table[byte(crc>>24)^v]
	}
	return crc
}

// Encoder muxes elementary frames into MPEG-2 Program Stream packs and splits them into RTP packets.
type Encoder struct {
	SSRC           uint32
	PayloadType    uint8
	MaxPayloadSize int
	VideoType      byte
	AudioType      byte

	seq        uint16
	psmSent    bool
	version    byte
	audioCount uint64
	muxBuf     []byte
	packetized []*rtp.Packet
}

// ChangeTracks announces a new stream map without resetting the RTP sequence.
func (e *Encoder) ChangeTracks(video, audio byte) {
	e.VideoType, e.AudioType = video, audio
	e.psmSent = false
	e.audioCount = 0
	e.version = (e.version + 1) & 31
}

// EncodeVideo encodes a single video access unit (Annex B) into PS-over-RTP packets.
// Keyframes include a System Header and Program Stream Map as required by GB/T 28181 Annex C.
func (e *Encoder) EncodeVideo(pts, dts int64, annexB []byte, keyframe bool) ([]*rtp.Packet, error) {
	if e.VideoType == 0 {
		return nil, fmt.Errorf("video track not configured")
	}
	if len(annexB) == 0 {
		return nil, nil
	}

	e.muxBuf = e.muxBuf[:0]
	e.appendPackHeader(dts)
	if keyframe || !e.psmSent {
		e.appendSystemHeader()
		e.appendPSM()
		e.psmSent = true
	}
	e.appendPES(videoStreamID, pts, dts, annexB)

	return e.packetize(uint32(pts)), nil
}

// EncodeAudio encodes a single audio payload (G.711 PCM or AAC ADTS) into PS-over-RTP packets.
func (e *Encoder) EncodeAudio(pts int64, data []byte) ([]*rtp.Packet, error) {
	if e.AudioType == 0 {
		return nil, fmt.Errorf("audio track not configured")
	}
	if len(data) == 0 {
		return nil, nil
	}

	e.muxBuf = e.muxBuf[:0]
	e.appendPackHeader(pts)
	// For audio-only streams, repeat System Header and PSM periodically so late receivers
	// or peers recovering from UDP packet loss can resynchronize promptly.
	if !e.psmSent || (e.VideoType == 0 && e.audioCount%audioPSMInterval == 0) {
		e.appendSystemHeader()
		e.appendPSM()
		e.psmSent = true
	}
	e.audioCount++
	e.appendPES(audioStreamID, pts, pts, data)

	return e.packetize(uint32(pts)), nil
}

func (e *Encoder) appendPackHeader(scr int64) {
	// ISO/IEC 13818-1 Table 2-33: MPEG-2 Program Stream pack header (14 bytes, 0 stuffing).
	s := uint64(scr) & 0x1ffffffff
	e.muxBuf = append(e.muxBuf,
		0x00, 0x00, 0x01, 0xba,
		0x44|byte((s>>27)&0x38)|byte((s>>28)&0x03),
		byte(s>>20),
		0x04|byte((s>>12)&0xf8)|byte((s>>13)&0x03),
		byte(s>>5),
		0x04|byte((s&0x1f)<<3),
		0x01,             // scr_ext=0, marker=1
		0x00, 0x00, 0x03, // program_mux_rate=0, marker bits=11
		0xf8, // reserved=11111, pack_stuffing_length=0
	)
}

func (e *Encoder) appendSystemHeader() {
	// Fixed 6-byte body + 3 bytes per declared stream.
	streamCount := 0
	if e.VideoType != 0 {
		streamCount++
	}
	if e.AudioType != 0 {
		streamCount++
	}
	headerLen := uint16(6 + 3*streamCount)
	audioBound := byte(0)
	if e.AudioType != 0 {
		audioBound = 1
	}
	videoBound := byte(0)
	if e.VideoType != 0 {
		videoBound = 1
	}

	e.muxBuf = append(e.muxBuf,
		0x00, 0x00, 0x01, 0xbb,
		byte(headerLen>>8), byte(headerLen),
		0x80, 0x00, 0x01, // marker + rate_bound=0 + marker
		audioBound<<2,   // audio_bound + fixed_flag=0 + CSPS_flag=0
		0x20|videoBound, // system_audio_lock=0, system_video_lock=0, marker=1, video_bound
		0x7f,            // packet_rate_restriction_flag=0, reserved=0x7f
	)
	if e.VideoType != 0 {
		e.muxBuf = append(e.muxBuf, videoStreamID, 0xe0, 0x20)
	}
	if e.AudioType != 0 {
		e.muxBuf = append(e.muxBuf, audioStreamID, 0xc0, 0x20)
	}
}

func (e *Encoder) appendPSM() {
	start := len(e.muxBuf)
	esMapLen := uint16(0)
	if e.VideoType != 0 {
		esMapLen += 4
	}
	if e.AudioType != 0 {
		esMapLen += 4
	}
	// Body: 2 (flags) + 2 (program_stream_info_len) + 2 (es_map_len) + esMapLen + 4 (CRC32).
	psmLen := uint16(10) + esMapLen
	e.muxBuf = append(e.muxBuf,
		0x00, 0x00, 0x01, 0xbc,
		byte(psmLen>>8), byte(psmLen),
		0xe0|((e.version+1)&31), 0xff, // current_next_indicator, version, marker
		0x00, 0x00, // program_stream_info_length=0
		byte(esMapLen>>8), byte(esMapLen),
	)
	if e.VideoType != 0 {
		e.muxBuf = append(e.muxBuf, e.VideoType, videoStreamID, 0x00, 0x00)
	}
	if e.AudioType != 0 {
		e.muxBuf = append(e.muxBuf, e.AudioType, audioStreamID, 0x00, 0x00)
	}
	crc := mpegCRC32(e.muxBuf[start:])
	e.muxBuf = binary.BigEndian.AppendUint32(e.muxBuf, crc)
}

func appendTimestamp(dst []byte, prefix byte, ts int64) []byte {
	t := uint64(ts) & 0x1ffffffff
	return append(dst,
		prefix|byte((t>>29)&0x0e)|0x01,
		byte(t>>22),
		byte((t>>14)&0xfe)|0x01,
		byte(t>>7),
		byte((t<<1)&0xfe)|0x01,
	)
}

func (e *Encoder) appendPES(streamID byte, pts, dts int64, payload []byte) {
	first := true
	for len(payload) > 0 {
		chunkLen := min(len(payload), maxPESPayload)
		chunk := payload[:chunkLen]
		payload = payload[chunkLen:]

		var flags byte
		var headerDataLen byte
		if first {
			if pts != dts {
				flags = 0xc0
				headerDataLen = 10
			} else {
				flags = 0x80
				headerDataLen = 5
			}
			first = false
		}

		pesLen := uint16(3 + int(headerDataLen) + len(chunk))
		e.muxBuf = append(e.muxBuf,
			0x00, 0x00, 0x01, streamID,
			byte(pesLen>>8), byte(pesLen),
			0x80, // marker '10'
			flags,
			headerDataLen,
		)
		switch flags {
		case 0x80:
			e.muxBuf = appendTimestamp(e.muxBuf, 0x20, pts)
		case 0xc0:
			e.muxBuf = appendTimestamp(e.muxBuf, 0x30, pts)
			e.muxBuf = appendTimestamp(e.muxBuf, 0x10, dts)
		}
		e.muxBuf = append(e.muxBuf, chunk...)
	}
}

func (e *Encoder) packetize(ts uint32) []*rtp.Packet {
	maxSize := e.MaxPayloadSize
	if maxSize <= 0 {
		maxSize = DefaultMaxPayloadSize
	}
	pt := e.PayloadType
	if pt == 0 {
		pt = DefaultPayloadType
	}

	e.packetized = e.packetized[:0]
	data := e.muxBuf
	for len(data) > 0 {
		n := min(len(data), maxSize)
		chunk := make([]byte, n)
		copy(chunk, data[:n])
		data = data[n:]

		e.packetized = append(e.packetized, &rtp.Packet{
			Version:        2,
			PayloadType:    pt,
			SequenceNumber: e.seq,
			Timestamp:      ts,
			SSRC:           e.SSRC,
			Marker:         len(data) == 0,
			Payload:        chunk,
		})
		e.seq++
	}
	return e.packetized
}
