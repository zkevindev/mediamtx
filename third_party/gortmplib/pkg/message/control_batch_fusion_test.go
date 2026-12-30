package message

import (
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/bluenviron/gortmplib/pkg/rawmessage"
)

func controlWriter(dst io.Writer) *ReadWriter {
	rw := &ReadWriter{w: &Writer{BW: dst}}
	rw.w.Initialize()
	return rw
}

func TestFusionControlBatch(t *testing.T) {
	var single, batch fusionSink
	ref, rw := controlWriter(&single), controlWriter(&batch)
	connect := []Message{
		&SetWindowAckSize{Value: 2500000},
		&SetPeerBandwidth{Value: 2500000, Type: 2},
		&SetChunkSize{Value: 65536},
		&CommandAMF0{ChunkStreamID: 3, Name: "_result", CommandID: 1,
			Arguments: []any{nil, strings.Repeat("x", 400)}},
	}
	play := []Message{&UserControlStreamIsRecorded{StreamID: 1}, &UserControlStreamBegin{StreamID: 1}}
	for _, status := range []string{"Reset", "Start", "Data.Start", "PublishNotify"} {
		play = append(play, &CommandAMF0{ChunkStreamID: 5, MessageStreamID: 0x1000000,
			Name: "onStatus", Arguments: []any{nil, status}})
	}
	for i, group := range [][]Message{connect, play} {
		for _, msg := range group {
			require.NoError(t, ref.Write(msg))
		}
		require.NoError(t, rw.WriteControlBatch(group...))
		require.Equal(t, i+1, batch.writes)
		require.Equal(t, single.Bytes(), batch.Bytes())
	}
	require.Equal(t, 10, single.writes)
	// A later ordinary write still flushes immediately and inherits the chunk state.
	require.NoError(t, ref.Write(connect[3]))
	require.NoError(t, rw.Write(connect[3]))
	require.Equal(t, 3, batch.writes)
	require.Equal(t, single.Bytes(), batch.Bytes())
}

type brokenControl struct{ Message }

func (*brokenControl) marshal() (*rawmessage.Message, error) {
	return nil, io.ErrUnexpectedEOF
}

type shortControlSink struct{}

func (shortControlSink) Write(p []byte) (int, error) { return len(p) - 1, nil }

func TestFusionControlBatchFailures(t *testing.T) {
	var single, batch fusionSink
	rw := controlWriter(&batch)
	size := &SetChunkSize{Value: 7}
	require.ErrorIs(t, rw.WriteControlBatch(size, &brokenControl{}), io.ErrUnexpectedEOF)
	require.Zero(t, batch.writes)
	msg := &CommandAMF0{ChunkStreamID: 3, Name: "_result", Arguments: []any{nil, "test"}}
	require.NoError(t, rw.Write(msg))
	require.NoError(t, controlWriter(&single).Write(msg))
	require.Equal(t, single.Bytes(), batch.Bytes())
	require.ErrorIs(t, controlWriter(shortControlSink{}).WriteControlBatch(size, msg), io.ErrShortWrite)
	batch.err = io.ErrClosedPipe
	require.ErrorIs(t, rw.WriteControlBatch(size, msg), io.ErrClosedPipe)
}
