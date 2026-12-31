package gb28181

import (
	"encoding/binary"
	"fmt"
	"sync/atomic"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/rtptime"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/mpeg4audio"
	"github.com/pion/rtp"

	"github.com/bluenviron/mediamtx/internal/defs"
	"github.com/bluenviron/mediamtx/internal/protocols/gb28181"
	"github.com/bluenviron/mediamtx/internal/protocols/rtpmpegps"
	"github.com/bluenviron/mediamtx/internal/stream"
	"github.com/bluenviron/mediamtx/internal/unit"
)

type videoState struct {
	waiting               atomic.Bool
	skipped               atomic.Uint64
	gopTicks, offsetTicks atomic.Int64
	hasOffset             atomic.Bool
}

type session struct {
	setReady func(defs.PathSourceStaticSetReadyReq) defs.PathSourceStaticSetReadyRes
	onError  func(error)
	state    *videoState

	stream               *stream.SubStream
	video, audio         *description.Media
	videoType, audioType byte
	timeDecoder          rtptime.GlobalDecoder

	lastKey, lastVideo int64
	haveKey, haveVideo bool
	changing           bool
	pending            []*unit.Unit
	pendingSize        int
}

// writeRTP publishes a single PS track. Only the RTP clock is decoded, so the
// first packet can be a fragment of a pack or contain an unknown stream type.
func (s *session) writeRTP(pkt *rtp.Packet) error {
	if s.stream == nil {
		f := &format.Generic{PayloadTyp: pkt.PayloadType, RTPMa: rtpmpegps.RTPMap}
		if err := f.Init(); err != nil {
			return err
		}
		s.video = &description.Media{Type: description.MediaTypeVideo, Formats: []format.Format{f}}
		res := s.setReady(defs.PathSourceStaticSetReadyReq{
			Desc:          &description.Session{Medias: []*description.Media{s.video}},
			UseRTPPackets: true,
			ReplaceNTP:    true,
		})
		if res.Err != nil {
			return res.Err
		}
		s.stream = res.SubStream
		s.timeDecoder.Initialize()
	}

	forma := s.video.Formats[0]
	pts, _ := s.timeDecoder.Decode(forma, pkt)
	s.stream.WriteUnit(s.video, forma, &unit.Unit{PTS: pts, RTPPackets: []*rtp.Packet{pkt}})
	return nil
}

func (s *session) start(audioType byte, aac *mpeg4audio.AudioSpecificConfig) error {
	s.video, s.audio = nil, nil
	desc := &description.Session{}
	var vf, af format.Format
	switch s.videoType {
	case gb28181.H264:
		vf = &format.H264{PayloadTyp: 96, PacketizationMode: 1}
	case gb28181.H265:
		vf = &format.H265{PayloadTyp: 96}
	}
	if vf != nil {
		s.video = &description.Media{Type: description.MediaTypeVideo, Formats: []format.Format{vf}}
		desc.Medias = append(desc.Medias, s.video)
	}
	switch audioType {
	case gb28181.PCMA:
		af = &format.G711{PayloadTyp: 8, SampleRate: 8000, ChannelCount: 1}
	case gb28181.PCMU:
		af = &format.G711{PayloadTyp: 0, MULaw: true, SampleRate: 8000, ChannelCount: 1}
	case gb28181.AAC:
		if aac != nil {
			af = &format.MPEG4Audio{
				PayloadTyp: 97, Config: aac, SizeLength: 13, IndexLength: 3, IndexDeltaLength: 3,
			}
		}
	}
	if af != nil {
		s.audio = &description.Media{Type: description.MediaTypeAudio, Formats: []format.Format{af}}
		desc.Medias = append(desc.Medias, s.audio)
	}
	res := s.setReady(defs.PathSourceStaticSetReadyReq{Desc: desc, ReplaceNTP: true})
	if res.Err != nil {
		return res.Err
	}
	s.stream = res.SubStream
	if s.video != nil && s.audio != nil {
		// Both PES tracks use the same 90 kHz clock. Audio can start well
		// before the first decodable IRAP after a stream map change.
		s.stream.UseSharedClock(90000)
	}
	s.changing = false
	for _, u := range s.pending {
		s.stream.WriteUnit(s.video, vf, u)
	}
	s.pending, s.pendingSize = nil, 0
	return nil
}

// Retain parameter sets for the stream's format updater when a camera
// sends them before the keyframe. Count only access units with slices.
func retainParameters(au h264.AnnexB, hevc bool) (h264.AnnexB, bool) {
	params := au[:0]
	picture := false
	for _, nalu := range au {
		if hevc {
			typ := h265.NALUType((nalu[0] >> 1) & 0x3f)
			switch typ {
			case h265.NALUType_VPS_NUT, h265.NALUType_SPS_NUT, h265.NALUType_PPS_NUT:
				params = append(params, nalu)
			default:
				picture = picture || typ < 32
			}
		} else {
			typ := h264.NALUType(nalu[0] & 0x1f)
			switch typ {
			case h264.NALUTypeSPS, h264.NALUTypePPS:
				params = append(params, nalu)
			default:
				picture = picture || (typ >= h264.NALUTypeNonIDR && typ <= h264.NALUTypeIDR)
			}
		}
	}
	return params, picture
}

// videoUnit consumes the decoder-owned frame. After parsing, a four-byte
// Annex B start code can become the AVCC length without touching NALU bytes.
func (s *session) videoUnit(f gb28181.Frame) (*unit.Unit, error) {
	var au h264.AnnexB
	if err := au.Unmarshal(f.Data); err != nil {
		return nil, err
	}
	hevc := s.videoType == gb28181.H265
	if hevc {
		for _, nalu := range au {
			if len(nalu) < 2 {
				return nil, fmt.Errorf("short H265 NALU")
			}
		}
	}
	key := (hevc && h265.IsRandomAccess(au)) || (!hevc && h264.IsRandomAccess(au))
	if key {
		if s.haveKey {
			s.state.gopTicks.Store(f.PTS - s.lastKey)
		}
		s.lastKey, s.haveKey = f.PTS, true
	}
	if s.state.waiting.Load() {
		if key {
			s.state.waiting.Store(false)
		} else {
			var picture bool
			au, picture = retainParameters(au, hevc)
			if picture {
				s.state.skipped.Add(1)
			}
			if len(au) == 0 {
				return nil, nil
			}
		}
	}
	s.lastVideo, s.haveVideo = f.PTS, true
	u := &unit.Unit{PTS: f.PTS}
	if hevc {
		u.Payload = unit.PayloadH265(au)
	} else {
		u.Payload = unit.PayloadH264(au)
	}
	if len(au) == 1 && len(au[0]) > 0 && len(f.Data) == 4+len(au[0]) &&
		&f.Data[4] == &au[0][0] && binary.BigEndian.Uint32(f.Data) == 1 {
		binary.BigEndian.PutUint32(f.Data, uint32(len(au[0])))
		u.SetSingleAVCC(f.Data)
	}
	return u, nil
}

func audioUnit(typ byte, f gb28181.Frame) (*unit.Unit, *mpeg4audio.AudioSpecificConfig, error) {
	if typ != gb28181.AAC {
		return &unit.Unit{PTS: f.PTS * 8000 / 90000, Payload: unit.PayloadG711(f.Data)}, nil, nil
	}
	var packets mpeg4audio.ADTSPackets
	if err := packets.Unmarshal(f.Data); err != nil {
		return nil, nil, err
	}
	cfg := &mpeg4audio.AudioSpecificConfig{
		Type: packets[0].Type, SampleRate: packets[0].SampleRate, ChannelConfig: packets[0].ChannelConfig,
	}
	aus := make(unit.PayloadMPEG4Audio, len(packets))
	for i, p := range packets {
		if p.Type != cfg.Type || p.SampleRate != cfg.SampleRate || p.ChannelConfig != cfg.ChannelConfig {
			return nil, nil, fmt.Errorf("inconsistent AAC configuration")
		}
		aus[i] = p.AU
	}
	return &unit.Unit{PTS: f.PTS * int64(cfg.SampleRate) / 90000, Payload: aus}, cfg, nil
}

func (s *session) discardVideo() {
	s.pending, s.pendingSize = nil, 0
	s.haveKey, s.haveVideo = false, false
	s.state.gopTicks.Store(0)
	s.state.hasOffset.Store(false)
	s.state.waiting.Store(s.videoType != 0)
}

func (s *session) write(pack gb28181.Pack) error {
	if s.videoType != pack.VideoType || s.audioType != pack.AudioType {
		// Preserve a buffered keyframe across an audio-only map change.
		s.changing = true
		s.audioType = pack.AudioType
		s.state.hasOffset.Store(false)
		if s.videoType != pack.VideoType {
			s.videoType = pack.VideoType
			s.discardVideo()
		}
	}
	if pack.Discontinuity {
		s.discardVideo()
	}

	var video *unit.Unit
	if len(pack.Video.Data) != 0 {
		var err error
		video, err = s.videoUnit(pack.Video)
		if err != nil {
			s.onError(err)
			s.discardVideo()
		}
	}

	var aac *mpeg4audio.AudioSpecificConfig
	audio := make([]*unit.Unit, 0, len(pack.Audio))
	for _, f := range pack.Audio {
		u, cfg, err := audioUnit(pack.AudioType, f)
		if err != nil {
			s.onError(err)
			continue
		}
		if cfg != nil {
			if aac != nil && *aac != *cfg {
				// Do not write samples with different configurations into one track.
				audio = audio[:0]
			}
			aac = cfg
		}
		if s.haveVideo {
			s.state.offsetTicks.Store(f.PTS - s.lastVideo)
			s.state.hasOffset.Store(true)
		}
		audio = append(audio, u)
	}
	if video == nil && len(audio) == 0 {
		return nil
	}

	if s.stream != nil && !s.changing && len(audio) != 0 {
		// Late audio after the video-only fallback, or an AAC rate/layout change.
		s.changing = s.audio == nil || (aac != nil && *s.audio.Formats[0].(*format.MPEG4Audio).Config != *aac)
	}

	if s.stream == nil || s.changing {
		// Some cameras initially announce G.711 and switch to AAC on the first
		// audio PES. Keep the keyframe until audio arrives or the buffer fills.
		if s.audioType != 0 && len(audio) == 0 && len(s.pending) < 32 &&
			s.pendingSize+len(pack.Video.Data) <= h264.MaxAccessUnitSize {
			s.pending = append(s.pending, video)
			s.pendingSize += len(pack.Video.Data)
			return nil
		}
		// A camera can advertise G.711 in every PSM without sending audio PES.
		// Keep the advertised type for map comparisons, but expose only observed tracks.
		audioType := s.audioType
		if len(audio) == 0 {
			audioType = 0
		}
		if err := s.start(audioType, aac); err != nil {
			return err
		}
	}
	if video != nil {
		s.stream.WriteUnit(s.video, s.video.Formats[0], video)
	}
	if s.audio != nil {
		for _, u := range audio {
			s.stream.WriteUnit(s.audio, s.audio.Formats[0], u)
		}
	}
	return nil
}
