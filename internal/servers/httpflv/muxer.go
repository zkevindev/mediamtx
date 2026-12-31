// Package httpflv serves live streams over HTTP-FLV.
package httpflv

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/abema/go-mp4"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/mpeg4audio"

	"github.com/bluenviron/mediamtx/internal/auth"
	"github.com/bluenviron/mediamtx/internal/defs"
	"github.com/bluenviron/mediamtx/internal/protocols/audiotranscode"
	"github.com/bluenviron/mediamtx/internal/protocols/flv"
	"github.com/bluenviron/mediamtx/internal/servers/httplive"
	"github.com/bluenviron/mediamtx/internal/stream"
	"github.com/bluenviron/mediamtx/internal/unit"
)

// NewFormat selects the current HEVC framing mode when a reader connects.
func NewFormat(hevcMode func() string) httplive.Format {
	return httplive.Format{
		Name:       "HTTP-FLV",
		Extension:  ".flv",
		Protocol:   auth.ProtocolHTTPFLV,
		ReaderType: defs.APIPathReaderTypeHTTPFLVConn,
		NewMuxer: func(w http.ResponseWriter) httplive.Muxer {
			return &muxer{w: w, enhanced: hevcMode() == "enhanced"}
		},
	}
}

const (
	tagAudio = 8
	tagVideo = 9
)

var flvWritePool = sync.Pool{New: func() any { return new([]byte) }}

func appendFLVTag(dst []byte, typ byte, ts int64, prefix, data []byte) ([]byte, error) {
	size := len(prefix) + len(data)
	if size > 0xffffff {
		return dst, fmt.Errorf("FLV tag too large: %d bytes", size)
	}
	dst = slices.Grow(dst, 11+size+4)
	dst = append(dst,
		typ, byte(size>>16), byte(size>>8), byte(size),
		byte(ts>>16), byte(ts>>8), byte(ts), byte(ts>>24), 0, 0, 0,
	)
	dst = append(dst, prefix...)
	dst = append(dst, data...)
	dst = binary.BigEndian.AppendUint32(dst, uint32(11+size))
	return dst, nil
}

// The stream reader serializes audio and video callbacks for each connection.
type muxer struct {
	w             http.ResponseWriter
	rc            *http.ResponseController
	tagHeader     [19]byte // 11 bytes plus up to 8 bytes of codec-specific data
	tagBuf        [4096]byte
	pendingAudio  []byte
	enhanced      bool
	hevcParams    flv.HEVCParams
	audio         *format.MPEG4Audio
	audioConfig   []byte
	sps, pps      []byte
	extract       func([][]byte, int64) (int64, error)
	batching      bool
	deferredFlush bool
	needFlush     bool
	lastFlush     time.Time
	started       bool
	startMS       int64
}

func (m *muxer) HEVCMode() string {
	if m.enhanced {
		return "enhanced"
	}
	return "legacy"
}

func (m *muxer) Initialize(desc *description.Session, r *stream.Reader) error {
	r.BatchReplay = m.batchReplay
	var avc *format.H264
	var hevc *format.H265
	if media := desc.FindFormat(&avc); media != nil {
		d := &h264.DTSExtractor{}
		d.Initialize()
		m.extract = d.Extract
		r.OnData(media, avc, m.writeVideo)
	} else if media = desc.FindFormat(&hevc); media != nil {
		d := &h265.DTSExtractor{}
		d.Initialize()
		m.extract = d.Extract
		r.OnData(media, hevc, m.writeVideo)
	}
	m.audio = audiotranscode.FindAAC(desc, r, m.writeAudio)
	if m.audio != nil {
		if m.audio.Config == nil || m.audio.ClockRate() <= 0 {
			return fmt.Errorf("invalid AAC configuration")
		}
		var err error
		m.audioConfig, err = m.audio.Config.Marshal()
		if err != nil {
			return err
		}
	}
	if m.extract == nil && m.audio == nil {
		return fmt.Errorf("HTTP-FLV requires H264, H265 or AAC")
	}
	return nil
}

func (m *muxer) responseController() *http.ResponseController {
	if m.rc == nil {
		m.rc = http.NewResponseController(m.w)
	}
	return m.rc
}

// EnableDeferredFlush lets stream.Reader flush once after draining ready items.
// When a video track is present, small audio tags piggyback on the next video
// frame (up to 60ms) and are written together in a single HTTP chunk.
func (m *muxer) EnableDeferredFlush() func() error {
	m.deferredFlush = true
	return func() error {
		if !m.needFlush {
			return nil
		}
		if len(m.pendingAudio) != 0 {
			if _, err := m.w.Write(m.pendingAudio); err != nil {
				m.pendingAudio = m.pendingAudio[:0]
				return err
			}
			m.pendingAudio = m.pendingAudio[:0]
		}
		m.needFlush = false
		m.lastFlush = time.Now()
		return m.responseController().Flush()
	}
}

func (m *muxer) flushPendingAudio() error {
	if len(m.pendingAudio) == 0 {
		return nil
	}
	_, err := m.w.Write(m.pendingAudio)
	m.pendingAudio = m.pendingAudio[:0]
	return err
}

func (m *muxer) WriteHeader() error {
	m.w.Header().Set("Content-Type", "video/x-flv")
	var flags byte
	if m.extract != nil {
		flags |= 1
	}
	if m.audio != nil {
		flags |= 4
	}
	// FLV v1 header and PreviousTagSize0.
	header := [13]byte{'F', 'L', 'V', 1, flags, 0, 0, 0, 9, 0, 0, 0, 0}
	_, err := m.w.Write(header[:])
	if err != nil {
		return err
	}
	if m.audio != nil {
		audioCfgPrefix := [2]byte{0xaf, 0}
		err = m.writeTag(tagAudio, 0, audioCfgPrefix[:], m.audioConfig)
		if err != nil {
			return err
		}
	}
	m.needFlush = false
	m.lastFlush = time.Now()
	return m.responseController().Flush()
}

func (m *muxer) writeTag(typ byte, ts int64, prefix, data []byte) error {
	size := len(prefix) + len(data)
	if size > 0xffffff {
		return fmt.Errorf("FLV tag too large: %d bytes", size)
	}

	if m.deferredFlush && len(m.pendingAudio) != 0 {
		bufp := flvWritePool.Get().(*[]byte)
		buf := (*bufp)[:0]
		buf = append(buf, m.pendingAudio...)
		m.pendingAudio = m.pendingAudio[:0]
		var err error
		buf, err = appendFLVTag(buf, typ, ts, prefix, data)
		if err != nil {
			if cap(buf) <= 256<<10 {
				*bufp = buf[:0]
				flvWritePool.Put(bufp)
			}
			return err
		}
		_, err = m.w.Write(buf)
		if cap(buf) <= 256<<10 {
			*bufp = buf[:0]
			flvWritePool.Put(bufp)
		}
		return err
	}

	total := 11 + size + 4
	if total <= len(m.tagBuf) {
		buf := m.tagBuf[:total]
		buf[0] = typ
		buf[1] = byte(size >> 16)
		buf[2] = byte(size >> 8)
		buf[3] = byte(size)
		buf[4] = byte(ts >> 16)
		buf[5] = byte(ts >> 8)
		buf[6] = byte(ts)
		buf[7] = byte(ts >> 24)
		buf[8] = 0
		buf[9] = 0
		buf[10] = 0
		copy(buf[11:], prefix)
		copy(buf[11+len(prefix):], data)
		binary.BigEndian.PutUint32(buf[11+size:], uint32(11+size))
		_, err := m.w.Write(buf)
		return err
	}

	if m.deferredFlush && total <= 256<<10 {
		bufp := flvWritePool.Get().(*[]byte)
		buf, err := appendFLVTag((*bufp)[:0], typ, ts, prefix, data)
		if err == nil {
			_, err = m.w.Write(buf)
		}
		if cap(buf) <= 256<<10 {
			*bufp = buf[:0]
			flvWritePool.Put(bufp)
		}
		return err
	}

	// DataSize and the low part of Timestamp are 24-bit big-endian fields.
	m.tagHeader[0] = typ
	m.tagHeader[1] = byte(size >> 16)
	m.tagHeader[2] = byte(size >> 8)
	m.tagHeader[3] = byte(size)
	m.tagHeader[4] = byte(ts >> 16)
	m.tagHeader[5] = byte(ts >> 8)
	m.tagHeader[6] = byte(ts)
	m.tagHeader[7] = byte(ts >> 24)
	m.tagHeader[8] = 0
	m.tagHeader[9] = 0
	m.tagHeader[10] = 0
	n := 11 + copy(m.tagHeader[11:], prefix)
	if _, err := m.w.Write(m.tagHeader[:n]); err != nil {
		return err
	}
	if _, err := m.w.Write(data); err != nil {
		return err
	}
	binary.BigEndian.PutUint32(m.tagHeader[:4], uint32(11+size))
	_, err := m.w.Write(m.tagHeader[:4])
	return err
}

func (m *muxer) writeVideoConfig(ts int64, sps, pps []byte) error {
	if bytes.Equal(m.sps, sps) && bytes.Equal(m.pps, pps) {
		return nil
	}
	if len(sps) < 4 || len(sps) > 0xffff || len(pps) > 0xffff {
		return fmt.Errorf("invalid H264 parameter size")
	}

	// AVCDecoderConfigurationRecord with four-byte NALU lengths.
	config := []byte{1, sps[1], sps[2], sps[3], 0xff, 0xe1}
	config = binary.BigEndian.AppendUint16(config, uint16(len(sps)))
	config = append(config, sps...)
	config = append(config, 1)
	config = binary.BigEndian.AppendUint16(config, uint16(len(pps)))
	config = append(config, pps...)
	m.sps, m.pps = sps, pps
	return m.writeTag(tagVideo, ts, []byte{0x17, 0, 0, 0, 0}, config)
}

func (m *muxer) writeHEVCConfig(ts int64, params flv.HEVCParams) error {
	if m.hevcParams.Equal(params) {
		return nil
	}
	config, err := params.Config()
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	if _, err = mp4.Marshal(&buf, config, mp4.Context{}); err != nil {
		return err
	}
	m.hevcParams = params
	prefix := []byte{0x1c, 0, 0, 0, 0}
	if m.enhanced {
		prefix = []byte{0x90, 'h', 'v', 'c', '1'}
	}
	return m.writeTag(tagVideo, ts, prefix, buf.Bytes())
}

func videoPrefix(hevc, enhanced, key bool, cts int64) []byte {
	var dst [8]byte
	return append([]byte(nil), fillVideoPrefix(&dst, hevc, enhanced, key, cts)...)
}

func fillVideoPrefix(dst *[8]byte, hevc, enhanced, key bool, cts int64) []byte {
	frame := byte(0x20)
	if key {
		frame = 0x10
	}
	if hevc && enhanced {
		// Enhanced CodedFramesX omits the offset when DTS and PTS match.
		if cts == 0 {
			dst[0] = 0x83 | frame
			dst[1] = 'h'
			dst[2] = 'v'
			dst[3] = 'c'
			dst[4] = '1'
			return dst[:5]
		}
		dst[0] = 0x81 | frame
		dst[1] = 'h'
		dst[2] = 'v'
		dst[3] = 'c'
		dst[4] = '1'
		dst[5] = byte(cts >> 16)
		dst[6] = byte(cts >> 8)
		dst[7] = byte(cts)
		return dst[:8]
	}
	codec := byte(7)
	if hevc {
		codec = 12
	}
	dst[0] = frame | codec
	dst[1] = 1
	dst[2] = byte(cts >> 16)
	dst[3] = byte(cts >> 8)
	dst[4] = byte(cts)
	return dst[:5]
}

// During multi-GOP replay let net/http coalesce small tags and trailers
// in its existing buffer. Flush the first decodable frame immediately.
func (m *muxer) batchReplay(replay func() error) error {
	m.batching = true
	err := replay()
	m.batching = false
	if err != nil {
		return err
	}
	if err = m.flushPendingAudio(); err != nil {
		return err
	}
	m.needFlush = false
	m.lastFlush = time.Now()
	return m.responseController().Flush()
}

func (m *muxer) writeVideo(u *unit.Unit) error {
	if u.NilPayload() {
		return nil
	}
	var au [][]byte
	var key, hevc bool
	var params flv.HEVCParams
	switch v := u.Payload.(type) {
	case unit.PayloadH264:
		au = v
		if u.HasVideoMeta {
			key = u.RandomAccess
		} else {
			key = h264.IsRandomAccess(v)
		}
		// The stream prepends the current parameter sets to random access units.
		if key && (len(v) < 3 || h264.NALUType(v[0][0]&0x1f) != h264.NALUTypeSPS ||
			h264.NALUType(v[1][0]&0x1f) != h264.NALUTypePPS) {
			return nil
		}
	case unit.PayloadH265:
		au, hevc = v, true
		if u.HasVideoMeta {
			key = u.RandomAccess
		} else {
			key = h265.IsRandomAccess(v)
		}
		if key {
			var ok bool
			params, ok = flv.Params(au)
			if !ok {
				return nil
			}
		}
	default:
		return nil
	}
	first := !m.started
	if first && !key {
		return nil
	}
	var dts int64
	if u.HasVideoMeta {
		dts = u.DTS
	} else {
		var err error
		dts, err = m.extract(au, u.PTS)
		if err != nil {
			return err
		}
	}
	// Both video codecs use a 90 kHz clock. Keep a single origin for both tracks.
	if !m.started {
		m.started = true
		m.startMS = dts / 90
	}
	var skip int
	var err error
	ts := dts/90 - m.startMS
	if key {
		if hevc {
			err = m.writeHEVCConfig(ts, params)
			skip = 3
		} else {
			err = m.writeVideoConfig(ts, au[0], au[1])
			skip = 2
		}
		if err != nil {
			return err
		}
	}
	data, err := u.AVCC(skip)
	if err != nil {
		return err
	}
	cts := u.PTS/90 - dts/90
	if cts < -0x800000 || cts > 0x7fffff {
		return fmt.Errorf("FLV composition time out of range: %d", cts)
	}
	var prefixBuf [8]byte
	if err = m.writeTag(tagVideo, ts, fillVideoPrefix(&prefixBuf, hevc, m.enhanced, key, cts), data); err != nil {
		return err
	}
	if m.batching && !first {
		return nil
	}
	if m.deferredFlush && !first {
		m.needFlush = true
		return nil
	}
	m.needFlush = false
	m.lastFlush = time.Now()
	return m.responseController().Flush()
}

func (m *muxer) writeAudio(u *unit.Unit) error {
	if u.NilPayload() || (m.extract != nil && !m.started) {
		return nil
	}
	audioPrefix := [2]byte{0xaf, 1}
	for i, au := range u.Payload.(unit.PayloadMPEG4Audio) {
		pts := u.PTS + int64(i)*mpeg4audio.SamplesPerAccessUnit
		ms := pts * 1000 / int64(m.audio.ClockRate())
		if !m.started {
			m.started = true
			m.startMS = ms
		}
		if ms < m.startMS {
			continue
		}
		if m.deferredFlush && !m.batching && m.extract != nil {
			var err error
			m.pendingAudio, err = appendFLVTag(m.pendingAudio, tagAudio, ms-m.startMS, audioPrefix[:], au)
			if err != nil {
				return err
			}
			continue
		}
		if err := m.writeTag(tagAudio, ms-m.startMS, audioPrefix[:], au); err != nil {
			return err
		}
	}
	if m.batching && m.extract != nil {
		return nil
	}
	if m.deferredFlush {
		if m.extract == nil || len(m.pendingAudio) >= 2048 ||
			m.lastFlush.IsZero() || time.Since(m.lastFlush) >= 60*time.Millisecond {
			m.needFlush = true
		}
		return nil
	}
	m.needFlush = false
	m.lastFlush = time.Now()
	return m.responseController().Flush()
}
