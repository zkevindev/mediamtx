package stream_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/stream"
	"github.com/bluenviron/mediamtx/internal/test"
	"github.com/bluenviron/mediamtx/internal/unit"
)

func TestFrameVideoMixedReaders(t *testing.T) {
	c := newCacheTest(t, test.FormatH264)
	recv := make(chan *unit.Unit, 8)
	r := &stream.Reader{Parent: test.NilLogger, FrameVideo: true}
	r.OnData(c.video, test.FormatH264, func(u *unit.Unit) error { recv <- u; return nil })
	c.st.AddLiveReader(r, "")
	defer c.st.RemoveReader(r)
	c.frame(0, true)
	key := cacheRead(t, recv)
	raw := make([]byte, 8000)
	raw[0] = 0x41
	send := func(pts int64) { c.write(c.video, &unit.Unit{PTS: pts, Payload: unit.PayloadH264{raw}}) }
	send(3600)
	f := cacheRead(t, recv)
	require.NotNil(t, f.VideoFragments)
	require.Empty(t, f.RTPPackets)
	require.Equal(t, key.RTPPackets[0].Timestamp+3600, f.VideoFragments.Timestamp)
	// A reader requiring actual RTP must restore the cached frame first.
	normal := c.subscribe(t, "")
	cacheRead(t, normal)
	restored := cacheRead(t, normal)
	require.Len(t, restored.RTPPackets, f.VideoFragments.Count)
	require.Equal(t, f.VideoFragments.Timestamp, restored.RTPPackets[0].Timestamp)
	send(7200)
	for _, u := range []*unit.Unit{cacheRead(t, normal), cacheRead(t, recv)} {
		require.Nil(t, u.VideoFragments)
		require.Equal(t, f.VideoFragments.Timestamp+3600, u.RTPPackets[0].Timestamp)
	}
}
