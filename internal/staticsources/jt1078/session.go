package jt1078

import (
	"errors"
	"fmt"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/mpeg4audio"

	"github.com/bluenviron/mediamtx/internal/defs"
	"github.com/bluenviron/mediamtx/internal/protocols/jt1078"
	"github.com/bluenviron/mediamtx/internal/stream"
	"github.com/bluenviron/mediamtx/internal/unit"
)

type frame struct {
	packet *jt1078.Packet
	format format.Format
	key    bool
	unit   unit.Unit
}

func parseFrame(p *jt1078.Packet) (*frame, error) {
	f := &frame{packet: p}
	if p.Type < jt1078.Audio {
		var au h264.AnnexB
		if err := au.Unmarshal(p.Body); err != nil {
			return nil, err
		}
		switch p.PT {
		case jt1078.H264:
			f.format = &format.H264{PayloadTyp: 96, PacketizationMode: 1}
			f.unit.Payload = unit.PayloadH264(au)
			f.key = h264.IsRandomAccess(au)
		case jt1078.H265:
			for _, nal := range au {
				if len(nal) < 2 {
					return nil, errors.New("short H265 NALU")
				}
			}
			f.format = &format.H265{PayloadTyp: 96}
			f.unit.Payload = unit.PayloadH265(au)
			f.key = h265.IsRandomAccess(au)
		default:
			return nil, fmt.Errorf("unsupported video payload type %d", p.PT)
		}
		return f, nil
	}
	switch p.PT {
	case jt1078.PCMA, jt1078.PCMU:
		g := &format.G711{PayloadTyp: 8, SampleRate: 8000, ChannelCount: 1}
		if p.PT == jt1078.PCMU {
			g.PayloadTyp = 0
			g.MULaw = true
		}
		f.format = g
		data := p.Body
		// HiSilicon prefixes a block with 00 01, its length in words and 00.
		if len(data) > 4 && data[0] == 0 && data[1] == 1 && int(data[2])*2 == len(data)-4 && data[3] == 0 {
			data = data[4:]
		}
		f.unit.Payload = unit.PayloadG711(data)
	case jt1078.AAC:
		var packets mpeg4audio.ADTSPackets
		if err := packets.Unmarshal(p.Body); err != nil {
			return nil, err
		}
		cfg := &mpeg4audio.AudioSpecificConfig{
			Type: packets[0].Type, SampleRate: packets[0].SampleRate, ChannelConfig: packets[0].ChannelConfig,
		}
		aus := make(unit.PayloadMPEG4Audio, len(packets))
		for i, a := range packets {
			if a.Type != cfg.Type || a.SampleRate != cfg.SampleRate || a.ChannelConfig != cfg.ChannelConfig {
				return nil, errors.New("inconsistent AAC configuration")
			}
			aus[i] = a.AU
		}
		f.format = &format.MPEG4Audio{PayloadTyp: 97, Config: cfg, SizeLength: 13, IndexLength: 3, IndexDeltaLength: 3}
		f.unit.Payload = aus
	default:
		return nil, fmt.Errorf("unsupported audio payload type %d", p.PT)
	}
	return f, nil
}

type session struct {
	parent           parent
	stream           *stream.SubStream
	video, audio     *description.Media
	videoPT, audioPT byte
	pending          []*frame
	pendingSize      int
	waitKey          bool
	audioClock       audioClock
	base             uint64
}

func (s *session) write(f *frame) error {
	p := f.packet
	var changed bool
	if p.Type == jt1078.Audio {
		changed = s.audio == nil || s.audioPT != p.PT
		if !changed && p.PT == jt1078.AAC {
			changed = *s.audio.Formats[0].(*format.MPEG4Audio).Config != *f.format.(*format.MPEG4Audio).Config
		}
		if changed {
			s.audioClock = audioClock{}
			s.audioPT = p.PT
			s.audio = &description.Media{Type: description.MediaTypeAudio, Formats: []format.Format{f.format}}
		}
	} else {
		changed = s.video == nil || s.videoPT != p.PT
		if !f.key && (changed || s.waitKey) {
			return nil
		}
		s.waitKey = false
		if changed {
			s.videoPT = p.PT
			s.video = &description.Media{Type: description.MediaTypeVideo, Formats: []format.Format{f.format}}
		}
	}
	if s.stream == nil {
		// While probing, all buffered frames belong to the same track.
		// A codec switch must not send those units through a new format.
		if changed && len(s.pending) > 0 && (s.video == nil || s.audio == nil) {
			s.pending = nil
			s.pendingSize = 0
		}
		if len(s.pending) == 0 {
			s.base = p.Timestamp
		}
		s.pending = append(s.pending, f)
		s.pendingSize += len(p.Body)
		if (s.video == nil || s.audio == nil) && len(s.pending) < 32 && s.pendingSize < h264.MaxAccessUnitSize {
			return nil
		}
		return s.start()
	}
	if changed {
		if err := s.start(); err != nil {
			return err
		}
	}
	s.emit(f)
	return nil
}

func (s *session) start() error {
	desc := &description.Session{}
	if s.video != nil {
		desc.Medias = append(desc.Medias, s.video)
	}
	if s.audio != nil {
		desc.Medias = append(desc.Medias, s.audio)
	}
	res := s.parent.SetReady(defs.PathSourceStaticSetReadyReq{Desc: desc, ReplaceNTP: true})
	if res.Err != nil {
		return res.Err
	}
	s.stream = res.SubStream
	for _, f := range s.pending {
		s.emit(f)
	}
	s.pending = nil
	return nil
}

func (s *session) emit(f *frame) {
	m := s.video
	if f.packet.Type == jt1078.Audio {
		m = s.audio
	}
	forma := m.Formats[0]
	f.unit.PTS = int64(f.packet.Timestamp-s.base) * int64(forma.ClockRate()) / 1000
	if f.packet.Type == jt1078.Audio {
		f.unit.PTS = s.audioClock.adjust(f.unit.PTS, forma.ClockRate(), f.unit.Payload)
	}
	s.stream.WriteUnit(m, forma, &f.unit)
}

// Some terminals timestamp audio at send time and batch consecutive frames.
// Keep the sample clock for small jitter, but follow the device after a gap or seek.
type audioClock struct {
	started bool
	last    int64
	next    int64
}

func (c *audioClock) adjust(pts int64, rate int, payload unit.Payload) int64 {
	previous := c.last
	c.last = pts
	// A burst can lag the sample clock by many frames. Detect backward
	// seeks against the previous wire timestamp, not the corrected clock.
	tolerance := int64(rate) / 2
	if c.started && pts >= previous-tolerance && pts <= c.next+tolerance {
		pts = c.next
	}
	c.started = true
	switch v := payload.(type) {
	case unit.PayloadG711:
		c.next = pts + int64(len(v))
	case unit.PayloadMPEG4Audio:
		c.next = pts + int64(len(v))*mpeg4audio.SamplesPerAccessUnit
	}
	return pts
}
