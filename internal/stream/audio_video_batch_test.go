package stream_test

import (
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/conf"
	"github.com/bluenviron/mediamtx/internal/stream"
	"github.com/bluenviron/mediamtx/internal/test"
	"github.com/bluenviron/mediamtx/internal/unit"
)

const audioBatchDelay = 60 * time.Millisecond

func TestLiveAudioBatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v, a := test.UniqueMediaH264(), test.UniqueMediaMPEG4Audio()
		s := &stream.Stream{
			OrigDesc:       &description.Session{Medias: []*description.Media{v, a}},
			WriteQueueSize: 8, UDPMaxPayloadSize: 1462, Parent: test.NilLogger,
		}
		require.NoError(t, s.Initialize())
		defer s.Close()
		ss := &stream.SubStream{Stream: s}
		require.NoError(t, ss.Initialize())

		type result struct {
			pts     []int64
			flushes atomic.Int32
		}
		subscribe := func(video, batch bool) (*stream.Reader, *result) {
			got := &result{}
			r := &stream.Reader{
				Parent: test.NilLogger, AVCCVideo: true, BatchAudio: batch,
				Flush: func() error { got.flushes.Add(1); return nil },
			}
			cb := func(u *unit.Unit) error { got.pts = append(got.pts, u.PTS); return nil }
			r.OnData(a, a.Formats[0], cb)
			if video {
				r.OnData(v, v.Formats[0], cb)
			}
			s.AddReader(r)
			return r, got
		}
		audio := func(pts int64) {
			ss.WriteUnit(a, a.Formats[0], &unit.Unit{PTS: pts, Payload: unit.PayloadMPEG4Audio{{1, 2, 3}}})
			synctest.Wait()
		}
		video := func(pts int64) {
			ss.WriteUnit(v, v.Formats[0], &unit.Unit{PTS: pts, Payload: unit.PayloadH264{{0x65, 1}}})
			synctest.Wait()
		}
		one, first := subscribe(true, true)
		plain, regular := subscribe(true, false)
		defer s.RemoveReader(plain)
		only, sound := subscribe(false, true)
		defer s.RemoveReader(only)
		require.True(t, one.BatchingAudio())
		require.False(t, only.BatchingAudio())
		audio(1)
		require.Empty(t, first.pts)
		require.Equal(t, []int64{1}, sound.pts)
		late, second := subscribe(true, true)
		audio(2)
		video(3)
		require.Equal(t, []int64{1, 2, 3}, regular.pts)
		require.Equal(t, regular.pts, first.pts)
		require.Equal(t, 3, int(regular.flushes.Load()))
		require.Equal(t, 1, int(first.flushes.Load()))
		require.Equal(t, []int64{2, 3}, second.pts)
		audio(4)
		time.Sleep(audioBatchDelay - time.Millisecond)
		synctest.Wait()
		require.Equal(t, 1, int(first.flushes.Load()))
		time.Sleep(time.Millisecond)
		synctest.Wait()
		require.Equal(t, []int64{1, 2, 3, 4}, first.pts)
		require.Equal(t, 2, int(first.flushes.Load()))
		for i := int64(5); i <= 8; i++ {
			audio(i)
		}
		require.Equal(t, 3, int(first.flushes.Load()))
		audio(9)
		s.RemoveReader(one)
		s.RemoveReader(late)
		time.Sleep(2 * audioBatchDelay)
		synctest.Wait()
		require.Equal(t, []int64{1, 2, 3, 4, 5, 6, 7, 8}, first.pts)
		require.Equal(t, 3, int(first.flushes.Load()))
	})
}

func TestLiveAudioBatchBackpressure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v, a := test.UniqueMediaH264(), test.UniqueMediaMPEG4Audio()
		s := &stream.Stream{
			OrigDesc:       &description.Session{Medias: []*description.Media{v, a}},
			WriteQueueSize: 8, UDPMaxPayloadSize: 1462, Parent: test.NilLogger,
		}
		require.NoError(t, s.Initialize())
		defer s.Close()
		ss := &stream.SubStream{Stream: s}
		require.NoError(t, ss.Initialize())
		wait := make(chan struct{})
		var got []int64
		r := &stream.Reader{Parent: test.NilLogger, AVCCVideo: true, BatchAudio: true}
		r.OnData(v, v.Formats[0], func(*unit.Unit) error { <-wait; return nil })
		r.OnData(a, a.Formats[0], func(u *unit.Unit) error { got = append(got, u.PTS); return nil })
		s.AddReader(r)
		defer s.RemoveReader(r)
		ss.WriteUnit(v, v.Formats[0], &unit.Unit{Payload: unit.PayloadH264{{0x65, 1}}})
		synctest.Wait()
		for i := int64(1); i <= 9; i++ {
			ss.WriteUnit(a, a.Formats[0], &unit.Unit{PTS: i, Payload: unit.PayloadMPEG4Audio{{1, 2, 3}}})
			if i == 6 {
				time.Sleep(audioBatchDelay)
				synctest.Wait()
			}
		}
		time.Sleep(audioBatchDelay)
		synctest.Wait()
		close(wait)
		synctest.Wait()
		require.Equal(t, uint64(1), r.OutboundFramesDiscarded())
		require.Equal(t, []int64{1, 2, 3, 4, 5, 6, 7, 8}, got)
	})
}

func TestPlaybackAudioBatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v, a := test.UniqueMediaH264(), test.UniqueMediaMPEG4Audio()
		s := &stream.Stream{
			OrigDesc:       &description.Session{Medias: []*description.Media{v, a}},
			WriteQueueSize: 8, UDPMaxPayloadSize: 1462, Parent: test.NilLogger,
		}
		require.NoError(t, s.Initialize())
		defer s.Close()
		s.ConfigureGOPCache(&conf.Path{
			GOPCache: true, GOPCacheMaxDuration: conf.Duration(time.Minute),
			GOPCacheMaxSize: 1 << 20, GOPCacheMaxGroups: 1,
		})
		ss := &stream.SubStream{Stream: s}
		require.NoError(t, ss.Initialize())
		var weights []int
		var got, avcc []int64
		var reject bool
		r := &stream.Reader{Parent: test.NilLogger, SharedVideoRTP: true, FragmentedVideo: true, BatchAudio: true}
		r.BindPlayback = func(consume func(any) error) func(int, any) bool {
			return func(n int, item any) bool {
				weights = append(weights, n)
				if reject && n > 1 {
					return false
				}
				return consume(item) == nil
			}
		}
		other := &stream.Reader{Parent: test.NilLogger, AVCCVideo: true, BatchAudio: true}
		for _, m := range []*description.Media{a, v} {
			r.OnData(m, m.Formats[0], func(u *unit.Unit) error {
				got = append(got, u.PTS)
				return nil
			})
			other.OnData(m, m.Formats[0], func(u *unit.Unit) error {
				avcc = append(avcc, u.PTS)
				return nil
			})
		}
		s.AddLiveReader(r, "")
		defer s.RemoveReader(r)
		s.AddLiveReader(other, "")
		defer s.RemoveReader(other)
		require.True(t, r.BatchingAudio())
		audio := func(pts int64) {
			ss.WriteUnit(a, a.Formats[0], &unit.Unit{PTS: pts, Payload: unit.PayloadMPEG4Audio{{1, 2, 3}}})
		}
		ss.WriteUnit(v, v.Formats[0], &unit.Unit{PTS: 1, Payload: unit.PayloadH264{{0x65, 1}}})
		audio(1)
		require.Equal(t, []int64{1, 1}, got) // no waiting for a single RTP reader
		// A second RTP reader enables batching independently of the AVCC viewer.
		second := &stream.Reader{Parent: test.NilLogger, SharedVideoRTP: true, FragmentedVideo: true, BatchAudio: true}
		second.BindPlayback = func(consume func(any) error) func(int, any) bool {
			return func(_ int, item any) bool { return consume(item) == nil }
		}
		for _, m := range []*description.Media{a, v} {
			second.OnData(m, m.Formats[0], func(*unit.Unit) error { return nil })
		}
		s.AddLiveReader(second, "")
		defer s.RemoveReader(second)
		weights = nil
		audio(2)
		nalu := make([]byte, 3100)
		nalu[0] = 0x41
		ss.WriteUnit(v, v.Formats[0], &unit.Unit{PTS: 3, Payload: unit.PayloadH264{nalu}})
		synctest.Wait()
		require.Equal(t, []int{4}, weights) // one AAC packet and three FU packets
		require.Equal(t, []int64{1, 1, 2, 3}, got)
		require.Equal(t, got, avcc)

		audio(4)
		time.Sleep(25 * time.Millisecond)
		synctest.Wait()
		require.Equal(t, []int64{1, 1, 2, 3, 4}, got)
		require.Len(t, avcc, 4)
		reject = true
		weights = nil
		audio(5)
		ss.WriteUnit(v, v.Formats[0], &unit.Unit{PTS: 6, Payload: unit.PayloadH264{{0x41, 1}}})
		synctest.Wait()
		require.Equal(t, []int{2, 1, 1}, weights)
		require.Equal(t, []int64{1, 1, 2, 3, 4, 5, 6}, got)
		require.Equal(t, got, avcc)
		require.Zero(t, r.OutboundFramesDiscarded())
	})
}
