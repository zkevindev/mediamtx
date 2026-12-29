package gb28181

import (
	"bytes"
	"encoding/binary"
	"fmt"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mpegts"
	"github.com/pion/rtp"
)

// Stream types from GB/T 28181, Annex C.
const (
	H264 = 0x1b
	H265 = 0x24
	PCMA = 0x90
	PCMU = 0x91
	AAC  = 0x0f
)

var packStart = []byte{0, 0, 1, 0xba}

// IsPackStart also accepts a pack start code split across RTP packets.
func IsPackStart(pkt *rtp.Packet) bool {
	return bytes.HasPrefix(pkt.Payload, packStart[:min(len(pkt.Payload), len(packStart))])
}

// Frame is an elementary stream frame with a 90 kHz timestamp.
type Frame struct {
	PTS  int64
	Data []byte
}

// Pack contains one video access unit and any accompanying audio frames.
type Pack struct {
	// Discontinuity marks a gap or broken PS data before this pack, even
	// when the same RTP packet contains other complete packs.
	Discontinuity bool
	VideoType     byte
	AudioType     byte
	Video         Frame
	Audio         []Frame
}

type streamMap struct {
	videoID, videoType byte
	audioID, audioType byte
}

// Probe only Annex B video with a valid SPS while no program map is available.
func videoWithoutMap(pes []byte) byte {
	if len(pes) < 3 || pes[0]&0xc0 != 0x80 || 3+int(pes[2]) >= len(pes) {
		return 0
	}
	var au h264.AnnexB
	if au.Unmarshal(pes[3+int(pes[2]):]) != nil {
		return 0
	}
	for _, nalu := range au {
		if len(nalu) < 3 {
			continue
		}
		if nalu[0]&0x9f == 7 && new(h264.SPS).Unmarshal(nalu) == nil {
			return H264
		}
		if nalu[0]&0xfe == 0x42 && new(h265.SPS).Unmarshal(nalu) == nil {
			return H265
		}
	}
	return 0
}

func parseMap(b []byte) (streamMap, error) {
	var m streamMap
	if len(b) < 10 {
		return m, fmt.Errorf("short program stream map")
	}
	// Skip program descriptors and exclude the trailing CRC.
	pos := 4 + int(binary.BigEndian.Uint16(b[2:]))
	if pos+2 > len(b)-4 || int(binary.BigEndian.Uint16(b[pos:])) != len(b)-pos-6 {
		return m, fmt.Errorf("invalid program stream map length")
	}
	for pos += 2; pos < len(b)-4; {
		if pos+4 > len(b)-4 {
			return m, fmt.Errorf("short stream descriptor")
		}
		typ, id := b[pos], b[pos+1]
		pos += 4 + int(binary.BigEndian.Uint16(b[pos+2:]))
		if pos > len(b)-4 {
			return m, fmt.Errorf("invalid stream descriptor length")
		}
		switch {
		case id >= 0xe0 && id <= 0xef && (typ == H264 || typ == H265):
			m.videoID, m.videoType = id, typ
		case id >= 0xc0 && id <= 0xdf && (typ == PCMA || typ == PCMU || typ == AAC):
			m.audioID, m.audioType = id, typ
		}
	}
	if m.videoType == 0 && m.audioType == 0 {
		return m, fmt.Errorf("no supported GB28181 tracks")
	}
	return m, nil
}

// Decoder reassembles ordered RTP payloads into MPEG-2 program stream packs.
// Its zero value is ready to use.
type Decoder struct {
	discontinuity bool
	lastSeq       uint16
	started       bool
	pending       []byte
	synced        bool
	streams       streamMap
	haveMap       bool
	pack          Pack
	audioSize     int
	clock         mpegts.TimeDecoder
	rtpBase       uint32
	ptsBase       int64
	haveBase      bool
}

func (d *Decoder) resetPack() {
	d.pack = Pack{}
	d.audioSize = 0
}

// Discontinuity reports damage after the last complete pack. The caller
// can start recovery immediately even if no more packets arrive.
func (d *Decoder) Discontinuity() bool {
	return d.discontinuity
}

func (d *Decoder) loseSync() {
	d.discontinuity = true
	d.synced = false
	d.resetPack()
}

func (d *Decoder) flush(packs *[]Pack) {
	if len(d.pack.Video.Data) != 0 || len(d.pack.Audio) != 0 {
		d.pack.Discontinuity = d.discontinuity
		d.discontinuity = false
		d.pack.VideoType = d.streams.videoType
		d.pack.AudioType = d.streams.audioType
		*packs = append(*packs, d.pack)
	}
	d.resetPack()
}

func (d *Decoder) parsePES(id byte, b []byte, ts uint32) error {
	if len(b) < 3 || b[0]&0xc0 != 0x80 || 3+int(b[2]) > len(b) {
		return fmt.Errorf("invalid PES header")
	}
	data := b[3+int(b[2]):]
	if len(data) == 0 {
		return nil
	}

	// Use the first PES timestamp for a video frame split across PES packets.
	if id == d.streams.videoID && len(d.pack.Video.Data)+len(data) > h264.MaxAccessUnitSize {
		return fmt.Errorf("video access unit is too large")
	}
	if id == d.streams.videoID && len(d.pack.Video.Data) != 0 {
		d.pack.Video.Data = append(d.pack.Video.Data, data...)
		return nil
	}

	var pts int64
	switch {
	case b[1]&0x80 != 0:
		if b[2] < 5 {
			return fmt.Errorf("short PES timestamp")
		}
		raw := int64(b[3]&0x0e)<<29 | int64(binary.BigEndian.Uint16(b[4:])>>1)<<15 |
			int64(binary.BigEndian.Uint16(b[6:])>>1)
		pts = d.clock.Decode(raw)
	case d.haveBase:
		pts = d.ptsBase + int64(int32(ts-d.rtpBase))
	default:
		pts = int64(ts)
	}
	d.ptsBase, d.rtpBase, d.haveBase = pts, ts, true

	if id == d.streams.videoID {
		d.pack.Video = Frame{PTS: pts, Data: bytes.Clone(data)}
	} else {
		d.audioSize += len(data)
		if d.audioSize > 1024*1024 || len(d.pack.Audio) >= 256 {
			return fmt.Errorf("too much audio in PS pack")
		}
		d.pack.Audio = append(d.pack.Audio, Frame{PTS: pts, Data: bytes.Clone(data)})
	}
	return nil
}

// Some muxers use a zero PES length for large video frames. Annex B
// start codes have the forbidden bit clear, unlike PS packet start codes.
// Only scan new bytes and the possible split start code from the last read.
func videoPacketSize(b []byte, previous int, marker bool) (int, error) {
	if len(b) < 9 || len(b) < 9+int(b[8]) {
		return 0, nil
	}
	start := 9 + int(b[8])
	for i := max(previous-3, start); i+3 < len(b); i++ {
		if b[i] == 0 && b[i+1] == 0 && b[i+2] == 1 && b[i+3] >= 0xb9 {
			return i, nil
		}
	}
	if len(b)-start > h264.MaxAccessUnitSize+3 {
		return 0, fmt.Errorf("video PES is too large")
	}
	if marker {
		return len(b), nil
	}
	return 0, nil
}

// consume handles one complete PS header or packet.
// A zero length means that the next RTP payload is needed.
func (d *Decoder) consume(b []byte, previous int, pkt *rtp.Packet, packs *[]Pack) (int, error) {
	if !d.synced {
		pos := bytes.Index(b, packStart)
		if pos < 0 {
			return max(0, len(b)-3), nil
		}
		if pos > 0 {
			return pos, nil
		}
	}
	if len(b) < 4 {
		return 0, nil
	}
	if b[0] != 0 || b[1] != 0 || b[2] != 1 {
		return 0, fmt.Errorf("invalid PS start code")
	}
	id := b[3]
	switch id {
	case 0xba:
		if len(b) < 14 {
			return 0, nil
		}
		size := 14 + int(b[13]&7)
		if len(b) < size {
			return 0, nil
		}
		d.flush(packs)
		d.synced = true
		return size, nil

	case 0xb9:
		d.flush(packs)
		d.synced = false
		return 4, nil
	}

	if len(b) < 6 {
		return 0, nil
	}
	size := 6 + int(binary.BigEndian.Uint16(b[4:]))
	if size == 6 && id >= 0xe0 && id <= 0xef {
		var err error
		size, err = videoPacketSize(b, previous, pkt.Marker)
		if size == 0 {
			return 0, err
		}
	}
	if len(b) < size {
		return 0, nil
	}
	if !d.haveMap && id >= 0xe0 && id <= 0xef && len(d.pack.Video.Data) == 0 {
		if typ := videoWithoutMap(b[6:size]); typ != 0 {
			d.streams = streamMap{videoID: id, videoType: typ}
		}
	}
	switch {
	case id == 0xbc:
		m, err := parseMap(b[6:size])
		if err != nil {
			return 0, err
		}
		d.streams = m
		d.haveMap = true

	case id != 0 && (id == d.streams.videoID || id == d.streams.audioID):
		if err := d.parsePES(id, b[6:size], pkt.Timestamp); err != nil {
			return 0, err
		}
	}
	return size, nil
}

// Decode accepts one RTP packet. Recoverable errors are returned alongside
// any complete packs, and the next pack start restores synchronization.
func (d *Decoder) Decode(pkt *rtp.Packet) ([]Pack, error) {
	var packs []Pack
	var lastErr error
	if d.started && pkt.SequenceNumber != d.lastSeq+1 {
		d.pending = nil
		d.loseSync()
		lastErr = fmt.Errorf("RTP sequence discontinuity")
	}
	d.started, d.lastSeq = true, pkt.SequenceNumber

	b := pkt.Payload
	previous := len(d.pending)
	buffered := previous != 0
	if buffered {
		b = append(d.pending, b...)
		d.pending = nil
	}
	for len(b) != 0 {
		n, err := d.consume(b, previous, pkt, &packs)
		previous = 0
		if err != nil {
			lastErr = err
			d.loseSync()
			b = b[1:]
			continue
		}
		if n == 0 {
			// Retain only the incomplete header or bounded PES.
			if buffered {
				d.pending = b
			} else {
				d.pending = bytes.Clone(b)
			}
			break
		}
		b = b[n:]
	}
	if pkt.Marker {
		if len(d.pending) != 0 {
			d.pending = nil
			d.loseSync()
			lastErr = fmt.Errorf("truncated PS pack")
		} else {
			// A marker ends the frame. Some cameras send subsequent audio
			// PES packets without repeating the PS pack header.
			d.flush(&packs)
		}
	}
	return packs, lastErr
}
