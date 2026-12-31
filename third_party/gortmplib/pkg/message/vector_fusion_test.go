package message

import (
	"bytes"
	"io"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/bluenviron/gortmplib/pkg/bytecounter"
)

// Exercise the production byte counter, which consumes the vector on WriteTo.
func BenchmarkFusionPlayback(b *testing.B) {
	w := &Writer{BW: bytecounter.NewWriter(io.Discard)}
	w.Initialize()
	w.rmw.SetChunkSize(65536)
	w.SetAutoFlush(false)
	a := &Audio{
		ChunkStreamID: AudioChunkStreamID, MessageStreamID: 1, Codec: CodecMPEG4Audio,
		AACType: AudioAACTypeAU, AU: make([]byte, 256),
	}
	v := &Video{
		ChunkStreamID: VideoChunkStreamID, MessageStreamID: 1, Codec: CodecH264,
		PacketType: VideoPacketTypeAU, AU: make([]byte, 15000),
	}
	b.ReportAllocs()
	for b.Loop() {
		for range 2 {
			a.DTS += 20 * time.Millisecond
			if err := w.Write(a); err != nil {
				b.Fatal(err)
			}
		}
		v.DTS += 40 * time.Millisecond
		if err := w.Write(v); err != nil {
			b.Fatal(err)
		}
		if err := w.Flush(); err != nil {
			b.Fatal(err)
		}
	}
}

type vectorSink struct {
	bytes.Buffer
	sizes []int
	slots net.Buffers
	fail  bool
}

func (s *vectorSink) WriteBuffers(p *net.Buffers) (int64, error) {
	s.sizes = append(s.sizes, len(*p))
	s.slots = *p
	if s.fail {
		*p = (*p)[1:]
		return 0, io.ErrClosedPipe
	}
	return p.WriteTo(&s.Buffer)
}

func TestFusionBufferedVector(t *testing.T) {
	var sink vectorSink
	var ref bytes.Buffer
	w := &Writer{BW: &sink}
	plain := &Writer{BW: &ref}
	for _, writer := range []*Writer{w, plain} {
		writer.Initialize()
		writer.rmw.SetChunkSize(65536)
		writer.SetAutoFlush(false)
	}
	for i, size := range []int{250, 4078, 260, 255} {
		a := &Audio{
			ChunkStreamID: 4, MessageStreamID: 1, Codec: CodecMPEG4Audio, AACType: AudioAACTypeAU,
			DTS: time.Duration(i) * time.Second, AU: bytes.Repeat([]byte{byte(i)}, size),
		}
		v := &Video{
			ChunkStreamID: 6, MessageStreamID: 1, Codec: CodecH264, PacketType: VideoPacketTypeAU,
			DTS: time.Duration(i+1) * 0x1000000 * time.Millisecond, AU: bytes.Repeat([]byte{byte(i + 2)}, 15000+i),
		}
		for _, writer := range []*Writer{w, plain} {
			require.NoError(t, writer.Write(a))
			require.NoError(t, writer.Write(v))
			require.NoError(t, writer.Flush())
		}
		for _, slot := range sink.slots {
			require.Nil(t, slot)
		}
		clear(a.AU)
		clear(v.AU)
	}
	require.Equal(t, ref.Bytes(), sink.Bytes())
	require.Equal(t, []int{2, 4, 2, 2}, sink.sizes)
	sink.fail = true
	err := w.Write(&Video{
		ChunkStreamID: 6, Codec: CodecH264, PacketType: VideoPacketTypeAU, AU: make([]byte, 8192),
	})
	require.ErrorIs(t, err, io.ErrClosedPipe)
	for _, slot := range sink.slots {
		require.Nil(t, slot)
	}
}

// Compare the TCP vector path against a scalar writer, including the
// continuation headers after a timestamp rollover and a full vector.
func TestFusionFragmentVectors(t *testing.T) {
	const size = 65536
	var sink vectorSink
	var ref bytes.Buffer
	w, plain := &Writer{BW: &sink}, &Writer{BW: &ref}
	for _, writer := range []*Writer{w, plain} {
		writer.Initialize()
		writer.rmw.SetChunkSize(size)
		writer.SetAutoFlush(false)
	}

	for i, tc := range []struct {
		length int
		ms     int64
		calls  int
	}{
		{size - 5, 0, 1}, // exactly one chunk including the codec prefix
		{size - 4, 0x1000000, 1},
		{size - 4, 0x2000001, 1},
		{size - 4, 0x3000002, 1},
		{2*size - 5, 100, 1},
		{16*size - 5, 140, 1},
		{16*size - 4, 180, 2},
	} {
		a := &Audio{ChunkStreamID: 4, Codec: CodecMPEG4Audio, AACType: AudioAACTypeAU, AU: make([]byte, 240)}
		v := &Video{ChunkStreamID: 6, Codec: CodecH264, PacketType: VideoPacketTypeAU,
			DTS: time.Duration(tc.ms) * time.Millisecond, AU: bytes.Repeat([]byte{byte(i + 1)}, tc.length)}
		sink.sizes = nil
		for _, writer := range []*Writer{w, plain} {
			require.NoError(t, writer.Write(a))
			require.NoError(t, writer.Write(v))
			require.NoError(t, writer.Flush())
		}
		require.Len(t, sink.sizes, tc.calls)
		require.Equal(t, ref.Bytes(), sink.Bytes())
		for _, slot := range sink.slots {
			require.Nil(t, slot)
		}
	}

	sink.fail = true
	err := w.Write(&Video{ChunkStreamID: 6, Codec: CodecH264, PacketType: VideoPacketTypeAU, AU: make([]byte, 2*size)})
	require.ErrorIs(t, err, io.ErrClosedPipe)
	for _, slot := range sink.slots {
		require.Nil(t, slot)
	}
}

type scalarVectorSink struct{ vectorSink }

func (*scalarVectorSink) SupportsWritev() bool { return false }

func TestFusionFragmentFallback(t *testing.T) {
	for _, ack := range []bool{false, true} {
		var sink scalarVectorSink
		w := &Writer{BW: &sink, CheckAcknowledge: ack}
		if ack {
			w.BW = &sink.vectorSink
		}
		w.Initialize()
		w.rmw.SetChunkSize(65536)
		require.NoError(t, w.Write(&Video{ChunkStreamID: 6, Codec: CodecH264,
			PacketType: VideoPacketTypeAU, AU: make([]byte, 140000)}))
		require.Len(t, sink.sizes, 3)
	}
}
