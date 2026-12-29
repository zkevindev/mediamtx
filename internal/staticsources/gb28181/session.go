package gb28181

import (
	"fmt"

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

type session struct {
	setReady func(defs.PathSourceStaticSetReadyReq) defs.PathSourceStaticSetReadyRes
	onError  func(error)
	receiver *Receiver

	stream               *stream.SubStream
	video, audio         *description.Media
	videoType, audioType byte
	timeDecoder          rtptime.GlobalDecoder

	recovering  bool
	changing    bool
	pending     []*unit.Unit
	pendingSize int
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
	s.changing = false
	for _, u := range s.pending {
		s.stream.WriteUnit(s.video, vf, u)
	}
	s.pending, s.pendingSize = nil, 0
	return nil
}

func videoUnit(typ byte, f gb28181.Frame) (*unit.Unit, error) {
	var au h264.AnnexB
	if err := au.Unmarshal(f.Data); err != nil {
		return nil, err
	}
	if typ == gb28181.H265 {
		for _, nalu := range au {
			if len(nalu) < 2 {
				return nil, fmt.Errorf("short H265 NALU")
			}
		}
		return &unit.Unit{PTS: f.PTS, Payload: unit.PayloadH265(au)}, nil
	}
	return &unit.Unit{PTS: f.PTS, Payload: unit.PayloadH264(au)}, nil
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

func randomAccess(video *unit.Unit) bool {
	switch au := video.Payload.(type) {
	case unit.PayloadH264:
		return h264.IsRandomAccess(au)
	case unit.PayloadH265:
		return h265.IsRandomAccess(au)
	}
	return false
}

func (s *session) lostPacket() {
	if s.videoType != 0 {
		s.recovering = true
		s.pending, s.pendingSize = nil, 0
		if s.receiver != nil {
			s.receiver.waitingKeyFrame.Store(true)
		}
	}
}

func (s *session) updateKeyFrameState(video *unit.Unit) {
	wasWaiting := s.receiver.WaitingKeyFrame()
	waiting := wasWaiting
	// A buffered keyframe survives changes to the initial audio map.
	// A video codec change clears that buffer before we get here.
	if (s.stream == nil || s.changing) && len(s.pending) == 0 {
		waiting = s.videoType != 0
	}
	if waiting && video != nil {
		waiting = !randomAccess(video)
	}
	if waiting != wasWaiting {
		s.receiver.waitingKeyFrame.Store(waiting)
	}
}

func (s *session) write(pack gb28181.Pack) error {
	if s.videoType != pack.VideoType || s.audioType != pack.AudioType {
		// Keep the listener and RTP decoder alive across codec changes.
		// Publish a fresh description only after observing the new tracks.
		s.changing = true
		if s.videoType != pack.VideoType {
			s.pending, s.pendingSize = nil, 0
		}
		s.videoType, s.audioType = pack.VideoType, pack.AudioType
	}

	var video *unit.Unit
	if len(pack.Video.Data) != 0 {
		var err error
		video, err = videoUnit(pack.VideoType, pack.Video)
		if err != nil {
			s.onError(err)
		}
	}

	if s.recovering && video != nil {
		if randomAccess(video) {
			s.recovering = false
		} else {
			video = nil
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
		audio = append(audio, u)
	}
	if video == nil && len(audio) == 0 {
		return nil
	}

	if s.stream != nil && !s.changing && len(audio) != 0 {
		// Late audio after the video-only fallback, or an AAC rate/layout change.
		s.changing = s.audio == nil || (aac != nil && *s.audio.Formats[0].(*format.MPEG4Audio).Config != *aac)
	}

	if s.receiver != nil {
		s.updateKeyFrameState(video)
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
