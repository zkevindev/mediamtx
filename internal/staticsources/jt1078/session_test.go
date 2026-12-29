package jt1078

import (
	"testing"

	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/mpeg4audio"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/protocols/jt1078"
	"github.com/bluenviron/mediamtx/internal/unit"
)

func TestFrame(t *testing.T) {
	audio := func(pt byte, b []byte) *frame {
		t.Helper()
		f, err := parseFrame(&jt1078.Packet{Type: jt1078.Audio, PT: pt, Body: b})
		require.NoError(t, err)
		return f
	}
	a := audio(jt1078.PCMA, append([]byte{0, 1, 160, 0}, make([]byte, 320)...))
	require.Len(t, a.unit.Payload.(unit.PayloadG711), 320)
	raw := []byte{0, 1, 2, 0, 1, 2}
	u := audio(jt1078.PCMU, raw)
	require.True(t, u.format.(*format.G711).MULaw)
	require.Equal(t, unit.PayloadG711(raw), u.unit.Payload)
	b, marshalErr := (mpeg4audio.ADTSPackets{{
		Type: mpeg4audio.ObjectTypeAACLC, SampleRate: 44100, ChannelConfig: 2, AU: []byte{1, 2, 3},
	}}).Marshal()
	require.NoError(t, marshalErr)
	aac := audio(jt1078.AAC, b)
	require.Equal(t, 44100, aac.format.ClockRate())
	require.Equal(t, unit.PayloadMPEG4Audio{{1, 2, 3}}, aac.unit.Payload)

	for pt, nal := range map[byte]byte{jt1078.H264: 0x65, jt1078.H265: 0x26} {
		f, err := parseFrame(&jt1078.Packet{PT: pt, Body: []byte{0, 0, 0, 1, nal, 1, 2}})
		require.NoError(t, err)
		require.True(t, f.key)
	}
	for _, p := range []*jt1078.Packet{
		{PT: jt1078.H265, Body: []byte{0, 0, 1, 0x26}},
		{PT: jt1078.AAC, Type: jt1078.Audio, Body: []byte{1}},
		{PT: jt1078.H264, Type: jt1078.Audio, Body: []byte{1}},
	} {
		_, err := parseFrame(p)
		require.Error(t, err)
	}
}

func TestAudioClock(t *testing.T) {
	var c audioClock
	pcm := make(unit.PayloadG711, 320)
	require.Equal(t, int64(100), c.adjust(100, 8000, pcm))
	require.Equal(t, int64(420), c.adjust(100, 8000, pcm))
	require.Equal(t, int64(740), c.adjust(756, 8000, pcm))
	for i := range 20 {
		require.Equal(t, int64(1060+320*i), c.adjust(756, 8000, pcm))
	}
	require.Equal(t, int64(96000), c.adjust(96000, 8000, pcm))
	require.Equal(t, int64(100), c.adjust(100, 8000, pcm))

	c = audioClock{}
	aac := unit.PayloadMPEG4Audio{{1}, {2}}
	require.Zero(t, c.adjust(0, 44100, aac))
	require.Equal(t, int64(2048), c.adjust(2040, 44100, aac))
}
