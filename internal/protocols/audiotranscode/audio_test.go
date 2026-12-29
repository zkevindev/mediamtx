package audiotranscode

import (
	"bytes"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/opus"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/stream"
	"github.com/bluenviron/mediamtx/internal/test"
	"github.com/bluenviron/mediamtx/internal/unit"
)

func TestAudioFallback(t *testing.T) {
	for _, mu := range []bool{false, true} {
		g := &format.G711{MULaw: mu, SampleRate: 8000, ChannelCount: 1}
		require.Nil(t, SetupAAC(&stream.Reader{}, g))
		r := &stream.Reader{CameraSource: true}
		f := SetupAAC(r, g)
		require.NotNil(t, f)
		require.Same(t, f, SetupAAC(r, f))
		require.False(t, SetupOpus(&stream.Reader{}, f))
		require.True(t, SetupOpus(r, f))

		base := time.Unix(100, 0)
		var n, m int64
		aac := &toAAC{muLaw: mu}
		defer aac.Close()
		enc := &toOpus{config: *f.Config}
		defer enc.Close()
		empty, emptyErr := aac.Transcode(&unit.Unit{})
		require.NoError(t, emptyErr)
		require.Empty(t, empty)
		// Fragmented samples, then multiple AAC frames in a single packet.
		var offset int64
		for _, size := range []int{160, 160, 704, 4096, 4096} {
			frames, err := aac.Transcode(&unit.Unit{
				PTS: 8000 + offset, NTP: base.Add(time.Duration(offset) * time.Second / 8000),
				Payload: unit.PayloadG711(bytes.Repeat([]byte{0xd5, 0x34}, size/2)),
			})
			require.NoError(t, err)
			for _, frame := range frames {
				require.Equal(t, 8000+n*1024, frame.PTS)
				require.Equal(t, base.Add(time.Duration(n)*128*time.Millisecond), frame.NTP)
				n++
				packets, err2 := enc.Transcode(frame)
				require.NoError(t, err2)
				for _, pkt := range packets {
					require.Equal(t, 48000+m*960, pkt.PTS)
					require.Equal(t, base.Add(time.Duration(m)*20*time.Millisecond), pkt.NTP)
					require.EqualValues(t, 960, opus.PacketDuration2(pkt.Payload.(unit.PayloadOpus)[0]))
					m++
				}
			}
			offset += int64(size)
		}
		require.Positive(t, n)
		require.Positive(t, m)
	}
}

func TestTimelineDiscontinuity(t *testing.T) {
	var clock timeline
	require.True(t, clock.input(&unit.Unit{PTS: 8000}, 160, 8000, 48000))
	require.False(t, clock.input(&unit.Unit{PTS: 8161}, 160, 8000, 48000))
	require.True(t, clock.input(&unit.Unit{PTS: 24000}, 160, 8000, 48000))
	require.EqualValues(t, 144000, clock.pts)
}

func TestSharedAudioFallback(t *testing.T) {
	g := &format.G711{PayloadTyp: 8, SampleRate: 8000, ChannelCount: 1}
	aac := SetupAAC(&stream.Reader{CameraSource: true}, g)
	aac.PayloadTyp, aac.SizeLength, aac.IndexLength, aac.IndexDeltaLength = 96, 13, 3, 3

	// The first subscriber uses the HTTP track selector, the second uses the
	// per-format setup used by HLS and MPEG-TS. Feed their AAC into a second
	// source to exercise the Opus fallback independently of RTP packetization.
	check := func(f format.Format, input unit.Payload) *unit.Unit {
		t.Helper()
		media := &description.Media{Type: description.MediaTypeAudio, Formats: []format.Format{f}}
		s := &stream.Stream{
			CameraSource: true, OrigDesc: &description.Session{Medias: []*description.Media{media}},
			WriteQueueSize: 64, UDPMaxPayloadSize: 1462, Parent: test.NilLogger,
		}
		require.NoError(t, s.Initialize())
		defer s.Close()
		ss := &stream.SubStream{Stream: s}
		require.NoError(t, ss.Initialize())

		var outputs [2]chan *unit.Unit
		for i := range outputs {
			r := &stream.Reader{CameraSource: true, Parent: test.NilLogger}
			outputs[i] = make(chan *unit.Unit, 64)
			cb := func(u *unit.Unit) error {
				outputs[i] <- u
				return nil
			}
			switch {
			case f == aac:
				require.True(t, SetupOpus(r, aac))
				r.OnData(media, f, cb)
				require.Equal(t, []format.Format{&format.Opus{ChannelCount: 1}}, r.OutputFormats())
			case i == 0:
				require.NotNil(t, FindAAC(s.OrigDesc, r, cb))
			default:
				require.NotNil(t, SetupAAC(r, f))
				r.OnData(media, f, cb)
			}
			s.AddReader(r)
			defer s.RemoveReader(r)
		}
		for i := range 6 {
			ss.WriteUnit(media, f, &unit.Unit{PTS: int64(i * 1024), Payload: input})
		}
		var first *unit.Unit
		for _, ch := range outputs {
			select {
			case out := <-ch:
				if first == nil {
					first = out
				} else {
					require.Same(t, first, out)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("missing transcoded audio")
			}
		}
		return first
	}

	frame := check(g, unit.PayloadG711(bytes.Repeat([]byte{0xd5, 0x34}, 512)))
	require.IsType(t, unit.PayloadMPEG4Audio{}, frame.Payload)
	packet := check(aac, frame.Payload)
	require.EqualValues(t, 960, opus.PacketDuration2(packet.Payload.(unit.PayloadOpus)[0]))
}
