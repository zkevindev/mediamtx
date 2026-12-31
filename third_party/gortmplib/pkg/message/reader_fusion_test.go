package message

import (
	"bytes"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestFusionReaderOwnership(t *testing.T) {
	var wire bytes.Buffer
	w := &Writer{BW: &wire}
	w.Initialize()
	for i := range 4 {
		require.NoError(t, w.Write(&Audio{
			ChunkStreamID: AudioChunkStreamID, MessageStreamID: 1,
			Codec: CodecMPEG4Audio, AACType: AudioAACTypeAU,
			DTS: time.Duration(i) * time.Millisecond, AU: bytes.Repeat([]byte{byte(i)}, 700),
		}))
	}
	r := &Reader{BR: &wire}
	r.Initialize()
	var got [4]*Audio
	for i := range got {
		msg, err := r.Read()
		require.NoError(t, err)
		got[i] = msg.(*Audio)
		require.Nil(t, r.raw.Body)
	}
	for i, a := range got {
		require.Equal(t, time.Duration(i)*time.Millisecond, a.DTS)
		require.Equal(t, bytes.Repeat([]byte{byte(i)}, 700), a.AU)
	}
}
