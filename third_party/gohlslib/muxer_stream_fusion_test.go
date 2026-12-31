package gohlslib

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestFilterOutHLSParamsFastPath(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"_HLS_msn=12&_HLS_part=3&_HLS_skip=YES", ""},
		{"_HLS_msn=12&_HLS_part=3", ""},
		{"token=abc&_HLS_msn=12&_HLS_part=3", "token=abc"},
		{"_HLS_msn=12&token=a%20b", "token=a+b"},
		{"_HLS_msn=%ZZ", "_HLS_msn=%ZZ"},
		{"_HLS_msn=1;token=abc", "_HLS_msn=1;token=abc"},
	}
	for _, tc := range cases {
		require.Equal(t, tc.want, filterOutHLSParams(tc.in), "input=%q", tc.in)
	}
}

func TestMediaPlaylistCacheInvalidation(t *testing.T) {
	calls := 0
	s := &muxerStream{
		variant:            MuxerVariantLowLatency,
		nextSegmentID:      1,
		nextPartID:         2,
		targetDuration:     2,
		partTargetDuration: 200 * time.Millisecond,
		generateMediaPlaylist: func(isDelta bool, rawQuery string) ([]byte, error) {
			calls++
			if isDelta {
				return []byte("delta:" + rawQuery), nil
			}
			return []byte("full:" + rawQuery), nil
		},
	}

	b1, err := s.cachedMediaPlaylist(true, "_HLS_msn=1&_HLS_part=2&_HLS_skip=YES")
	require.NoError(t, err)
	require.Equal(t, "delta:", string(b1))
	require.Equal(t, 1, calls)

	// Different _HLS_* params within the same muxer state must hit cache.
	b2, err := s.cachedMediaPlaylist(true, "_HLS_msn=1&_HLS_part=1&_HLS_skip=v2")
	require.NoError(t, err)
	require.Equal(t, b1, b2)
	require.Equal(t, 1, calls)

	// Distinct non-HLS query params are cached separately.
	b3, err := s.cachedMediaPlaylist(true, "token=x&_HLS_msn=1")
	require.NoError(t, err)
	require.Equal(t, "delta:token=x", string(b3))
	require.Equal(t, 2, calls)

	// Rotating a part or updating target duration must invalidate the cache.
	s.nextPartID++
	_, err = s.cachedMediaPlaylist(true, "_HLS_msn=1&_HLS_part=3&_HLS_skip=YES")
	require.NoError(t, err)
	require.Equal(t, 3, calls)

	s.partTargetDuration = 300 * time.Millisecond
	_, err = s.cachedMediaPlaylist(true, "_HLS_msn=1&_HLS_part=3&_HLS_skip=YES")
	require.NoError(t, err)
	require.Equal(t, 4, calls)
}
