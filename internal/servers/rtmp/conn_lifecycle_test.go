package rtmp

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/conf"
)

type countedSocket struct {
	net.Conn
	closes atomic.Int32
}

func (c *countedSocket) Close() error {
	c.closes.Add(1)
	return c.Conn.Close()
}

func TestConnInterruptHandshake(t *testing.T) {
	for _, reason := range []string{"kick", "shutdown", "expiry"} {
		t.Run(reason, func(t *testing.T) {
			parent, stop := context.WithCancel(context.Background())
			defer stop()
			server, client := net.Pipe()
			defer client.Close()
			socket := &countedSocket{Conn: server}
			c := &conn{
				nconn:        socket,
				readTimeout:  conf.Duration(30 * time.Second),
				writeTimeout: conf.Duration(30 * time.Second),
			}
			c.ctx, c.ctxCancel = context.WithCancelCause(parent)
			defer c.Close()
			done := make(chan error, 1)
			go func() { done <- c.runInner() }()

			// The version byte is consumed but the handshake is incomplete.
			require.NoError(t, client.SetWriteDeadline(time.Now().Add(2*time.Second)))
			_, err := client.Write([]byte{3})
			require.NoError(t, err)
			want := "terminated"
			switch reason {
			case "kick":
				c.Close()
			case "shutdown":
				stop()
			case "expiry":
				timer := c.expireAt(time.Now())
				defer timer.Stop()
				want = "connection expired"
			}
			select {
			case err = <-done:
				require.EqualError(t, err, want)
			case <-time.After(2 * time.Second):
				t.Fatal("handshake did not terminate")
			}
			require.Equal(t, int32(1), socket.closes.Load())
		})
	}
}
