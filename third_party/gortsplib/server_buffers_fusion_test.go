package gortsplib

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/bluenviron/gortsplib/v5/internal/bytecounter"
	"github.com/bluenviron/gortsplib/v5/pkg/conn"
)

type fusionReadConn struct {
	net.Conn
	input strings.Reader
	reads int
}

func (c *fusionReadConn) SetReadDeadline(time.Time) error { return nil }

func (c *fusionReadConn) Read(p []byte) (int, error) {
	c.reads++
	return c.input.Read(p)
}

func BenchmarkFusionFirstRequest(b *testing.B) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // stop after parsing the request, before dispatch
	var client fusionReadConn
	sc := &ServerConn{s: &Server{}, ctx: ctx, nconn: &client, bc: bytecounter.New(&client, nil, nil)}
	cr := &serverConnReader{sc: sc}
	b.ReportAllocs()
	for b.Loop() {
		client.input.Reset("OPTIONS rtsp://localhost/live RTSP/1.0\r\nCSeq: 1\r\nUser-Agent: client\r\n\r\n")
		if err := cr.runInner(); err == nil || err.Error() != "terminated" {
			b.Fatal("request not parsed", err)
		}
	}
	b.ReportMetric(float64(client.reads)/float64(b.N), "reads/request")
}

func TestFusionSingleFrameStorage(t *testing.T) {
	out := &fusionSink{}
	ss := &ServerSession{
		s:       &Server{MaxPacketSize: 1450},
		tcpConn: &ServerConn{nconn: out, conn: conn.NewConn(bufio.NewReader(&bytes.Buffer{}), out)},
	}
	payload := bytes.Repeat([]byte{1}, 1450)
	require.NoError(t, ss.writeInterleavedFrame(4, payload))
	require.ErrorIs(t, ss.writeInterleavedFrame(5, make([]byte, 1451)), io.ErrShortBuffer)
	require.NoError(t, ss.writeInterleavedFrame(5, []byte{0x80, 0xc8}))
	require.Equal(t, 2, out.writes)
	require.Equal(t, append(append([]byte{'$', 4, 5, 170}, payload...), '$', 5, 0, 2, 0x80, 0xc8), out.data.Bytes())
}
