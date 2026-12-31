package srt

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mpegts"
	tscodecs "github.com/bluenviron/mediacommon/v2/pkg/formats/mpegts/codecs"
	srt "github.com/datarhei/gosrt"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/auth"
	"github.com/bluenviron/mediamtx/internal/conf"
	"github.com/bluenviron/mediamtx/internal/defs"
	"github.com/bluenviron/mediamtx/internal/stream"
	"github.com/bluenviron/mediamtx/internal/test"
	"github.com/bluenviron/mediamtx/internal/unit"
)

func TestSharedMuxerMultiReaderAndCleanup(t *testing.T) {
	desc := &description.Session{Medias: []*description.Media{test.MediaH264}}
	strm := &stream.Stream{
		OrigDesc:          desc,
		WriteQueueSize:    512,
		UDPMaxPayloadSize: 1462,
		Parent:            test.NilLogger,
	}
	require.NoError(t, strm.Initialize())
	defer strm.Close()

	subStream := &stream.SubStream{Stream: strm, UseRTPPackets: false}
	require.NoError(t, subStream.Initialize())

	pathManager := &test.PathManager{
		AddReaderImpl: func(_ defs.PathAddReaderReq) (*defs.PathAddReaderRes, error) {
			return &defs.PathAddReaderRes{
				Path:    &dummyPath{},
				AuthRes: &auth.Result{},
				Stream:  strm,
			}, nil
		},
	}

	s := &Server{
		Address:           "127.0.0.1:0",
		ReadTimeout:       conf.Duration(10 * time.Second),
		WriteTimeout:      conf.Duration(10 * time.Second),
		UDPMaxPayloadSize: 1472,
		PathManager:       pathManager,
		Parent:            test.NilLogger,
	}
	require.NoError(t, s.Initialize())
	defer s.Close()

	dial := func() srt.Conn {
		c := srt.DefaultConfig()
		c.StreamId = "read:teststream"
		c.Latency = 20 * time.Millisecond
		conn, err := srt.Dial("srt", s.ln.Addr().String(), c)
		require.NoError(t, err)
		return conn
	}

	r1 := dial()
	defer r1.Close()
	strm.WaitForReaders()

	// Write a first keyframe + P-frame so reader 1 starts receiving.
	subStream.WriteUnit(desc.Medias[0], desc.Medias[0].Formats[0], &unit.Unit{
		PTS:     0,
		Payload: unit.PayloadH264{{5, 1}},
	})
	subStream.WriteUnit(desc.Medias[0], desc.Medias[0].Formats[0], &unit.Unit{
		PTS:     3600,
		Payload: unit.PayloadH264{{1, 2}},
	})

	// Second reader joins mid-stream and shares the same muxer.
	r2 := dial()
	defer r2.Close()

	require.Eventually(t, func() bool {
		s.muxersMu.Lock()
		defer s.muxersMu.Unlock()
		m := s.muxers[strm]
		if m == nil {
			return false
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		return len(m.subs) == 2
	}, 2*time.Second, 10*time.Millisecond)

	// Next keyframe + following frame should activate r2 cleanly with PAT/PMT.
	subStream.WriteUnit(desc.Medias[0], desc.Medias[0].Formats[0], &unit.Unit{
		PTS:     7200,
		Payload: unit.PayloadH264{{5, 3}},
	})
	subStream.WriteUnit(desc.Medias[0], desc.Medias[0].Formats[0], &unit.Unit{
		PTS:     10800,
		Payload: unit.PayloadH264{{5, 4}},
	})

	// Both readers must initialize MPEG-TS and decode H264.
	for i, c := range []srt.Conn{r1, r2} {
		mr := &mpegts.Reader{R: c}
		require.NoError(t, mr.Initialize(), "reader %d init", i)
		require.Len(t, mr.Tracks(), 1)
		_, ok := mr.Tracks()[0].Codec.(*tscodecs.H264)
		require.True(t, ok)

		got := false
		mr.OnDataH264(mr.Tracks()[0], func(_, _ int64, au [][]byte) error {
			require.NotEmpty(t, au)
			got = true
			return nil
		})
		for !got {
			require.NoError(t, mr.Read())
		}
	}

	require.Greater(t, strm.OutboundBytes(), uint64(0))

	r1.Close()
	r2.Close()

	// Shared muxer must be cleaned up once writes observe peer shutdown.
	require.Eventually(t, func() bool {
		subStream.WriteUnit(desc.Medias[0], desc.Medias[0].Formats[0], &unit.Unit{
			PTS:     14400,
			Payload: unit.PayloadH264{{5, 5}},
		})
		s.muxersMu.Lock()
		defer s.muxersMu.Unlock()
		return len(s.muxers) == 0
	}, 3*time.Second, 20*time.Millisecond)
}

type countSRTConn struct {
	srt.Conn
	n atomic.Int64
}

func (c *countSRTConn) Write(p []byte) (int, error) {
	c.n.Add(int64(len(p)))
	return len(p), nil
}

func (c *countSRTConn) SetWriteDeadline(time.Time) error {
	return nil
}

func TestSharedMuxerDetachesOnError(t *testing.T) {
	desc := &description.Session{Medias: []*description.Media{test.MediaH264}}
	strm := &stream.Stream{
		OrigDesc:          desc,
		WriteQueueSize:    512,
		UDPMaxPayloadSize: 1462,
		Parent:            test.NilLogger,
	}
	require.NoError(t, strm.Initialize())
	defer strm.Close()

	ss := &stream.SubStream{Stream: strm, UseRTPPackets: false}
	require.NoError(t, ss.Initialize())

	write := func(pts int64, au unit.PayloadH264) {
		ss.WriteUnit(desc.Medias[0], desc.Medias[0].Formats[0], &unit.Unit{PTS: pts, Payload: au})
		time.Sleep(200 * time.Microsecond)
	}

	s := &Server{
		Parent: test.NilLogger,
		muxers: make(map[*stream.Stream]*sharedMuxer),
	}
	c1, c2 := &countSRTConn{}, &countSRTConn{}

	s1, err := s.subscribeSharedMuxer(strm, c1, time.Second)
	require.NoError(t, err)

	key := unit.PayloadH264{{5, 1}}
	write(90000, key)
	write(93600, unit.PayloadH264{{1, 2}})
	write(90000, unit.PayloadH264{{1, 2}}) // non-monotonic DTS triggers muxer error

	select {
	case err = <-s1.Error():
		require.Error(t, err)
	case <-time.After(time.Second):
		t.Fatal("muxer did not report error")
	}

	// New viewer joining before viewer 1 closes must attach to a fresh healthy muxer.
	s2, err := s.subscribeSharedMuxer(strm, c2, time.Second)
	require.NoError(t, err)
	defer s2.Close()
	s1.Close()

	pts := int64(180000)
	for range 5 {
		write(pts, key)
		pts += 3600
	}

	require.Eventually(t, func() bool {
		return c2.n.Load() > 0
	}, time.Second, 10*time.Millisecond)
	require.Empty(t, s2.Error())
}
