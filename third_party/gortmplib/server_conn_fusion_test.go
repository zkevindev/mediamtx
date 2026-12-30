package gortmplib

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/bluenviron/gortmplib/pkg/bytecounter"
	"github.com/bluenviron/gortmplib/pkg/message"
)

type fusionPlayConn struct {
	input, output bytes.Buffer
	writes        int
}

func (c *fusionPlayConn) Read(p []byte) (int, error) { return c.input.Read(p) }

func (c *fusionPlayConn) Write(p []byte) (int, error) {
	c.writes++
	return c.output.Write(p)
}

func TestServerConnFusionPlayWrites(t *testing.T) {
	var wire fusionPlayConn
	client := &message.Writer{BW: &wire.input}
	client.Initialize()
	require.NoError(t, client.Write(&message.CommandAMF0{
		ChunkStreamID: 3, Name: "createStream", CommandID: 2, Arguments: []any{nil},
	}))
	require.NoError(t, client.Write(&message.CommandAMF0{
		ChunkStreamID: 5, MessageStreamID: 0x1000000, Name: "play", Arguments: []any{nil, "cam"},
	}))

	bc := bytecounter.NewReadWriter(&wire)
	c := &ServerConn{
		bc: bc, mrw: message.NewReadWriter(bc, bc, false),
		tcURL: "rtmp://127.0.0.1/live", connectChunkStreamID: 3, connectCommandID: 1,
	}
	require.NoError(t, c.AcceptConn())
	require.Equal(t, "/live/cam", c.URL.Path)
	require.Equal(t, 2, wire.writes) // connect and createStream
	require.NoError(t, c.AcceptAction())
	require.Equal(t, 3, wire.writes)
	require.EqualValues(t, wire.output.Len(), c.BytesSent())
}
