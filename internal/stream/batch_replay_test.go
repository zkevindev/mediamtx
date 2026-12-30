package stream_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/stream"
	"github.com/bluenviron/mediamtx/internal/test"
	"github.com/bluenviron/mediamtx/internal/unit"
)

func TestGOPCacheBatchReplay(t *testing.T) {
	for _, tc := range []struct {
		query string
		want  []int64
	}{
		{"fastsend=0", []int64{90000, 180000}},
		{"fastsend=4", []int64{-1, 0, 90000, -2, 180000}},
	} {
		t.Run(tc.query, func(t *testing.T) {
			c := newCacheTest(t, test.FormatH264)
			c.frame(0, true)
			c.frame(1000, true)
			out := make(chan *unit.Unit, 8)
			r := &stream.Reader{Parent: test.NilLogger, AVCCVideo: true}
			r.BatchReplay = func(replay func() error) error {
				out <- &unit.Unit{PTS: -1}
				err := replay()
				out <- &unit.Unit{PTS: -2}
				return err
			}
			r.OnData(c.video, test.FormatH264, func(u *unit.Unit) error { out <- u; return nil })
			c.st.AddLiveReader(r, tc.query)
			defer c.st.RemoveReader(r)
			c.frame(2000, true)
			for _, pts := range tc.want {
				require.Equal(t, pts, cacheRead(t, out).PTS)
			}
		})
	}
}
