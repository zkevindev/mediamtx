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

// WebRTC consumes complete frames, but still reads the RTP timestamp.
// Switching between AVCC-only and mixed delivery must also preserve the
// sequence number and byte counts for skipped multi-NALU samples.
func TestAVCCReaderWithFrameReader(t *testing.T) {
	c := newCacheTest(t, test.FormatH264)
	c.conf.GOPCache = false
	c.st.ConfigureGOPCache(c.conf)
	join := func(r *stream.Reader) <-chan *unit.Unit {
		recv := make(chan *unit.Unit, 4)
		r.OnData(c.video, test.FormatH264, func(u *unit.Unit) error { recv <- u; return nil })
		c.st.AddLiveReader(r, "")
		return recv
	}
	avcc := &stream.Reader{Parent: test.NilLogger, AVCCVideo: true}
	a := join(avcc)
	defer c.st.RemoveReader(avcc)
	nalu := make([]byte, 9000)
	nalu[0] = 0x41
	write := func(pts int64) uint64 {
		before := c.st.InboundBytes()
		c.write(c.video, &unit.Unit{PTS: pts, Payload: unit.PayloadH264{{0x41, 1}, nalu}})
		return c.st.InboundBytes() - before
	}
	size := write(0)
	require.Positive(t, size)
	require.Empty(t, cacheRead(t, a).RTPPackets)
	frame := &stream.Reader{Parent: test.NilLogger, FrameVideo: true}
	f := join(frame)
	require.Equal(t, size, write(3600))
	first := cacheRead(t, f)
	require.NotEmpty(t, first.RTPPackets)
	require.NotEmpty(t, cacheRead(t, a).RTPPackets)
	c.st.RemoveReader(frame)
	require.Equal(t, size, write(7200))
	require.Empty(t, cacheRead(t, a).RTPPackets)
	raw := c.subscribe(t, "")
	require.Equal(t, size, write(10800))
	last := cacheRead(t, raw)
	require.NotEmpty(t, last.RTPPackets)
	require.Equal(t, first.RTPPackets[0].SequenceNumber+uint16(2*len(first.RTPPackets)), last.RTPPackets[0].SequenceNumber)
	require.Equal(t, first.RTPPackets[0].Timestamp+7200, last.RTPPackets[0].Timestamp)
	cacheRead(t, a)
	require.Equal(t, 6*size, c.st.OutboundBytes())
}
