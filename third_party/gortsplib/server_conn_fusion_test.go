package gortsplib

import (
	"bufio"
	"context"
	"io"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/conn"
	"github.com/bluenviron/gortsplib/v5/pkg/liberrors"
)

type fusionControlConn struct {
	net.Conn
	reading chan struct{}
}

func (c *fusionControlConn) RemoteAddr() net.Addr { return &net.TCPAddr{} }

func (c *fusionControlConn) Read(buf []byte) (int, error) {
	select {
	case c.reading <- struct{}{}:
	default:
	}
	return c.Conn.Read(buf)
}

type fusionControlHandler struct {
	sequences []string
	closeErr  error
}

func (h *fusionControlHandler) OnResponse(sc *ServerConn, res *base.Response) {
	h.sequences = append(h.sequences, res.Header["CSeq"][0])
	if len(h.sequences) == 2 {
		sc.Close()
	}
}

func (h *fusionControlHandler) OnConnClose(ctx *ServerHandlerOnConnCloseCtx) {
	h.closeErr = ctx.Error
}

func TestFusionControlShutdown(t *testing.T) {
	for _, mode := range []string{"partial request", "server shutdown", "close during response"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			h := &fusionControlHandler{}
			s := &Server{
				ctx: ctx, Handler: h, IdleTimeout: time.Hour, WriteTimeout: 3 * time.Second,
				chCloseConn: make(chan *ServerConn, 1),
			}
			client, server := net.Pipe()
			defer client.Close()
			require.NoError(t, client.SetDeadline(time.Now().Add(3*time.Second)))
			c := &fusionControlConn{Conn: server, reading: make(chan struct{}, 1)}
			sc := &ServerConn{s: s, nconn: c}
			sc.initialize()
			select {
			case <-c.reading:
			case <-time.After(3 * time.Second):
				t.Fatal("reader did not start")
			}

			switch mode {
			case "server shutdown":
				cancel()
			case "partial request":
				_, err := io.WriteString(client, "OPT")
				require.NoError(t, err)
				sc.Close()
				sc.Close()
			case "close during response":
				// The second response must finish even if its callback closes the
				// connection. The already buffered third request must not run.
				const options = "OPTIONS rtsp://localhost/live RTSP/1.0\r\nCSeq: "
				_, err := io.WriteString(client, options+"1\r\n\r\n"+options+"2\r\n\r\n"+options+"3\r\n\r\n")
				require.NoError(t, err)
				reader := conn.NewConn(bufio.NewReader(client), client)
				for _, seq := range []string{"1", "2"} {
					msg, err := reader.Read()
					require.NoError(t, err)
					res := msg.(*base.Response)
					require.Equal(t, base.StatusOK, res.StatusCode)
					require.Equal(t, base.HeaderValue{seq}, res.Header["CSeq"])
				}
			}

			select {
			case <-sc.done:
			case <-time.After(3 * time.Second):
				t.Fatal("cancellation did not interrupt the read")
			}
			require.ErrorAs(t, h.closeErr, &liberrors.ErrServerTerminated{})
			if mode == "close during response" {
				require.Equal(t, []string{"1", "2"}, h.sequences)
			} else {
				require.Empty(t, h.sequences)
			}
			_, err := client.Read(make([]byte, 1))
			require.ErrorIs(t, err, io.EOF)
		})
	}
}
