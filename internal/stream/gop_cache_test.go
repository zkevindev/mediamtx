package stream_test

import (
	"sync"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/conf"
	"github.com/bluenviron/mediamtx/internal/stream"
	"github.com/bluenviron/mediamtx/internal/test"
	"github.com/bluenviron/mediamtx/internal/unit"
)

type cacheTest struct {
	st           *stream.Stream
	ss           *stream.SubStream
	conf         *conf.Path
	video, audio *description.Media
}

func newCacheTest(t *testing.T, video format.Format) *cacheTest {
	t.Helper()
	return newCacheTestSource(t, video, false)
}

func newCacheTestSource(t *testing.T, video format.Format, rtpInput bool) *cacheTest {
	t.Helper()
	return newCacheTestClock(t, video, rtpInput, false)
}

func newCacheTestClock(tb testing.TB, video format.Format, rtpInput, replaceNTP bool) *cacheTest {
	tb.Helper()
	c := &cacheTest{
		video: &description.Media{Type: description.MediaTypeVideo, Formats: []format.Format{video}},
		audio: &description.Media{Type: description.MediaTypeAudio, Formats: []format.Format{
			&format.G711{PayloadTyp: 8, SampleRate: 8000, ChannelCount: 1},
		}},
		conf: &conf.Path{GOPCache: true, GOPCacheMaxDuration: conf.Duration(10 * time.Second), GOPCacheMaxSize: 1 << 20},
	}
	c.st = &stream.Stream{
		ReplaceNTP:        replaceNTP,
		OrigDesc:          &description.Session{Medias: []*description.Media{c.video, c.audio}},
		UDPMaxPayloadSize: 1462, WriteQueueSize: 8, CameraSource: true, Parent: test.NilLogger,
	}
	require.NoError(tb, c.st.Initialize())
	tb.Cleanup(c.st.Close)
	c.st.ConfigureGOPCache(c.conf)
	c.ss = &stream.SubStream{Stream: c.st, UseRTPPackets: rtpInput}
	require.NoError(tb, c.ss.Initialize())
	return c
}

func (c *cacheTest) write(m *description.Media, u *unit.Unit) *unit.Unit {
	c.ss.WriteUnit(m, m.Formats[0], u)
	return u
}

func (c *cacheTest) frame(ms int64, key bool) *unit.Unit {
	nalu := byte(0x41)
	if key {
		nalu = 0x65
	}
	return c.write(c.video, &unit.Unit{PTS: ms * 90, Payload: unit.PayloadH264{{nalu, 1}}})
}

func (c *cacheTest) sound(ms int64) *unit.Unit {
	return c.write(c.audio, &unit.Unit{PTS: ms * 8, Payload: unit.PayloadG711{1}})
}

func (c *cacheTest) subscribe(t *testing.T, query string) <-chan *unit.Unit {
	t.Helper()
	recv := make(chan *unit.Unit, 256)
	r := &stream.Reader{Parent: test.NilLogger}
	for _, m := range c.st.OrigDesc.Medias {
		r.OnData(m, m.Formats[0], func(u *unit.Unit) error { recv <- u; return nil })
	}
	c.st.AddLiveReader(r, query)
	t.Cleanup(func() { c.st.RemoveReader(r) })
	return recv
}

func cacheRead(t *testing.T, ch <-chan *unit.Unit) *unit.Unit {
	t.Helper()
	select {
	case u := <-ch:
		return u
	case <-time.After(2 * time.Second):
		t.Fatal("reader did not receive a frame")
		return nil
	}
}

func TestGOPCacheFastSend(t *testing.T) {
	c := newCacheTest(t, test.FormatH264)
	c.frame(0, false)
	c.sound(10)
	for n := int64(1); n <= 7; n++ {
		c.frame(n*1000, n%2 == 1)
		c.sound(n*1000 + 20)
	}
	c.frame(7400, false)
	c.conf.GOPCacheFastSend = conf.Duration(3 * time.Second)
	c.st.ConfigureGOPCache(c.conf)

	for _, tc := range []struct {
		query string
		start int64
	}{
		{"", 3000},
		{"fastsend=0", 7000},
		{"fastsend=1", 5000},
		{"a=1&fastsend=2.4s", 5000},
		{"fastsend=3", 3000},
		{"fastsend=120", 1000},
		{"fastsend=-1", 3000},
		{"fastsend=invalid", 3000},
	} {
		t.Run(tc.query, func(t *testing.T) {
			ch := c.subscribe(t, tc.query)
			for ms := tc.start; ms <= 7000; ms += 1000 {
				require.Equal(t, ms*90, cacheRead(t, ch).PTS)
				require.Equal(t, (ms+20)*8, cacheRead(t, ch).PTS)
			}
			require.EqualValues(t, 7400*90, cacheRead(t, ch).PTS)
		})
	}
	require.EqualValues(t, 9, c.st.InboundVideoFrames())
	require.Zero(t, c.st.InboundFramesInError())
}

func TestGOPCacheHandoff(t *testing.T) {
	c := newCacheTest(t, test.FormatH264)
	for i := range 50 {
		c.frame(int64(i)*40, i == 0)
	}
	before := c.st.InboundBytes()
	started := make(chan struct{})
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	received := make(chan int64, 51)
	r := &stream.Reader{Parent: test.NilLogger}
	r.OnData(c.video, test.FormatH264, func(u *unit.Unit) error {
		if u.PTS == 0 {
			close(started)
			<-release
		}
		received <- u.PTS
		return nil
	})
	c.st.AddLiveReader(r, "")
	defer c.st.RemoveReader(r)
	defer unblock()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("replay never started")
	}
	require.Equal(t, before, c.st.InboundBytes())
	// A slow player must not hold the publication lock. Evict the old GOP
	// while the reader still owns a snapshot of it.
	c.conf.GOPCacheMaxDuration = conf.Duration(time.Second)
	c.st.ConfigureGOPCache(c.conf)
	c.frame(2000, true)
	unblock()
	for i := range 51 {
		select {
		case pts := <-received:
			require.EqualValues(t, i*3600, pts)
		case <-time.After(2 * time.Second):
			t.Fatalf("missing frame %d", i)
		}
	}
	require.Zero(t, r.OutboundFramesDiscarded())
	require.Equal(t, c.st.InboundBytes(), c.st.OutboundBytes())
}

func TestGOPCacheScopes(t *testing.T) {
	c := newCacheTest(t, test.FormatH264)
	c.frame(1000, true)
	c.sound(1010)
	raw := make(chan *unit.Unit, 8)
	recorder := &stream.Reader{Parent: test.NilLogger}
	recorder.OnData(c.video, test.FormatH264, func(u *unit.Unit) error { raw <- u; return nil })
	c.st.AddReader(recorder)
	defer c.st.RemoveReader(recorder)
	audio := make(chan *unit.Unit, 8)
	r := &stream.Reader{Parent: test.NilLogger}
	r.OnData(c.audio, c.audio.Formats[0], func(u *unit.Unit) error { audio <- u; return nil })
	c.st.AddLiveReader(r, "fastsend=3")
	defer c.st.RemoveReader(r)
	c.conf.GOPCache = false
	c.st.ConfigureGOPCache(c.conf)
	require.False(t, c.st.GOPCacheEnabled())
	disabled := c.subscribe(t, "fastsend=5")
	v := c.frame(1040, false)
	a := c.sound(1050)
	require.Same(t, v, cacheRead(t, raw))
	require.Same(t, a, cacheRead(t, audio))
	require.Same(t, v, cacheRead(t, disabled))
	c.conf.GOPCache = true
	c.st.ConfigureGOPCache(c.conf)
	reopened := c.subscribe(t, "")
	c.frame(1080, false)
	key := c.frame(1120, true)
	require.Same(t, key, cacheRead(t, reopened))
}

func TestGOPCacheLimits(t *testing.T) {
	for _, name := range []string{"duration", "size", "oversize"} {
		t.Run(name, func(t *testing.T) {
			c := newCacheTest(t, test.FormatH264)
			c.frame(0, true)
			c.frame(1000, false)
			key := c.frame(2000, true)
			c.frame(3000, false)
			switch name {
			case "duration":
				c.conf.GOPCacheMaxDuration = conf.Duration(1500 * time.Millisecond)
			case "size":
				c.conf.GOPCacheMaxSize = conf.StringSize(c.st.InboundBytes() / 2)
			case "oversize":
				c.conf.GOPCacheMaxSize = 1
			}
			c.st.ConfigureGOPCache(c.conf)
			ch := c.subscribe(t, "fastsend=3")
			if name == "oversize" {
				c.frame(3100, false)
				key = c.frame(4000, true)
			}
			require.Same(t, key, cacheRead(t, ch))
		})
	}
}

func TestGOPCacheInvalidation(t *testing.T) {
	for _, name := range []string{"video reset", "audio reset", "jump", "ntp reset", "parameter change"} {
		t.Run(name, func(t *testing.T) {
			c := newCacheTest(t, test.FormatH264)
			c.write(c.video, &unit.Unit{PTS: 9 * 90000, NTP: time.Unix(100, 0), Payload: unit.PayloadH264{{0x65, 1}}})
			c.sound(9010)
			switch name {
			case "video reset":
				c.frame(0, false)
			case "audio reset":
				c.sound(0)
			case "jump":
				c.frame(18000, false)
			case "ntp reset":
				c.write(c.video, &unit.Unit{PTS: 9*90000 + 3600, NTP: time.Unix(10, 0), Payload: unit.PayloadH264{{0x41, 2}}})
			case "parameter change":
				c.write(c.video, &unit.Unit{PTS: 9*90000 + 3600, Payload: unit.PayloadH264{{0x68, 0xaa}}})
			}
			ch := c.subscribe(t, "fastsend=10")
			c.frame(9140, false)
			key := c.frame(9200, true)
			require.Same(t, key, cacheRead(t, ch))
		})
	}
}

func TestGOPCacheTimeReset(t *testing.T) {
	c := newCacheTest(t, test.FormatH264)
	first := c.frame(6000, true)
	c.frame(6040, false)
	ch := c.subscribe(t, "")
	require.Same(t, first, cacheRead(t, ch))
	last := cacheRead(t, ch)
	c.frame(0, false)
	key := c.frame(40, true)
	out := cacheRead(t, ch)
	require.EqualValues(t, 6120*90, out.PTS)
	require.EqualValues(t, 2*3600, out.RTPPackets[0].Timestamp-last.RTPPackets[0].Timestamp)
	require.EqualValues(t, 40*90, key.PTS)
	late := c.subscribe(t, "fastsend=10")
	require.Same(t, key, cacheRead(t, late))
}

func TestGOPCacheDelayedAudioAfterReset(t *testing.T) {
	c := newCacheTest(t, test.FormatH264)
	c.frame(3960, true)
	c.sound(3960)
	key := c.frame(0, true)
	c.sound(3980) // the last packet from the old audio clock
	audio := c.sound(0)
	ch := c.subscribe(t, "fastsend=3")
	c.frame(40, true)
	require.Same(t, key, cacheRead(t, ch))
	require.Same(t, audio, cacheRead(t, ch))
}

func TestGOPCacheRTPDiscontinuity(t *testing.T) {
	for _, name := range []string{"sequence gap", "SSRC change"} {
		t.Run(name, func(t *testing.T) {
			c := newCacheTest(t, test.FormatH264)
			write := func(seq uint16, ssrc uint32, key bool) *unit.Unit {
				nalu := byte(0x41)
				if key {
					nalu = 0x65
				}
				return c.write(c.video, &unit.Unit{
					PTS: int64(seq) * 3600, Payload: unit.PayloadH264{{nalu, 1}},
					RTPPackets: []*rtp.Packet{{SequenceNumber: seq, SSRC: ssrc}},
				})
			}
			write(1, 1, true)
			if name == "sequence gap" {
				write(3, 1, false)
			} else {
				write(2, 2, false)
			}
			ch := c.subscribe(t, "fastsend=3")
			key := write(4, 2, true)
			require.Same(t, key, cacheRead(t, ch))
		})
	}
}

func TestGOPCacheHEVCReorder(t *testing.T) {
	c := newCacheTest(t, test.FormatH265)
	for i, ms := range []int64{1000, 1120, 1040, 1080} {
		typ := byte(0x02)
		if i == 0 {
			typ = 0x26
		}
		c.write(c.video, &unit.Unit{PTS: ms * 90, Payload: unit.PayloadH265{{typ, 1}}})
	}
	ch := c.subscribe(t, "")
	for i, ms := range []int64{1000, 1120, 1040, 1080} {
		u := cacheRead(t, ch)
		require.Equal(t, ms*90, u.PTS)
		if i == 0 {
			require.Len(t, u.Payload.(unit.PayloadH265), 4)
		}
	}
}

func TestGOPCacheTranscodedAudio(t *testing.T) {
	c := newCacheTest(t, test.FormatH264)
	var encoders countingAudio
	r := &stream.Reader{Parent: test.NilLogger, CameraSource: true}
	input := c.audio.Formats[0]
	r.TranscodeAudio(input, test.FormatMPEG4Audio, encoders.create)
	r.OnData(c.video, test.FormatH264, func(*unit.Unit) error { return nil })
	recv := make(chan *unit.Unit, 4)
	r.OnData(c.audio, input, func(u *unit.Unit) error { recv <- u; return nil })

	c.frame(1000, true)
	c.sound(1010)
	c.st.AddLiveReader(r, "")
	defer c.st.RemoveReader(r)
	c.sound(1030)
	for _, ms := range []int64{1010, 1030} {
		u := cacheRead(t, recv)
		require.Equal(t, ms*8, u.PTS)
		require.IsType(t, unit.PayloadMPEG4Audio{}, u.Payload)
	}
	require.EqualValues(t, 2, encoders.created.Load())
	require.EqualValues(t, 2, encoders.inputs.Load())
	require.EqualValues(t, 1, encoders.closed.Load())
}

func TestGOPCacheConcurrentTracks(t *testing.T) {
	c := newCacheTest(t, test.FormatH264)
	var writers sync.WaitGroup
	writers.Go(func() {
		for i := range 500 {
			c.frame(int64(i)*40, i%25 == 0)
		}
	})
	writers.Go(func() {
		for i := range 1000 {
			c.sound(int64(i) * 20)
		}
	})
	for i := range 50 {
		c.conf.GOPCache = i%3 != 0
		c.st.ConfigureGOPCache(c.conf)
		r := &stream.Reader{Parent: test.NilLogger}
		for _, m := range c.st.OrigDesc.Medias {
			r.OnData(m, m.Formats[0], func(*unit.Unit) error { return nil })
		}
		c.st.AddLiveReader(r, "fastsend=3")
		c.st.RemoveReader(r)
	}
	writers.Wait()
	require.EqualValues(t, 500, c.st.InboundVideoFrames())
	require.Zero(t, c.st.InboundFramesInError())
}

func TestGOPCacheRegenerateVideo(t *testing.T) {
	for _, f := range []format.Format{test.FormatH264, test.FormatH265} {
		t.Run(f.RTPMap(), func(t *testing.T) {
			c := newCacheTest(t, f)
			nalu := make([]byte, 6400)
			nalu[0] = 0x65
			var payload unit.Payload = unit.PayloadH264{nalu}
			if _, ok := f.(*format.H265); ok {
				nalu[0], nalu[1] = 0x26, 1
				payload = unit.PayloadH265{nalu}
			}
			orig := c.write(c.video, &unit.Unit{PTS: 90000, Payload: payload})
			require.Greater(t, len(orig.RTPPackets), 1)
			decoded := cacheRead(t, c.subscribe(t, ""))
			require.Equal(t, orig, decoded)
			require.NotSame(t, orig.RTPPackets[0], decoded.RTPPackets[0])
			packetize := c.st.NewVideoPacketizer(f)
			pkts, err := packetize(decoded)
			require.NoError(t, err)
			require.Same(t, decoded.RTPPackets[0], pkts[0])

			recv := make(chan *unit.Unit, 1)
			r := &stream.Reader{Parent: test.NilLogger, AVCCVideo: true}
			r.OnData(c.video, f, func(u *unit.Unit) error { recv <- u; return nil })
			c.st.AddLiveReader(r, "")
			defer c.st.RemoveReader(r)
			au := cacheRead(t, recv)
			require.Nil(t, au.RTPPackets)
			require.Equal(t, orig.Payload, au.Payload)
			require.Equal(t, orig.PTS, au.PTS)
		})
	}
}

func TestGOPCacheLiveAVCCScope(t *testing.T) {
	c := newCacheTest(t, test.FormatH264)
	add := func() chan *unit.Unit {
		ch := make(chan *unit.Unit, 1)
		r := &stream.Reader{Parent: test.NilLogger, AVCCVideo: true}
		r.OnData(c.video, test.FormatH264, func(u *unit.Unit) error { ch <- u; return nil })
		c.st.AddLiveReader(r, "")
		t.Cleanup(func() { c.st.RemoveReader(r) })
		return ch
	}
	first, second := add(), add()
	orig := c.frame(1000, true)
	a, b := cacheRead(t, first), cacheRead(t, second)
	require.Same(t, a, b)
	require.NotSame(t, orig, a)
	avcc, err := a.AVCC(0)
	require.NoError(t, err)
	replayed := cacheRead(t, add())
	data, err := replayed.AVCC(0)
	require.NoError(t, err)
	require.Equal(t, avcc, data)
	require.NotSame(t, &avcc[0], &data[0])
}

func TestGOPCacheShareVideoPackets(t *testing.T) {
	for _, f := range []format.Format{test.FormatH264, test.FormatH265} {
		t.Run(f.RTPMap(), func(t *testing.T) {
			source := newCacheTest(t, f)
			source.subscribe(t, "") // The test publisher must produce complete RTP packets.
			c := newCacheTestSource(t, f, true)
			add := func() <-chan *unit.Unit {
				ch := make(chan *unit.Unit, 16)
				r := &stream.Reader{Parent: test.NilLogger, SharedVideoRTP: true}
				r.OnData(c.video, f, func(u *unit.Unit) error { ch <- u; return nil })
				c.st.AddLiveReader(r, "")
				t.Cleanup(func() { c.st.RemoveReader(r) })
				return ch
			}
			first, second := add(), add()
			ordinary := make(chan *unit.Unit, 16)
			raw := &stream.Reader{Parent: test.NilLogger}
			raw.OnData(c.video, f, func(u *unit.Unit) error { ordinary <- u; return nil })
			c.st.AddReader(raw)
			t.Cleanup(func() { c.st.RemoveReader(raw) })
			nalu := make([]byte, 6400)
			nalu[0] = 0x65
			var payload unit.Payload = unit.PayloadH264{nalu}
			if _, ok := f.(*format.H265); ok {
				nalu[0], nalu[1] = 0x26, 1
				payload = unit.PayloadH265{nalu}
			}
			original := source.write(source.video, &unit.Unit{PTS: 90000, Payload: payload})
			require.Greater(t, len(original.RTPPackets), 1)
			for _, p := range original.RTPPackets {
				c.write(c.video, &unit.Unit{PTS: 90000, RTPPackets: []*rtp.Packet{p}})
				require.Same(t, p, cacheRead(t, ordinary).RTPPackets[0])
			}
			live := cacheRead(t, first)
			require.True(t, live.VideoPacketized)
			require.Greater(t, len(live.RTPPackets), 1)
			require.Equal(t, original.RTPPackets[0].Timestamp, live.RTPPackets[0].Timestamp)
			require.Same(t, live, cacheRead(t, second))
			require.Same(t, live, cacheRead(t, add()))
			replay := cacheRead(t, c.subscribe(t, ""))
			require.False(t, replay.VideoPacketized)
			require.Len(t, replay.RTPPackets, 1)
			require.Equal(t, original.RTPPackets[len(original.RTPPackets)-1], replay.RTPPackets[0])
			require.Equal(t, replay.Payload, live.Payload)

			// Unlike an IDR with prepended parameter sets, a simple P frame
			// can reuse the exact incoming RTP packet references.
			next := make([]byte, 6400)
			next[0] = 0x41
			var frame unit.Payload = unit.PayloadH264{next}
			if _, ok := f.(*format.H265); ok {
				next[0], next[1] = 2, 1
				frame = unit.PayloadH265{next}
			}
			pframe := source.write(source.video, &unit.Unit{PTS: 93600, Payload: frame})
			require.Greater(t, len(pframe.RTPPackets), 1)
			for _, p := range pframe.RTPPackets {
				c.write(c.video, &unit.Unit{PTS: 93600, RTPPackets: []*rtp.Packet{p}})
				cacheRead(t, ordinary)
			}
			got := cacheRead(t, first)
			require.Same(t, got, cacheRead(t, second))
			require.Len(t, got.RTPPackets, len(pframe.RTPPackets))
			require.True(t, got.HasSingleAVCC())
			data, err := got.AVCC(0)
			require.NoError(t, err)
			require.Equal(t, next, data[4:])

			// Late AVCC readers must reuse the same bytes even when the
			// cache has discarded the RTP packet list.
			ch := make(chan *unit.Unit, 2)
			reader := &stream.Reader{Parent: test.NilLogger, AVCCVideo: true}
			reader.OnData(c.video, f, func(u *unit.Unit) error { ch <- u; return nil })
			c.st.AddLiveReader(reader, "")
			t.Cleanup(func() { c.st.RemoveReader(reader) })
			require.False(t, cacheRead(t, ch).HasSingleAVCC()) // IDR with parameters
			cached, err := cacheRead(t, ch).AVCC(0)
			require.NoError(t, err)
			require.Same(t, &data[0], &cached[0])
			for i, p := range pframe.RTPPackets {
				require.Same(t, p, got.RTPPackets[i])
			}
		})
	}
}

func TestGOPCacheSharedDelivery(t *testing.T) {
	c := newCacheTestClock(t, test.FormatH264, false, true)
	c.frame(0, true)
	c.sound(20)

	// Stall one reader during replay. Another must be able to process both
	// tracks and retain the original callback arguments as live data arrives.
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	add := func(borrow bool) <-chan *unit.Unit {
		ch := make(chan *unit.Unit, 16)
		r := &stream.Reader{
			Parent: test.NilLogger, SharedVideoRTP: true, BorrowUnit: borrow, SkipOutboundBytes: borrow,
		}
		for _, media := range c.st.OrigDesc.Medias {
			r.OnData(media, media.Formats[0], func(u *unit.Unit) error {
				if borrow {
					<-release
					copyUnit := *u
					ch <- &copyUnit
				} else {
					ch <- u
				}
				return nil
			})
		}
		c.st.AddLiveReader(r, "")
		t.Cleanup(func() {
			unblock()
			c.st.RemoveReader(r)
		})
		return ch
	}

	slow, fast := add(true), add(false)
	c.frame(40, false)
	c.sound(60)
	c.frame(80, false)
	c.sound(100)
	retained := make([]*unit.Unit, 0, 6)
	for range 6 {
		retained = append(retained, cacheRead(t, fast))
	}
	unblock()
	for i, original := range retained {
		other := cacheRead(t, slow)
		rate := int64(90000)
		if i%2 != 0 {
			rate = 8000
		}
		require.Equal(t, int64(i)*rate/50, original.PTS)
		require.Equal(t, retained[0].NTP.Add(time.Duration(i)*20*time.Millisecond), original.NTP)
		require.Equal(t, original, other)
		require.NotEmpty(t, other.RTPPackets)
	}
	require.Equal(t, c.st.InboundBytes(), c.st.OutboundBytes())
}

// Exercise identical already-packetized AUs. Wait for all callbacks on each
// iteration so a full queue cannot make a variant appear cheaper.
func BenchmarkGOPCacheLiveDelivery(b *testing.B) {
	const readers = 128
	for _, tc := range []struct {
		name           string
		shared, borrow bool
	}{
		{"callbacks", false, false},
		{"shared", true, false},
		{"sharedBorrow", true, true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			c := newCacheTestClock(b, test.FormatH264, false, true)
			var done sync.WaitGroup
			for range readers {
				r := &stream.Reader{Parent: test.NilLogger, SharedVideoRTP: tc.shared, BorrowUnit: tc.borrow}
				r.OnData(c.video, test.FormatH264, func(*unit.Unit) error {
					done.Done()
					return nil
				})
				c.st.AddLiveReader(r, "")
				b.Cleanup(func() { c.st.RemoveReader(r) })
			}
			var ms int64
			b.ReportAllocs()
			for b.Loop() {
				done.Add(readers)
				c.frame(ms, ms%2000 == 0)
				done.Wait()
				ms += 40
			}
		})
	}
}

func TestGOPCacheBoundWriter(t *testing.T) {
	c := newCacheTest(t, test.FormatH264)
	c.frame(0, true)
	var pending []any
	var run func(any) error
	var received []int64
	r := &stream.Reader{Parent: test.NilLogger, SharedVideoRTP: true}
	r.BindPlayback = func(consume func(any) error) func(int, any) bool {
		run = consume
		return func(count int, cb any) bool {
			require.Positive(t, count)
			if len(pending) == 3 {
				return false
			}
			pending = append(pending, cb)
			return true
		}
	}
	r.OnData(c.video, test.FormatH264, func(u *unit.Unit) error {
		received = append(received, u.PTS)
		return nil
	})
	c.st.AddLiveReader(r, "")
	c.frame(40, false)
	c.frame(80, false)
	c.frame(120, false)
	require.EqualValues(t, 1, r.OutboundFramesDiscarded())
	require.Empty(t, received)
	require.Len(t, pending, 3)
	require.NoError(t, run(pending[0]))
	require.NoError(t, run(pending[1]))
	c.st.RemoveReader(r)
	require.NoError(t, run(pending[2]))
	require.Equal(t, []int64{0, 3600}, received)
}

func TestGOPCacheMaxGroups(t *testing.T) {
	c := newCacheTest(t, test.FormatH264)
	// The time limit is intentionally much longer than a single group.
	for _, ms := range []int64{0, 1200, 4000} {
		c.frame(ms, true)
		c.sound(ms + 10)
	}
	c.frame(7100, false)
	c.conf.GOPCacheFastSend = conf.Duration(10 * time.Second)
	c.conf.GOPCacheMaxGroups = 2
	c.st.ConfigureGOPCache(c.conf)
	both := c.subscribe(t, "")
	require.EqualValues(t, 1200*90, cacheRead(t, both).PTS)
	require.EqualValues(t, 1210*8, cacheRead(t, both).PTS)
	// Shrinking must be immediate without waiting for another input frame.
	c.conf.GOPCacheMaxGroups = 1
	c.st.ConfigureGOPCache(c.conf)
	latest := c.subscribe(t, "fastsend=10")
	require.EqualValues(t, 4000*90, cacheRead(t, latest).PTS)
	require.EqualValues(t, 4010*8, cacheRead(t, latest).PTS)
	require.EqualValues(t, 7100*90, cacheRead(t, latest).PTS)
	c.frame(7300, true)
	require.EqualValues(t, 7300*90, cacheRead(t, latest).PTS)
	require.EqualValues(t, 7300*90, cacheRead(t, c.subscribe(t, "fastsend=10")).PTS)
	// Removing the count limit only restores future history.
	c.conf.GOPCacheMaxGroups = 0
	c.st.ConfigureGOPCache(c.conf)
	c.frame(8200, true)
	require.EqualValues(t, 7300*90, cacheRead(t, c.subscribe(t, "fastsend=10")).PTS)
	c.conf.GOPCacheMaxGroups = 1
	c.conf.GOPCacheMaxDuration = conf.Duration(time.Second)
	c.conf.GOPCacheFastSend = 0
	c.st.ConfigureGOPCache(c.conf)
	c.frame(9600, false)
	cold := c.subscribe(t, "")
	c.frame(9800, true)
	require.EqualValues(t, 9800*90, cacheRead(t, cold).PTS)
}
