package stream

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestReaderWorkerError(t *testing.T) {
	for _, mode := range []string{"replay", "live", "flush", "remove"} {
		t.Run(mode, func(t *testing.T) {
			want := errors.New("delivery failed")
			fail := func() error { return want }
			report := make(chan error, 1)
			r := &Reader{
				queueSize:     8,
				OnWorkerError: func(err error) { report <- err },
			}
			var replay func() error
			switch mode {
			case "replay":
				replay = fail
			case "flush":
				r.Flush = fail
			}
			r.start(replay)
			switch mode {
			case "remove":
				r.stop()
				require.Empty(t, report)
				return
			case "live":
				require.True(t, r.buffer.Push(fail))
			case "flush":
				require.True(t, r.buffer.Push(func() error { return nil }))
			}
			defer r.stop()
			// A transport blocked on control input cannot read Error yet.
			select {
			case err := <-report:
				require.ErrorIs(t, err, want)
			case <-time.After(2 * time.Second):
				t.Fatal("worker did not interrupt the transport")
			}
			require.ErrorIs(t, <-r.Error(), want)
		})
	}
}
