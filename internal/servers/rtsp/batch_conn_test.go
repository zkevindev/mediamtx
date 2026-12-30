package rtsp

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/test"
)

type batchSink struct {
	net.Conn
	writes chan []byte
	fail   bool
}

func (s *batchSink) Write(p []byte) (int, error) {
	s.writes <- bytes.Clone(p)
	if s.fail {
		return 0, io.ErrClosedPipe
	}
	return len(p), nil
}

func (s *batchSink) Close() error { return nil }

func batchFrame(pt byte, ts uint32, size int) []byte {
	p := make([]byte, size)
	p[0], p[4], p[5] = '$', 0x80, pt
	binary.BigEndian.PutUint16(p[2:], uint16(size-4))
	binary.BigEndian.PutUint32(p[8:], ts)
	return p
}

func newBatchTest(t *testing.T, fail bool) (*batchConn, func() []byte) {
	t.Helper()
	sink := &batchSink{writes: make(chan []byte, 8), fail: fail}
	c := &batchConn{Conn: sink}
	c.setMedias(&gortsplib.SessionStats{Medias: map[*description.Media]gortsplib.SessionStatsMedia{
		{}: {Formats: map[format.Format]gortsplib.SessionStatsFormat{test.FormatH264: {LocalSSRC: 0}}},
		{}: {Formats: map[format.Format]gortsplib.SessionStatsFormat{
			&format.Opus{PayloadTyp: test.FormatH264.PayloadType()}: {LocalSSRC: 1},
		}},
	}})
	t.Cleanup(func() { _ = c.Close() })
	return c, func() []byte {
		t.Helper()
		select {
		case data := <-sink.writes:
			return data
		case <-time.After(time.Second):
			t.Fatal("missing TCP write")
			return nil
		}
	}
}

func TestBatchConn(t *testing.T) {
	pt := test.FormatH264.PayloadType()
	t.Run("marker", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c, read := newBatchTest(t, false)
			p := batchFrame(pt, 42, 1400)
			first := bytes.Clone(p)
			n, err := c.Write(p)
			require.NoError(t, err)
			require.Equal(t, len(p), n)
			p[5] |= 0x80 // gortsplib reuses its interleaved buffer
			_, err = c.Write(p)
			require.NoError(t, err)
			require.Equal(t, append(first, p...), read())
		})
	})
	for name, next := range map[string][]byte{
		"RTCP":      batchFrame(200, 42, 32),
		"audio":     batchFrame(8, 42, 32),
		"timestamp": batchFrame(pt|128, 43, 32),
		"size":      batchFrame(pt|128, 42, maxBatchSize),
		"pause":     []byte("RTSP/1.0 200 OK\r\n\r\n"),
	} {
		t.Run(name, func(t *testing.T) {
			c, read := newBatchTest(t, false)
			first := batchFrame(pt, 42, 32)
			_, err := c.Write(first)
			require.NoError(t, err)
			_, err = c.Write(next)
			require.NoError(t, err)
			require.Equal(t, first, read())
			require.Equal(t, next, read())
		})
	}
	t.Run("missing marker", func(t *testing.T) {
		c, read := newBatchTest(t, false)
		first := batchFrame(pt, 42, 20)
		_, err := c.Write(first)
		require.NoError(t, err)
		require.Equal(t, first, read())
	})
	t.Run("timer write error", func(t *testing.T) {
		c, read := newBatchTest(t, true)
		first := batchFrame(pt, 42, 20)
		_, err := c.Write(first)
		require.NoError(t, err)
		require.Equal(t, first, read())
		_, err = c.Write(first)
		require.ErrorIs(t, err, io.ErrClosedPipe)
	})
}

func TestBatchConnAmbiguousPayloadType(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, read := newBatchTest(t, false)
		pt := test.FormatH264.PayloadType()
		first := batchFrame(pt, 42, 20)
		next := batchFrame(pt|128, 42, 20)
		// Same PT as video, but these packets carry the audio SSRC.
		binary.BigEndian.PutUint32(first[12:], 1)
		binary.BigEndian.PutUint32(next[12:], 1)
		_, err := c.Write(first)
		require.NoError(t, err)
		_, err = c.Write(next)
		require.NoError(t, err)
		require.Equal(t, first, read())
		require.Equal(t, next, read())
	})
}

func TestBatchConnClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, _ := newBatchTest(t, false)
		first := batchFrame(test.FormatH264.PayloadType(), 42, 20)
		_, err := c.Write(first)
		require.NoError(t, err)
		require.NoError(t, c.Close())
		time.Sleep(2 * maxBatchDelay)
		synctest.Wait()
		require.Empty(t, c.Conn.(*batchSink).writes)
		_, err = c.Write(first)
		require.ErrorIs(t, err, net.ErrClosed)
	})
}

func TestBatchConnVectorBarrier(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, read := newBatchTest(t, false)
		// A wrapped transport must not be selected for vector writes.
		require.False(t, c.SupportsRTPBuffers())
		first := batchFrame(test.FormatH264.PayloadType(), 42, 32)
		_, err := c.Write(first)
		require.NoError(t, err)
		parts := net.Buffers{[]byte("header"), []byte("payload")}
		n, err := c.WriteRTPBuffers(&parts)
		require.NoError(t, err)
		require.EqualValues(t, 13, n)
		require.Equal(t, first, read())
		require.Equal(t, []byte("header"), read())
		require.Equal(t, []byte("payload"), read())
		require.NoError(t, c.Close())
		_, err = c.WriteRTPBuffers(&parts)
		require.ErrorIs(t, err, net.ErrClosed)
	})
}
