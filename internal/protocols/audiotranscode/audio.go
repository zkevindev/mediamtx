// Package audiotranscode implements audio fallbacks for GB28181 readers.
// Each reader owns its codec state and runs conversion on its own queue.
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

// AACFormat returns the output format without changing the source description.
func AACFormat(r *stream.Reader, f format.Format) *format.MPEG4Audio {
	switch v := f.(type) {
	case *format.MPEG4Audio:
		return v
	case *format.G711:
		if r.GB28181 && v.SampleRate == 8000 && v.ChannelCount == 1 {
			return &format.MPEG4Audio{Config: &mpeg4audio.AudioSpecificConfig{
				Type: mpeg4audio.ObjectTypeAACLC, SampleRate: 8000, ChannelConfig: 1,
			}}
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
		if aac = AACFormat(r, g); aac != nil {
			r.OnData(media, g, ToAAC(r, g, cb))
		}
	}
	return aac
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

// ToAAC wraps a reader callback when G.711 needs conversion to AAC-LC.
func ToAAC(r *stream.Reader, f format.Format, cb stream.OnDataFunc) stream.OnDataFunc {
	g, ok := f.(*format.G711)
	if !ok {
		return cb
	}
	law := "pcma"
	if g.MULaw {
		law = "pcmu"
	}
	var enc *api.UniversalAACEncoder
	var clock timeline
	closeCodec := func() {
		if enc != nil {
			_ = enc.Close()
			enc = nil
		}
	}
	r.OnClose(closeCodec)
	return func(u *unit.Unit) error {
		if u.NilPayload() {
			return nil
		}
		data := u.Payload.(unit.PayloadG711)
		if clock.input(u, int64(len(data)), 8000, 8000) {
			closeCodec()
			var err error
			enc, err = api.NewG711ToAACEncoder(law, 1, 8000)
			if err != nil {
				return err
			}
		}
		buf, err := enc.Encode(data)
		if err != nil || len(buf) == 0 {
			return err
		}
		var packets mpeg4audio.ADTSPackets
		if err = packets.Unmarshal(buf); err != nil {
			return err
		}
		for _, pkt := range packets {
			if err = cb(&unit.Unit{PTS: clock.pts, NTP: clock.ntp, Payload: unit.PayloadMPEG4Audio{pkt.AU}}); err != nil {
				return err
			}
			clock.advance(mpeg4audio.SamplesPerAccessUnit, 8000)
		}
		return nil
	}
}

// ToOpus converts ADTS-compatible AAC-LC to individual raw Opus packets.
func ToOpus(r *stream.Reader, cfg *mpeg4audio.AudioSpecificConfig,
	write func(int64, time.Time, []byte) error,
) stream.OnDataFunc {
	var dec *api.AACStreamDecoder
	var enc *api.PCMToOpusEncoder
	var clock timeline
	var channels uint8
	closeCodecs := func() {
		if enc != nil {
			_ = enc.Close()
			enc = nil
		}
		if dec != nil {
			_ = dec.Close()
			dec = nil
		}
	}
	r.OnClose(closeCodecs)
	return func(u *unit.Unit) error {
		if u.NilPayload() {
			return nil
		}
		aus := u.Payload.(unit.PayloadMPEG4Audio)
		if clock.input(u, int64(len(aus))*mpeg4audio.SamplesPerAccessUnit, int64(cfg.SampleRate), 48000) {
			closeCodecs()
			var err error
			dec, err = api.NewAACStreamDecoder(api.AACDecoderConfig{
				Transport:  api.AACTransportADTS,
				SampleRate: uint32(cfg.SampleRate), Channels: cfg.ChannelConfig, DisableImplicitSBR: true,
			})
			if err != nil {
				return err
			}
		}
		for _, au := range aus {
			adts, err := (mpeg4audio.ADTSPackets{{
				Type: cfg.Type, SampleRate: cfg.SampleRate, ChannelConfig: cfg.ChannelConfig, AU: au,
			}}).Marshal()
			if err != nil {
				return err
			}
			pcm, err := dec.DecodeChunk(adts)
			if err != nil {
				return err
			}
			if len(pcm.PCM) == 0 {
				continue
			}
			if enc == nil {
				channels = pcm.Channels
				enc, err = api.NewPCMToOpusEncoder(api.PCMToOpusConfig{
					InputSampleRate: pcm.SampleRate,
					InputChannels:   channels, SampleRate: 48000, Channels: cfg.ChannelConfig, BitDepth: 16,
				})
				if err != nil {
					return err
				}
			}
			if pcm.SampleRate != uint32(cfg.SampleRate) || pcm.Channels != channels {
				return fmt.Errorf("AAC output format changed")
			}
			packets, err := enc.Encode(pcm.PCM)
			if err != nil {
				return err
			}
			for _, pkt := range packets {
				if err = write(clock.pts, clock.ntp, pkt); err != nil {
					return err
				}
				clock.advance(opus.PacketDuration2(pkt), 48000)
			}
		}
		return nil
	}
}
