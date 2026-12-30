package stream_test

import (
	"testing"

	"github.com/pion/rtp"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/stream"
	"github.com/bluenviron/mediamtx/internal/test"
	"github.com/bluenviron/mediamtx/internal/unit"
)

func TestMuxerViewerAccounting(t *testing.T) {
	src := newCacheTest(t, test.FormatH264)
	src.subscribe(t, "")
	c := newCacheTestSource(t, test.FormatH264, true)
	mux := &stream.Reader{Parent: test.NilLogger, FrameVideo: true, SkipOutboundBytes: true}
	frames := make(chan *unit.Unit, 16)
	mux.OnData(c.video, test.FormatH264, func(u *unit.Unit) error { frames <- u; return nil })
	c.st.AddReader(mux)
	defer c.st.RemoveReader(mux)

	publish := func(pts int64, want int) {
		t.Helper()
		data := make([]byte, 5500)
		data[0] = 0x65
		u := src.write(src.video, &unit.Unit{PTS: pts, Payload: unit.PayloadH264{data}})
		require.Greater(t, len(u.RTPPackets), 1)
		start := c.st.OutboundBytes()
		size := 0
		for _, p := range u.RTPPackets {
			size += p.MarshalSize()
			c.write(c.video, &unit.Unit{PTS: pts, RTPPackets: []*rtp.Packet{p}})
		}
		require.False(t, cacheRead(t, frames).NilPayload())
		require.Empty(t, frames)
		require.Equal(t, uint64(want*size), c.st.OutboundBytes()-start)
	}
	publish(0, 0)
	leave1 := c.st.TrackMuxerViewer(mux)
	leave2 := c.st.TrackMuxerViewer(mux)
	publish(3600, 2)
	start := c.st.OutboundBytes()
	c.sound(41)
	require.Equal(t, start, c.st.OutboundBytes(), "unselected audio must be excluded")
	leave1()
	leave1()
	publish(7200, 1)
	leave2()
	publish(10800, 0)
}

func TestMuxerViewerDeferredVideo(t *testing.T) {
	c := newCacheTest(t, test.FormatH264)
	mux := &stream.Reader{Parent: test.NilLogger, FrameVideo: true, SkipOutboundBytes: true}
	recv := make(chan *unit.Unit, 4)
	mux.OnData(c.video, test.FormatH264, func(u *unit.Unit) error { recv <- u; return nil })
	c.st.AddReader(mux)
	defer c.st.RemoveReader(mux)
	c.frame(0, true)
	cacheRead(t, recv)
	leave := c.st.TrackMuxerViewer(mux)
	defer leave()
	data := make([]byte, 8000)
	data[0] = 0x41
	c.write(c.video, &unit.Unit{PTS: 3600, Payload: unit.PayloadH264{data}})
	f := cacheRead(t, recv)
	require.NotNil(t, f.VideoFragments)
	require.Equal(t, uint64(f.VideoFragments.Size), c.st.OutboundBytes())
}
