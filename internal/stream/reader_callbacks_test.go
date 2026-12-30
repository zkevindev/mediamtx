package stream

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/unit"
)

func TestReaderLiveCallbacks(t *testing.T) {
	r := &Reader{FrameVideo: true, SkipOutboundBytes: true}
	formats := []*streamFormat{{video: true}, {}, {video: true}, {}}
	var calls []int
	for i, sf := range formats {
		r.addLiveCallback(sf, func(*unit.Unit) error {
			calls = append(calls, i)
			return nil
		})
		if i < 2 {
			require.Nil(t, r.extraCallbacks)
		}
	}
	require.Len(t, r.extraCallbacks, 2)
	r.trackVideoReaders(1)
	for _, i := range []int{2, 0, 3, 1} {
		sf := formats[i]
		if sf.video {
			require.Equal(t, 1, sf.frameReaders)
			require.Equal(t, 1, sf.uncountedFrameReaders)
		} else {
			require.Zero(t, sf.frameReaders)
		}
		require.NoError(t, r.deliver(&liveDelivery{format: sf, unit: &unit.Unit{}}))
	}
	require.Equal(t, []int{2, 0, 3, 1}, calls)
	r.trackVideoReaders(-1)
	for _, sf := range formats {
		require.Zero(t, sf.frameReaders)
		require.Zero(t, sf.uncountedFrameReaders)
	}
}
