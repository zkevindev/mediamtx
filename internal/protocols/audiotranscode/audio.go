// Package audiotranscode implements audio fallbacks for camera readers.
// Readers of the same source track share the codec and its timeline.
package audiotranscode

import (
	"fmt"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/mpeg4audio"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/opus"
	"github.com/lalmax-pro/go-audiokit/api"

	"github.com/bluenviron/mediamtx/internal/stream"
	"github.com/bluenviron/mediamtx/internal/unit"
)

// SetupAAC selects the native track or requests shared conversion of camera G.711.
func SetupAAC(r *stream.Reader, f format.Format) *format.MPEG4Audio {
	switch v := f.(type) {
	case *format.MPEG4Audio:
		return v
	case *format.G711:
		if r.CameraSource && v.SampleRate == 8000 && v.ChannelCount == 1 {
			aac := &format.MPEG4Audio{Config: &mpeg4audio.AudioSpecificConfig{
				Type: mpeg4audio.ObjectTypeAACLC, SampleRate: 8000, ChannelConfig: 1,
			}}
			r.TranscodeAudio(v, aac, func() stream.AudioTranscoder {
				return &toAAC{muLaw: v.MULaw}
			})
			return aac
		}
	}
	return nil
}

// FindAAC selects native AAC first and otherwise looks for convertible G.711.
func FindAAC(desc *description.Session, r *stream.Reader, cb stream.OnDataFunc) *format.MPEG4Audio {
	var aac *format.MPEG4Audio
	if media := desc.FindFormat(&aac); media != nil {
		r.OnData(media, aac, cb)
		return aac
	}
	var g *format.G711
	if media := desc.FindFormat(&g); media != nil {
		if aac = SetupAAC(r, g); aac != nil {
			r.OnData(media, g, cb)
		}
	}
	return aac
}

// SetupOpus requests shared conversion of mono or stereo camera AAC-LC.
func SetupOpus(r *stream.Reader, aac *format.MPEG4Audio) bool {
	cfg := aac.Config
	if !r.CameraSource || cfg == nil || cfg.Type != mpeg4audio.ObjectTypeAACLC || cfg.SampleRate <= 0 ||
		(cfg.ChannelConfig != 1 && cfg.ChannelConfig != 2) {
		return false
	}

	r.TranscodeAudio(aac, &format.Opus{ChannelCount: int(cfg.ChannelConfig)}, func() stream.AudioTranscoder {
		return &toOpus{config: *cfg}
	})
	return true
}

// timeline advances by the encoded sample count even when a single input
// yields zero or many frames. Re-anchor on a discontinuity in the input.
type timeline struct {
	initialized bool
	nextInput   int64
	pts         int64
	ntp         time.Time
}

func (t *timeline) input(u *unit.Unit, samples int64, inRate, outRate int64) bool {
	reset := !t.initialized || u.PTS-t.nextInput > inRate/2 || u.PTS-t.nextInput < -inRate/2
	if reset {
		t.initialized = true
		t.pts = u.PTS * outRate / inRate
		t.ntp = u.NTP
	}
	t.nextInput = u.PTS + samples
	return reset
}

func (t *timeline) advance(n, rate int64) {
	t.pts += n
	t.ntp = t.ntp.Add(time.Duration(n) * time.Second / time.Duration(rate))
}

type toAAC struct {
	muLaw bool
	enc   *api.UniversalAACEncoder
	clock timeline
}

func (c *toAAC) Close() {
	if c.enc != nil {
		_ = c.enc.Close()
		c.enc = nil
	}
}

func (c *toAAC) Transcode(u *unit.Unit) ([]*unit.Unit, error) {
	if u.NilPayload() {
		return nil, nil
	}
	data := u.Payload.(unit.PayloadG711)
	if c.clock.input(u, int64(len(data)), 8000, 8000) {
		c.Close()
		law := "pcma"
		if c.muLaw {
			law = "pcmu"
		}
		var err error
		c.enc, err = api.NewG711ToAACEncoder(law, 1, 8000)
		if err != nil {
			return nil, err
		}
	}

	buf, err := c.enc.Encode(data)
	if err != nil || len(buf) == 0 {
		return nil, err
	}
	var packets mpeg4audio.ADTSPackets
	if err = packets.Unmarshal(buf); err != nil {
		return nil, err
	}
	out := make([]*unit.Unit, len(packets))
	for i, pkt := range packets {
		out[i] = &unit.Unit{PTS: c.clock.pts, NTP: c.clock.ntp, Payload: unit.PayloadMPEG4Audio{pkt.AU}}
		c.clock.advance(mpeg4audio.SamplesPerAccessUnit, 8000)
	}
	return out, nil
}

type toOpus struct {
	config   mpeg4audio.AudioSpecificConfig
	dec      *api.AACStreamDecoder
	enc      *api.PCMToOpusEncoder
	clock    timeline
	channels uint8
}

func (c *toOpus) Close() {
	if c.enc != nil {
		_ = c.enc.Close()
		c.enc = nil
	}
	if c.dec != nil {
		_ = c.dec.Close()
		c.dec = nil
	}
}

func (c *toOpus) Transcode(u *unit.Unit) ([]*unit.Unit, error) {
	if u.NilPayload() {
		return nil, nil
	}
	cfg := c.config
	aus := u.Payload.(unit.PayloadMPEG4Audio)
	if c.clock.input(u, int64(len(aus))*mpeg4audio.SamplesPerAccessUnit, int64(cfg.SampleRate), 48000) {
		c.Close()
		var err error
		c.dec, err = api.NewAACStreamDecoder(api.AACDecoderConfig{
			Transport:  api.AACTransportADTS,
			SampleRate: uint32(cfg.SampleRate), Channels: cfg.ChannelConfig, DisableImplicitSBR: true,
		})
		if err != nil {
			return nil, err
		}
	}

	var out []*unit.Unit
	for _, au := range aus {
		adts, err := (mpeg4audio.ADTSPackets{{
			Type: cfg.Type, SampleRate: cfg.SampleRate, ChannelConfig: cfg.ChannelConfig, AU: au,
		}}).Marshal()
		if err != nil {
			return nil, err
		}
		pcm, err := c.dec.DecodeChunk(adts)
		if err != nil {
			return nil, err
		}
		if len(pcm.PCM) == 0 {
			continue
		}
		if c.enc == nil {
			c.channels = pcm.Channels
			c.enc, err = api.NewPCMToOpusEncoder(api.PCMToOpusConfig{
				InputSampleRate: pcm.SampleRate,
				InputChannels:   c.channels, SampleRate: 48000, Channels: cfg.ChannelConfig, BitDepth: 16,
			})
			if err != nil {
				return nil, err
			}
		}
		if pcm.SampleRate != uint32(cfg.SampleRate) || pcm.Channels != c.channels {
			return nil, fmt.Errorf("AAC output format changed")
		}
		packets, err := c.enc.Encode(pcm.PCM)
		if err != nil {
			return nil, err
		}
		for _, pkt := range packets {
			out = append(out, &unit.Unit{PTS: c.clock.pts, NTP: c.clock.ntp, Payload: unit.PayloadOpus{pkt}})
			c.clock.advance(opus.PacketDuration2(pkt), 48000)
		}
	}
	return out, nil
}
