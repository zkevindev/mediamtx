package message

import (
	"bytes"
	"io"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/bluenviron/gortmplib/pkg/rawmessage"
)

func TestFusionAudioChunks(t *testing.T) {
	for _, size := range []uint32{1, 2, 128, 4096, 65536} {
		t.Run(strconv.Itoa(int(size)), func(t *testing.T) {
			var wire, ref bytes.Buffer
			w := &Writer{BW: &wire}
			w.Initialize()
			w.rmw.SetChunkSize(size)
			refWriter := &rawmessage.Writer{BW: &ref}
			refWriter.Initialize()
			refWriter.SetChunkSize(size)
			for i, codec := range []uint8{CodecMPEG4Audio, CodecMPEG1Audio, CodecLPCM, CodecPCMA, CodecPCMU} {
				for _, length := range []int{1, 127, 513, 5000} {
					a := &Audio{Codec: codec, ChunkStreamID: AudioChunkStreamID,
						AACType: AudioAACTypeAU, Rate: AudioRate44100, Depth: AudioDepth16, IsStereo: true,
						MessageStreamID: 0x1000000, DTS: time.Duration(0x1000000+i*20) * time.Millisecond,
						AU: bytes.Repeat([]byte{codec}, length)}
					raw, err := a.marshal()
					require.NoError(t, err)
					require.NoError(t, refWriter.Write(raw))
					require.NoError(t, w.Write(a))
					clear(a.AU)
				}
			}
			require.Equal(t, ref.Bytes(), wire.Bytes())
		})
	}
}

func TestFusionChunkHistory(t *testing.T) {
	var wire bytes.Buffer
	w := &rawmessage.Writer{BW: &wire}
	w.Initialize()
	body := []byte{1, 2}
	for _, tc := range []struct {
		ms          int64
		id          uint32
		typ, header byte
	}{
		{0, 1, 8, 0}, {0, 1, 8, 2}, {0, 1, 8, 3},
		{20, 1, 8, 2}, {40, 1, 8, 3}, {60, 1, 9, 1},
		{80, 2, 9, 0}, {2, 2, 9, 0}, {22, 2, 9, 2}, {42, 2, 9, 3},
	} {
		wire.Reset()
		err := w.Write(&rawmessage.Message{ChunkStreamID: 4, MessageStreamID: tc.id, Type: tc.typ,
			Body: body, Timestamp: time.Duration(tc.ms) * time.Millisecond})
		require.NoError(t, err)
		require.Equal(t, tc.header, wire.Bytes()[0]>>6)
	}
}

func BenchmarkFusionAVChunks(b *testing.B) {
	for _, tc := range []struct {
		name string
		msg  Message
	}{
		{"AAC", &Audio{Codec: CodecMPEG4Audio, ChunkStreamID: 4, AACType: AudioAACTypeAU,
			Rate: AudioRate44100, Depth: AudioDepth16, IsStereo: true, AU: make([]byte, 256)}},
		{"AVC", &Video{Codec: CodecH264, FrameType: VideoFrameTypeInterFrame, PacketType: VideoPacketTypeAU,
			ChunkStreamID: 6, MessageStreamID: 1, AU: make([]byte, 15000)}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			w := &Writer{BW: io.Discard}
			w.Initialize()
			w.rmw.SetChunkSize(65536)
			b.ReportAllocs()
			for b.Loop() {
				if err := w.Write(tc.msg); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
