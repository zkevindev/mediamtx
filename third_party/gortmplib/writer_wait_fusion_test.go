package gortmplib

import (
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/bluenviron/gortmplib/pkg/message"
)

type waitTestConn struct {
	Conn
	reads atomic.Int32
}

func (c *waitTestConn) Read() (message.Message, error) {
	c.reads.Add(1)
	return nil, io.EOF
}

func (*waitTestConn) Write(message.Message) error { return nil }

func TestWriterReadOnWait(t *testing.T) {
	for _, mode := range []string{"background", "onWait"} {
		t.Run(mode, func(t *testing.T) {
			c := &waitTestConn{}
			w := &Writer{Conn: c}
			if mode == "onWait" {
				w.SetReadOnWait()
			}
			require.NoError(t, w.Initialize())
			if mode == "background" {
				select {
				case <-w.Done():
				case <-time.After(2 * time.Second):
					t.Fatal("background read did not finish")
				}
			} else {
				require.Zero(t, c.reads.Load())
			}
			results := make(chan error, 8)
			for range cap(results) {
				go func() { results <- w.Wait() }()
			}
			for range cap(results) {
				select {
				case err := <-results:
					require.ErrorIs(t, err, io.EOF)
				case <-time.After(2 * time.Second):
					t.Fatal("Wait did not return")
				}
			}
			require.ErrorIs(t, w.Wait(), io.EOF)
			require.Equal(t, int32(1), c.reads.Load())
			select {
			case <-w.Done():
			default:
				t.Fatal("completion signal missing")
			}
		})
	}
}
