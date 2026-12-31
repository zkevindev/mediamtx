package rawmessage

import (
	"bytes"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/bluenviron/gortmplib/pkg/bytecounter"
)

func fusionWire(tb testing.TB, size, chunkSize int) []byte {
	tb.Helper()
	var buf bytes.Buffer
	w := &Writer{BW: &buf}
	w.Initialize()
	w.SetChunkSize(uint32(chunkSize))
	// Cover all four starting header types and extended timestamps.
	for i, n := range []int{size - 1, size, size, size} {
		msg := &Message{
			ChunkStreamID: 6, Type: 9, MessageStreamID: 1,
			Timestamp: time.Duration([]int{0x1000000, 0x2000000, 0x2000028, 0x2000050}[i]) * time.Millisecond,
			Body:      bytes.Repeat([]byte{byte(i + 1)}, n),
		}
		require.NoError(tb, w.Write(msg))
	}
	return buf.Bytes()
}

func TestFusionContinuations(t *testing.T) {
	for _, n := range []int{512, maxDirectBodySize, maxDirectBodySize + 1} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			wire := fusionWire(t, n, 128)
			bc := bytecounter.NewReader(bytes.NewReader(wire))
			var acks int
			r := &Reader{BR: bc, BCR: bc, OnAckNeeded: func(uint32) error { acks++; return nil }}
			r.Initialize()
			r.SetWindowAckSize(128)
			var got []*Message
			for range 4 {
				msg, err := r.Read()
				require.NoError(t, err)
				got = append(got, msg)
			}
			require.Greater(t, acks, 4)
			for i, m := range got {
				require.Equal(t, bytes.Repeat([]byte{byte(i + 1)}, []int{n - 1, n, n, n}[i]), m.Body)
				require.Equal(t, time.Duration([]int{0x1000000, 0x2000000, 0x2000028, 0x2000050}[i])*time.Millisecond, m.Timestamp)
			}
			_, err := r.Read()
			require.ErrorIs(t, err, io.EOF)
			require.Nil(t, r.chunkStreams[6].curBody)
			for _, f := range r.chunkStreams[6].curBodyFragments[:cap(r.chunkStreams[6].curBodyFragments)] {
				require.Nil(t, f)
			}
		})
	}
}

func TestFusionChunkInterleaveAndAbort(t *testing.T) {
	for _, abort := range []bool{false, true} {
		// Split stream 6 across a complete message on stream 7.
		first := []byte{6, 0, 0, 0, 0, 0, 7, 9, 1, 0, 0, 0, 1, 2, 3, 4}
		other := []byte{7, 0, 0, 0, 0, 0, 2, 8, 1, 0, 0, 0, 10, 11}
		last := []byte{0xc6, 5, 6, 7}
		if abort {
			last = []byte{6, 0, 0, 1, 0, 0, 3, 9, 1, 0, 0, 0, 5, 6, 7}
		}
		r := &Reader{BR: bytes.NewReader(bytes.Join([][]byte{first, other, last}, nil))}
		r.Initialize()
		require.NoError(t, r.SetChunkSize(4))
		msg, err := r.Read()
		require.NoError(t, err)
		require.Equal(t, []byte{10, 11}, msg.Body)
		want := []byte{1, 2, 3, 4, 5, 6, 7}
		if abort {
			r.AbortChunkStream(6)
			require.Nil(t, r.chunkStreams[6].curBody)
			want = want[4:]
		}
		msg, err = r.Read()
		require.NoError(t, err)
		require.Equal(t, want, msg.Body)
	}
}

func BenchmarkFusionContinuations(b *testing.B) {
	for _, chunkSize := range []int{128, 4096, 65536} {
		b.Run(fmt.Sprint(chunkSize), func(b *testing.B) {
			wire := fusionWire(b, 16000, chunkSize)
			buf := bytes.NewReader(wire)
			r := &Reader{BR: buf}
			r.Initialize()
			require.NoError(b, r.SetChunkSize(uint32(chunkSize)))
			b.ReportAllocs()
			for b.Loop() {
				buf.Reset(wire)
				for range 4 {
					if _, err := r.Read(); err != nil {
						b.Fatal(err)
					}
				}
			}
		})
	}
}

func TestFusionReadIntoBoundaries(t *testing.T) {
	for _, size := range []int{0, 1, 64, 65535, 65536, 65537, 2*65536 + 57} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			const chunkSize = 1301 // crosses a block boundary inside a chunk
			var wire bytes.Buffer
			w := &Writer{BW: &wire}
			w.Initialize()
			w.SetChunkSize(chunkSize)
			for i := range 3 {
				m := &Message{
					ChunkStreamID: 6, Type: 9, MessageStreamID: 1,
					Timestamp: time.Duration(i) * time.Millisecond, Body: bytes.Repeat([]byte{byte(i + 1)}, size),
				}
				require.NoError(t, w.Write(m))
			}
			r := &Reader{BR: &wire}
			r.Initialize()
			require.Error(t, r.SetChunkSize(0))
			require.NoError(t, r.SetChunkSize(chunkSize))
			var dst Message
			var retained [][]byte
			for i := range 3 {
				require.NoError(t, r.ReadInto(&dst))
				require.Equal(t, time.Duration(i)*time.Millisecond, dst.Timestamp)
				retained = append(retained, dst.Body)
			}
			for i, b := range retained {
				require.Equal(t, bytes.Repeat([]byte{byte(i + 1)}, size), b)
			}
		})
	}
}

func TestFusionReadLimits(t *testing.T) {
	// Reject the size from the header before waiting for the first body byte.
	r := &Reader{BR: bytes.NewReader([]byte{6, 0, 0, 0, 0xff, 0xff, 0xff, 9, 1, 0, 0, 0})}
	r.Initialize()
	_, err := r.Read()
	require.ErrorContains(t, err, "exceeds maximum")
	require.Nil(t, r.chunkStreams[6].curBody)

	// A huge declared size with a tiny first chunk must not reserve the entire body.
	r = &Reader{BR: bytes.NewReader([]byte{6, 0, 0, 0, 0x80, 0, 0, 9, 1, 0, 0, 0, 1})}
	r.Initialize()
	require.NoError(t, r.SetChunkSize(1))
	_, err = r.Read()
	require.ErrorIs(t, err, io.EOF)
	rc := r.chunkStreams[6]
	require.Len(t, rc.curBodyFragments, 1)
	require.Len(t, rc.curBodyFragments[0], maxDirectBodySize)
	r.AbortChunkStream(6)
	require.Empty(t, rc.curBodyFragments)
	require.Nil(t, rc.curBodyFragments[:1][0])
}

func TestFusionWriteBufferGrowth(t *testing.T) {
	var wire bytes.Buffer
	w := &Writer{BW: &wire}
	w.Initialize()
	w.SetChunkSize(65536)
	w.SetAutoFlush(false)
	require.Equal(t, initialWriteBufSize, cap(w.buf))
	for range 3 {
		require.NoError(t, w.WriteWithPayload(&Message{ChunkStreamID: 4, Type: 8, Body: []byte{0xaf, 1}}, bytes.Repeat([]byte{7}, 600)))
	}
	require.Empty(t, wire.Bytes())
	require.Equal(t, defaultWriteBufSize, cap(w.buf))
	require.NoError(t, w.Flush())
	r := &Reader{BR: &wire}
	r.Initialize()
	require.NoError(t, r.SetChunkSize(65536))
	for range 3 {
		m, err := r.Read()
		require.NoError(t, err)
		require.Equal(t, append([]byte{0xaf, 1}, bytes.Repeat([]byte{7}, 600)...), m.Body)
	}
}

func BenchmarkFusionLargeRead(b *testing.B) {
	wire := fusionWire(b, 100000, 4096)
	buf := bytes.NewReader(wire)
	r := &Reader{BR: buf}
	r.Initialize()
	require.NoError(b, r.SetChunkSize(4096))
	var dst Message
	b.ReportAllocs()
	for b.Loop() {
		buf.Reset(wire)
		for range 4 {
			if err := r.ReadInto(&dst); err != nil {
				b.Fatal(err)
			}
		}
	}
}

// Abort one large message while another still owns its assembly blocks.
// A later message can reuse the released blocks, never the completed body.
func TestFusionLargeInterleavedAbort(t *testing.T) {
	const size = 4096
	encode := func(id, value byte, length int) []byte {
		var buf bytes.Buffer
		w := &Writer{BW: &buf}
		w.Initialize()
		w.SetChunkSize(size)
		require.NoError(t, w.Write(&Message{
			ChunkStreamID: id, Type: 9, MessageStreamID: 1, Body: bytes.Repeat([]byte{value}, length),
		}))
		return buf.Bytes()
	}
	const split = 12 + 17*size + 16
	a := encode(6, 1, 3*maxDirectBodySize)
	b := encode(7, 2, 2*maxDirectBodySize+1)
	other := encode(8, 3, 1)
	c := encode(6, 4, maxDirectBodySize+1)
	wire := bytes.Join([][]byte{a[:split], b[:split], other, c, b[split:]}, nil)
	r := &Reader{BR: bytes.NewReader(wire)}
	r.Initialize()
	require.NoError(t, r.SetChunkSize(size))
	msg, err := r.Read()
	require.NoError(t, err)
	require.Equal(t, byte(8), msg.ChunkStreamID)
	require.Len(t, r.chunkStreams[6].curBodyFragments, 2)
	r.AbortChunkStream(6)
	for _, block := range r.chunkStreams[6].curBodyFragments[:2] {
		require.Nil(t, block)
	}
	first, err := r.Read()
	require.NoError(t, err)
	second, err := r.Read()
	require.NoError(t, err)
	require.Equal(t, bytes.Repeat([]byte{4}, maxDirectBodySize+1), first.Body)
	require.Equal(t, bytes.Repeat([]byte{2}, 2*maxDirectBodySize+1), second.Body)
}
