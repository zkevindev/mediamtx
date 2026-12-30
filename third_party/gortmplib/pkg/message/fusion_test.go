package message

import (
	"bytes"
	"io"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/bluenviron/gortmplib/pkg/rawmessage"
)

type fusionSink struct {
	bytes.Buffer
	writes int
	err    error
}

func (s *fusionSink) Write(data []byte) (int, error) {
	s.writes++
	if s.err != nil {
		return 0, s.err
	}
	return s.Buffer.Write(data)
}

func TestFusionVideoChunks(t *testing.T) {
	for _, size := range []uint32{1, 4, 5, 6, 128, 4096, 65536} {
		t.Run(strconv.Itoa(int(size)), func(t *testing.T) {
			var got, want bytes.Buffer
			w := &Writer{BW: &got}
			w.Initialize()
			w.rmw.SetChunkSize(size)
			ref := &rawmessage.Writer{BW: &want}
			ref.Initialize()
			ref.SetChunkSize(size)
			for i, length := range []int{13, 13, 13, 13, 4096, 16000, 32768, 73000} {
				m := &Video{Codec: CodecH264, FrameType: VideoFrameTypeInterFrame, PacketType: VideoPacketTypeAU,
					ChunkStreamID: 6, MessageStreamID: 0x1000000, AU: bytes.Repeat([]byte{byte(i)}, length),
					DTS: (0x1000000 + time.Duration(i*40)) * time.Millisecond, PTSDelta: -time.Millisecond}
				raw, err := m.marshal()
				require.NoError(t, err)
				require.NoError(t, ref.Write(raw))
				require.NoError(t, w.Write(m))
				clear(m.AU)
			}
			require.Equal(t, want.Bytes(), got.Bytes())
		})
	}
}

func TestFusionVideoWrite(t *testing.T) {
	v := &Video{Codec: CodecH264, FrameType: VideoFrameTypeKeyFrame, PacketType: VideoPacketTypeAU,
		ChunkStreamID: 6, MessageStreamID: 0x1000000, AU: bytes.Repeat([]byte{0x55}, 16000)}
	var sink fusionSink
	w := &Writer{BW: &sink}
	w.Initialize()
	w.rmw.SetChunkSize(65536)
	require.NoError(t, w.Write(v))
	require.Equal(t, 1, sink.writes)
	sink.err = io.ErrClosedPipe
	require.ErrorIs(t, w.Write(v), io.ErrClosedPipe)

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			var dst bytes.Buffer
			writer := &Writer{BW: &dst}
			writer.Initialize()
			writer.rmw.SetChunkSize(65536)
			for range 20 {
				if err := writer.Write(v); err != nil {
					t.Error(err)
					return
				}
			}
			if bytes.Count(dst.Bytes(), v.AU) != 20 {
				t.Error("corrupted shared access unit")
			}
		})
	}
	wg.Wait()
}
