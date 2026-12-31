package rawmessage

import (
	"bytes"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestFusionWriterChunkStreams(t *testing.T) {
	var wire bytes.Buffer
	w := &Writer{BW: &wire}
	w.Initialize()
	w.SetAutoFlush(false)
	var expected []Message
	for i, id := range []byte{2, 4, 6, 7, 8, 63, 4, 8, 6, 63, 7, 8, 2} {
		if i < 5 {
			require.Nil(t, w.extraStreams)
		}
		msg := Message{
			ChunkStreamID: id, MessageStreamID: 1, Type: 9,
			Timestamp: time.Duration(i*40+1) * time.Millisecond,
			Body:      []byte{id, byte(i)},
		}
		expected = append(expected, msg)
		if i%2 == 0 {
			payload := msg.Body[1:]
			msg.Body = msg.Body[:1]
			require.NoError(t, w.WriteWithPayload(&msg, payload))
		} else {
			require.NoError(t, w.Write(&msg))
		}
	}
	require.NoError(t, w.Flush())
	require.Len(t, w.extraStreams, 2)
	r := &Reader{BR: &wire}
	r.Initialize()
	for _, want := range expected {
		got, err := r.Read()
		require.NoError(t, err)
		require.Equal(t, want, *got)
	}
	w.Initialize()
	require.Nil(t, w.extraStreams)
	require.Empty(t, w.chunkStreams)
}
