package stream_test

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/stream"
	"github.com/bluenviron/mediamtx/internal/test"
	"github.com/bluenviron/mediamtx/internal/unit"
)

type countingAudio struct {
	created, closed, inputs atomic.Int32
}

func (c *countingAudio) create() stream.AudioTranscoder {
	c.created.Add(1)
	return c
}

func (c *countingAudio) Close() {
	c.closed.Add(1)
}

func (c *countingAudio) Transcode(u *unit.Unit) ([]*unit.Unit, error) {
	c.inputs.Add(1)
	return []*unit.Unit{{PTS: u.PTS, Payload: unit.PayloadMPEG4Audio{{byte(u.PTS)}}}}, nil
}

func TestSharedAudio(t *testing.T) {
	g := &format.G711{PayloadTyp: 8, SampleRate: 8000, ChannelCount: 1}
	m := &description.Media{Type: description.MediaTypeAudio, Formats: []format.Format{g}}
	s := &stream.Stream{
		CameraSource: true, OrigDesc: &description.Session{Medias: []*description.Media{m}},
		WriteQueueSize: 8, UDPMaxPayloadSize: 1462, Parent: test.NilLogger,
	}
	require.NoError(t, s.Initialize())
	closeStream := sync.OnceFunc(s.Close)
	defer closeStream()
	ss := &stream.SubStream{Stream: s}
	require.NoError(t, ss.Initialize())

	var c countingAudio
	subscribe := func(cb stream.OnDataFunc) *stream.Reader {
		r := &stream.Reader{CameraSource: true, Parent: test.NilLogger}
		r.TranscodeAudio(g, &format.MPEG4Audio{}, c.create)
		r.OnData(m, g, cb)
		require.Equal(t, []format.Format{g}, r.Formats())
		require.Equal(t, []format.Format{&format.MPEG4Audio{}}, r.OutputFormats())
		s.AddReader(r)
		return r
	}
	write := func(pts int64) {
		ss.WriteUnit(m, g, &unit.Unit{PTS: pts, Payload: unit.PayloadG711{byte(pts)}})
	}
	read := func(ch chan *unit.Unit) *unit.Unit {
		t.Helper()
		select {
		case u := <-ch:
			return u
		case <-time.After(3 * time.Second):
			t.Fatal("missing audio")
			return nil
		}
	}

	raw := make(chan *unit.Unit, 64)
	native := &stream.Reader{CameraSource: true, Parent: test.NilLogger}
	native.OnData(m, g, func(u *unit.Unit) error { raw <- u; return nil })
	require.Equal(t, []format.Format{g}, native.OutputFormats())
	s.AddReader(native)
	defer s.RemoveReader(native)
	write(0)
	require.IsType(t, unit.PayloadG711{}, read(raw).Payload)
	require.Zero(t, c.created.Load())

	blocked := make(chan struct{})
	release := sync.OnceFunc(func() { close(blocked) })
	defer release()
	first := make(chan *unit.Unit, 16)
	slow := subscribe(func(u *unit.Unit) error {
		first <- u
		<-blocked
		return nil
	})
	fast := make(chan *unit.Unit, 1)
	other := subscribe(func(u *unit.Unit) error { fast <- u; return nil })
	require.Zero(t, c.created.Load())

	write(1)
	out := read(fast)
	require.Same(t, out, read(first))
	require.IsType(t, unit.PayloadMPEG4Audio{}, out.Payload)
	require.IsType(t, unit.PayloadG711{}, read(raw).Payload)

	// A new reader gets no backlog. Its write error affects that reader only.
	writeErr := errors.New("client closed")
	late := subscribe(func(u *unit.Unit) error {
		if u.PTS != 2 {
			return errors.New("unexpected earlier sample")
		}
		return writeErr
	})
	// Short-lived viewers attach and detach while the same track is live.
	var viewers sync.WaitGroup
	for range 4 {
		viewers.Go(func() {
			for range 16 {
				r := subscribe(func(*unit.Unit) error { return nil })
				s.RemoveReader(r)
			}
		})
	}
	for i := int64(2); i <= 20; i++ {
		write(i)
		require.Equal(t, i, read(fast).PTS)
		require.Equal(t, i, read(raw).PTS)
	}
	viewers.Wait()
	select {
	case err := <-late.Error():
		require.ErrorIs(t, err, writeErr)
	case <-time.After(3 * time.Second):
		t.Fatal("reader did not report a write error")
	}
	s.RemoveReader(late)
	require.Positive(t, slow.OutboundFramesDiscarded())
	require.Zero(t, other.OutboundFramesDiscarded())
	require.EqualValues(t, 1, c.created.Load())
	require.EqualValues(t, 20, c.inputs.Load())

	release()
	s.RemoveReader(slow)
	require.Zero(t, c.closed.Load())
	s.RemoveReader(other)
	require.EqualValues(t, 1, c.closed.Load())

	// The native reader is still attached, but there is no conversion left.
	write(21)
	require.EqualValues(t, 21, read(raw).PTS)
	require.EqualValues(t, 20, c.inputs.Load())

	rejoined := subscribe(func(u *unit.Unit) error { fast <- u; return nil })
	write(22)
	require.EqualValues(t, 22, read(fast).PTS)
	require.EqualValues(t, 2, c.created.Load())
	closeStream()
	require.EqualValues(t, 2, c.closed.Load())
	s.RemoveReader(rejoined)
	require.EqualValues(t, 2, c.closed.Load())
}
