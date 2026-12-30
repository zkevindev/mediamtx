package conn

import (
	"bufio"
	"bytes"
	"io"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/bluenviron/gortsplib/v5/pkg/base"
)

func TestFusionPipelinedRecord(t *testing.T) {
	var wire bytes.Buffer
	wire.WriteString("RECORD rtsp://localhost/live RTSP/1.0\r\nCSeq: 1\r\n\r\n")
	payload := bytes.Repeat([]byte{0x30}, 8192)
	encoded, err := (base.InterleavedFrame{Channel: 4, Payload: payload}).Marshal()
	require.NoError(t, err)
	wire.Write(encoded)
	wire.WriteString("TEARDOWN rtsp://localhost/live RTSP/1.0\r\nCSeq: 2\r\n\r\n")

	br := bufio.NewReaderSize(&wire, 2048)
	prefix, err := br.Peek(4)
	require.NoError(t, err)
	require.Equal(t, "RECO", string(prefix))
	c := NewConn(br, io.Discard)
	req, err := c.ReadRequest()
	require.NoError(t, err)
	require.Equal(t, base.Record, req.Method)
	require.Positive(t, br.Buffered())
	c.PrepareForRecord()
	first := c.br
	c.PrepareForRecord()
	require.Same(t, first, c.br)
	frame, err := c.ReadInterleavedFrame()
	require.NoError(t, err)
	require.Equal(t, 4, frame.Channel)
	require.Equal(t, payload, frame.Payload)
	req, err = c.ReadRequest()
	require.NoError(t, err)
	require.Equal(t, base.Teardown, req.Method)
}
