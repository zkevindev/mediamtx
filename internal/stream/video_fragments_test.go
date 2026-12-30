package stream_test

import (
	"testing"

	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/stream"
	"github.com/bluenviron/mediamtx/internal/test"
	"github.com/bluenviron/mediamtx/internal/unit"
)

type fragmentReader struct {
	*stream.Reader
	run     func(any) error
	tasks   []any
	weights []int
	frames  []*unit.Unit
}

func bindFragments(c *cacheTest, enabled bool) *fragmentReader {
	r := &fragmentReader{Reader: &stream.Reader{Parent: test.NilLogger, SharedVideoRTP: true, FragmentedVideo: enabled}}
	r.BindPlayback = func(consume func(any) error) func(int, any) bool {
		r.run = consume
		return func(weight int, v any) bool {
			r.weights = append(r.weights, weight)
			r.tasks = append(r.tasks, v)
			return true
		}
	}
	r.OnData(c.video, c.video.Formats[0], func(u *unit.Unit) error {
		r.frames = append(r.frames, u)
		return nil
	})
	c.st.AddLiveReader(r.Reader, "")
	return r
}

func (r *fragmentReader) drain(tb testing.TB) {
	tb.Helper()
	for _, v := range r.tasks {
		if err := r.run(v); err != nil {
			tb.Fatal(err)
		}
	}
	clear(r.tasks)
	r.tasks = r.tasks[:0]
}

func TestVideoFragmentsReplay(t *testing.T) {
	for _, f := range []format.Format{test.FormatH264, test.FormatH265} {
		t.Run(f.RTPMap(), func(t *testing.T) {
			c := newCacheTest(t, f)
			nalu := make([]byte, 16000)
			nalu[0] = 0x41
			var key unit.Payload = unit.PayloadH264{{0x65, 1}}
			var inter unit.Payload = unit.PayloadH264{nalu}
			if f == test.FormatH265 {
				key = unit.PayloadH265{{0x26, 1, 2}}
				nalu[0], nalu[1] = 2, 1
				inter = unit.PayloadH265{nalu}
			}
			idr := c.write(c.video, &unit.Unit{Payload: key})
			last := idr.RTPPackets[len(idr.RTPPackets)-1]
			live := bindFragments(c, true)
			defer c.st.RemoveReader(live.Reader)
			before := c.st.InboundBytes()
			u := c.write(c.video, &unit.Unit{PTS: 3600, Payload: inter})
			v := u.VideoFragments
			require.NotNil(t, v)
			require.Nil(t, u.RTPPackets)
			require.Same(t, &nalu[0], &v.NALU[0])
			require.Equal(t, last.SequenceNumber+1, v.Sequence)
			require.Equal(t, last.Timestamp+3600, v.Timestamp)
			require.EqualValues(t, c.st.InboundBytes()-before, v.Size)
			require.Equal(t, []int{1, v.Count}, live.weights)
			require.Greater(t, v.Count, c.st.WriteQueueSize)
			late := bindFragments(c, true)
			defer c.st.RemoveReader(late.Reader)
			live.drain(t)
			late.drain(t)
			require.Len(t, live.frames, 2)
			require.Len(t, late.frames, 2)
			require.Same(t, v, live.frames[1].VideoFragments)
			require.Same(t, v, late.frames[1].VideoFragments)
			// A later regular subscriber must recover full RTP even while the
			// private playback reader still holds the immutable fragment plan.
			normal := c.subscribe(t, "")
			cacheRead(t, normal)
			restored := cacheRead(t, normal)
			require.Nil(t, restored.VideoFragments)
			require.Len(t, restored.RTPPackets, v.Count)
			wireSize := 0
			for i, p := range restored.RTPPackets {
				require.Equal(t, v.Sequence+uint16(i), p.SequenceNumber)
				require.Equal(t, v.Timestamp, p.Timestamp)
				require.Equal(t, v.SSRC, p.SSRC)
				require.Equal(t, i == v.Count-1, p.Marker)
				wireSize += p.MarshalSize()
			}
			require.Equal(t, v.Size, wireSize)
			next := c.write(c.video, &unit.Unit{PTS: 7200, Payload: inter})
			require.Nil(t, next.VideoFragments)
			require.Len(t, next.RTPPackets, v.Count)
			require.Equal(t, v.Sequence+uint16(v.Count), next.RTPPackets[0].SequenceNumber)
			require.Equal(t, next, cacheRead(t, normal))
			require.Same(t, v, live.frames[1].VideoFragments)
		})
	}
}

func TestVideoFragmentsTimeline(t *testing.T) {
	c := newCacheTest(t, test.FormatH264)
	live := bindFragments(c, true)
	defer c.st.RemoveReader(live.Reader)
	c.frame(5000, true)
	c.frame(5040, false)
	// A clock reset changes this player's timestamps only.
	c.frame(0, true)
	data := make([]byte, 8000)
	data[0] = 0x41
	write := func(ms int64) *unit.Unit {
		return c.write(c.video, &unit.Unit{PTS: ms * 90, Payload: unit.PayloadH264{data}})
	}
	u := write(40)
	live.drain(t)
	require.Len(t, live.frames, 4)
	got := live.frames[3]
	require.NotNil(t, got.VideoFragments)
	require.NotSame(t, u.VideoFragments, got.VideoFragments)
	require.Equal(t, got.PTS-u.PTS, int64(got.VideoFragments.Timestamp-u.VideoFragments.Timestamp))
	require.EqualValues(t, 5120*90, got.PTS)
	c.conf.GOPCache = false
	c.st.ConfigureGOPCache(c.conf)
	next := write(80)
	require.Nil(t, next.VideoFragments)
	require.Equal(t, u.VideoFragments.Sequence+uint16(u.VideoFragments.Count), next.RTPPackets[0].SequenceNumber)
}

func BenchmarkVideoFragments(b *testing.B) {
	for _, tc := range []struct {
		name     string
		deferred bool
	}{{"packets", false}, {"deferred", true}} {
		b.Run(tc.name, func(b *testing.B) {
			c := newCacheTestClock(b, test.FormatH264, false, false)
			r := bindFragments(c, tc.deferred)
			defer c.st.RemoveReader(r.Reader)
			nalu := make([]byte, 16000)
			nalu[0] = 0x41
			data := unit.PayloadH264{nalu}
			var ms int64
			b.ReportAllocs()
			for b.Loop() {
				if ms%2000 == 0 {
					c.frame(ms, true)
				} else {
					c.write(c.video, &unit.Unit{PTS: ms * 90, Payload: data})
				}
				r.drain(b)
				clear(r.frames)
				r.frames = r.frames[:0]
				r.weights = r.weights[:0]
				ms += 40
			}
		})
	}
}

func TestVideoFragmentReaderAccounting(t *testing.T) {
	src := newCacheTest(t, test.FormatH264)
	src.subscribe(t, "") // The test publisher must produce complete RTP packets.
	c := newCacheTestSource(t, test.FormatH264, true)
	first := bindFragments(c, true)
	defer c.st.RemoveReader(first.Reader)
	second := bindFragments(c, true)
	publish := func(ms int64, key bool) uint64 {
		data := make([]byte, 5500)
		data[0] = 0x41
		if key {
			data[0] = 0x65
		}
		u := src.write(src.video, &unit.Unit{PTS: ms * 90, Payload: unit.PayloadH264{data}})
		require.Greater(t, len(u.RTPPackets), 1)
		var sent uint64
		for _, p := range u.RTPPackets {
			sent += uint64(p.MarshalSize())
			c.write(c.video, &unit.Unit{PTS: u.PTS, RTPPackets: []*rtp.Packet{p}})
		}
		return sent
	}
	bytes := publish(0, true)
	first.drain(t)
	second.drain(t)
	require.Len(t, first.frames, 1)
	require.Len(t, second.frames, 1)
	require.Equal(t, 2*bytes, c.st.OutboundBytes())
	c.st.RemoveReader(second.Reader)
	bytes = 2*bytes + publish(40, false)
	first.drain(t)
	require.Equal(t, bytes, c.st.OutboundBytes())
	require.Len(t, first.frames, 2)
	// A mixed subscription must still get all partial packets. A reader
	// excluded from byte accounting must not inflate the aggregate.
	raw := &stream.Reader{Parent: test.NilLogger, SkipOutboundBytes: true}
	received := make(chan *unit.Unit, 8)
	raw.OnData(c.video, test.FormatH264, func(u *unit.Unit) error { received <- u; return nil })
	c.st.AddReader(raw)
	bytes += publish(80, false)
	first.drain(t)
	require.Len(t, first.frames, 3)
	require.Greater(t, len(first.frames[2].RTPPackets), 1)
	for range first.frames[2].RTPPackets {
		require.Len(t, cacheRead(t, received).RTPPackets, 1)
	}
	require.Equal(t, bytes, c.st.OutboundBytes())
	c.st.RemoveReader(raw)
	bytes += publish(120, false)
	first.drain(t)
	require.Equal(t, bytes, c.st.OutboundBytes())
	require.Len(t, first.frames, 4)
}

// Both cases receive the same first FU-A fragment of an incomplete AU.
// The reference readers account for the bytes individually. No complete
// frame is emitted, so this measures only the publisher's per-packet work.
func BenchmarkPartialVideoFanout(b *testing.B) {
	for _, tc := range []struct {
		name      string
		aggregate bool
	}{
		{"individual", false}, {"aggregate", true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			c := newCacheTestClock(b, test.FormatH264, true, false)
			const readers = 128
			for range readers {
				r := bindFragments(c, tc.aggregate)
				b.Cleanup(func() { c.st.RemoveReader(r.Reader) })
			}
			payload := make([]byte, 1200)
			payload[0], payload[1] = 0x5c, 0x81
			var i uint32
			b.ReportAllocs()
			for b.Loop() {
				packet := &rtp.Packet{
					Version: 2, PayloadType: 96, SSRC: 1, Timestamp: i, SequenceNumber: uint16(i),
					Payload: payload,
				}
				c.write(c.video, &unit.Unit{PTS: int64(i), RTPPackets: []*rtp.Packet{packet}})
				i++
			}
			require.Equal(b, uint64(i)*1212*readers, c.st.OutboundBytes())
		})
	}
}

// Feed a 2s GOP at 25 fps. Include the IDR and the accounting for every
// non-key frame even when there is no downstream consumer.
func BenchmarkIdleVideo(b *testing.B) {
	for _, cache := range []bool{true, false} {
		name := "withoutCache"
		if cache {
			name = "withCache"
		}
		b.Run(name, func(b *testing.B) {
			c := newCacheTestClock(b, test.FormatH264, false, false)
			c.conf.GOPCache = cache
			c.st.ConfigureGOPCache(c.conf)
			nalu := make([]byte, 16000)
			nalu[0] = 0x41
			var data unit.Payload = unit.PayloadH264{nalu}
			var ms int64
			b.ReportAllocs()
			for b.Loop() {
				if ms%2000 == 0 {
					c.frame(ms, true)
				} else {
					c.write(c.video, &unit.Unit{PTS: ms * 90, Payload: data})
				}
				ms += 40
			}
			if c.st.InboundVideoFrames() != uint64(ms/40) || c.st.InboundFramesInError() != 0 {
				b.Fatal("invalid input counters")
			}
		})
	}
}

func TestIdleVideoLateJoin(t *testing.T) {
	for _, f := range []format.Format{test.FormatH264, test.FormatH265} {
		t.Run(f.RTPMap(), func(t *testing.T) {
			c := newCacheTest(t, f)
			nalu := make([]byte, 8900)
			nalu[0] = 0x41
			var key unit.Payload = unit.PayloadH264{{0x65, 1}}
			var inter unit.Payload = unit.PayloadH264{nalu}
			if f == test.FormatH265 {
				key = unit.PayloadH265{{0x26, 1, 2}}
				nalu[0], nalu[1] = 2, 1
				inter = unit.PayloadH265{nalu}
			}
			write := func(pts int64) *unit.Unit {
				return c.write(c.video, &unit.Unit{PTS: pts, Payload: inter})
			}
			first := c.write(c.video, &unit.Unit{Payload: key})
			last := first.RTPPackets[len(first.RTPPackets)-1]
			initial := c.st.InboundBytes()
			idle := write(3600)
			plan := idle.VideoFragments
			require.NotNil(t, plan)
			require.Empty(t, idle.RTPPackets)
			require.Equal(t, last.SequenceNumber+1, plan.Sequence)
			require.EqualValues(t, plan.Size, c.st.InboundBytes()-initial)
			require.Zero(t, c.st.OutboundBytes())

			// Both live formats can use the same frame without packetization.
			avcc := &stream.Reader{Parent: test.NilLogger, AVCCVideo: true}
			ch := make(chan *unit.Unit, 8)
			avcc.OnData(c.video, f, func(u *unit.Unit) error { ch <- u; return nil })
			c.st.AddLiveReader(avcc, "")
			defer c.st.RemoveReader(avcc)
			cacheRead(t, ch)
			require.Equal(t, inter, cacheRead(t, ch).Payload)
			play := bindFragments(c, true)
			defer c.st.RemoveReader(play.Reader)
			mixed := write(7200)
			require.NotNil(t, mixed.VideoFragments)
			play.drain(t)
			require.Len(t, play.frames, 3)
			require.Same(t, plan, play.frames[1].VideoFragments)
			require.Same(t, mixed, play.frames[2])
			live := cacheRead(t, ch)
			require.NotSame(t, mixed, live)
			require.Same(t, mixed.VideoFragments, live.VideoFragments)
			require.Equal(t, 2*c.st.InboundBytes(), c.st.OutboundBytes())

			// A regular reader needs complete packets for both history and live.
			raw := c.subscribe(t, "")
			cacheRead(t, raw)
			next := plan.Sequence
			for _, pts := range []uint32{3600, 7200, 10800} {
				if pts == 10800 {
					require.Nil(t, write(int64(pts)).VideoFragments)
				}
				got := cacheRead(t, raw)
				require.Len(t, got.RTPPackets, plan.Count)
				for i, pkt := range got.RTPPackets {
					require.Equal(t, next, pkt.SequenceNumber)
					require.Equal(t, last.Timestamp+pts, pkt.Timestamp)
					require.Equal(t, last.SSRC, pkt.SSRC)
					require.Equal(t, i == plan.Count-1, pkt.Marker)
					next++
				}
			}
		})
	}
}

func TestIdleVideoWithoutCache(t *testing.T) {
	c := newCacheTest(t, test.FormatH264)
	c.conf.GOPCache = false
	c.st.ConfigureGOPCache(c.conf)
	nalu := make([]byte, 9000)
	nalu[0] = 0x41
	write := func(pts int64) *unit.Unit {
		return c.write(c.video, &unit.Unit{PTS: pts, Payload: unit.PayloadH264{nalu}})
	}
	idle := write(3600)
	require.NotNil(t, idle.VideoFragments)
	ch := make(chan *unit.Unit, 4)
	r := &stream.Reader{Parent: test.NilLogger, AVCCVideo: true}
	r.OnData(c.video, test.FormatH264, func(u *unit.Unit) error { ch <- u; return nil })
	c.st.AddLiveReader(r, "")
	// Without a cache there is no keyframe gate or history.
	second := write(7200)
	require.NotNil(t, second.VideoFragments)
	require.Same(t, second, cacheRead(t, ch))
	c.st.RemoveReader(r)
	raw := c.subscribe(t, "")
	third := write(10800)
	require.Nil(t, third.VideoFragments)
	require.Same(t, third, cacheRead(t, raw))
	require.Equal(t, idle.VideoFragments.Sequence+uint16(2*idle.VideoFragments.Count), third.RTPPackets[0].SequenceNumber)
}

func TestAVCCPartialPacketAccounting(t *testing.T) {
	c := newCacheTestSource(t, test.FormatH264, true)
	// AddReader has no timeline to filter the incomplete input. Count the
	// callbacks to verify that no empty access unit reached the AVCC queue.
	ch := make(chan *unit.Unit, 4)
	r := &stream.Reader{Parent: test.NilLogger, AVCCVideo: true}
	r.OnData(c.video, test.FormatH264, func(u *unit.Unit) error { ch <- u; return nil })
	c.st.AddReader(r)
	play := bindFragments(c, true)
	defer c.st.RemoveReader(play.Reader)
	var size uint64
	for i, payload := range [][]byte{{0x7c, 0x85, 1, 2}, {0x7c, 0x45, 3, 4}} {
		pkt := &rtp.Packet{
			Version: 2, PayloadType: 96, SSRC: 1, Timestamp: 9000,
			SequenceNumber: uint16(i), Marker: i == 1,
			Payload: payload,
		}
		size += uint64(pkt.MarshalSize())
		c.write(c.video, &unit.Unit{PTS: 9000, RTPPackets: []*rtp.Packet{pkt}})
		if i == 0 {
			require.Equal(t, 2*size, c.st.OutboundBytes())
		}
	}
	play.drain(t)
	require.Len(t, play.frames, 1)
	got := cacheRead(t, ch)
	c.st.RemoveReader(r)
	require.Empty(t, ch)
	require.False(t, got.NilPayload())
	require.Equal(t, play.frames[0].Payload, got.Payload)
	require.Equal(t, 2*size, c.st.OutboundBytes())
}
