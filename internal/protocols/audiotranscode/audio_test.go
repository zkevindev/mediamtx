package audiotranscode

import (
	"bytes"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/opus"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/stream"
	"github.com/bluenviron/mediamtx/internal/unit"
)

func TestAudioFallback(t *testing.T) {
	for _, mu := range []bool{false, true} {
		g := &format.G711{MULaw: mu, SampleRate: 8000, ChannelCount: 1}
		require.Nil(t, AACFormat(&stream.Reader{}, g))
		r := &stream.Reader{GB28181: true}
		f := AACFormat(r, g)
		require.NotNil(t, f)
		require.Same(t, f, AACFormat(r, f))

		base := time.Unix(100, 0)
		var n, m int64
		toOpus := ToOpus(r, f.Config, func(pts int64, ntp time.Time, pkt []byte) error {
			require.Equal(t, 48000+m*960, pts)
			require.Equal(t, base.Add(time.Duration(m)*20*time.Millisecond), ntp)
			require.EqualValues(t, 960, opus.PacketDuration2(pkt))
			m++
			return nil
		})
		toAAC := ToAAC(r, g, func(u *unit.Unit) error {
			require.Equal(t, 8000+n*1024, u.PTS)
			require.Equal(t, base.Add(time.Duration(n)*128*time.Millisecond), u.NTP)
			n++
			return toOpus(u)
		})
		require.NoError(t, toAAC(&unit.Unit{}))
		// Fragmented samples, then multiple AAC frames in a single packet.
		var offset int64
		for _, size := range []int{160, 160, 704, 4096, 4096} {
			require.NoError(t, toAAC(&unit.Unit{
				PTS: 8000 + offset, NTP: base.Add(time.Duration(offset) * time.Second / 8000),
				Payload: unit.PayloadG711(bytes.Repeat([]byte{0xd5, 0x34}, size/2)),
			}))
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
