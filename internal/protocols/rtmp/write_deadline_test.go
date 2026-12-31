package rtmp

import (
	"net"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

type deadlineRecorder struct {
	net.Conn
	deadlines []time.Time
}

func (c *deadlineRecorder) SetWriteDeadline(t time.Time) error {
	c.deadlines = append(c.deadlines, t)
	return nil
}

func TestWriteDeadlineSetter(t *testing.T) {
	for _, tc := range []struct {
		timeout, interval time.Duration
	}{
		{100 * time.Millisecond, 50 * time.Millisecond},
		{10 * time.Second, 500 * time.Millisecond},
	} {
		t.Run(tc.timeout.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := &deadlineRecorder{}
				set := writeDeadlineSetter(c, tc.timeout)
				start := time.Now()
				set()
				time.Sleep(tc.interval - time.Nanosecond)
				set()
				require.Equal(t, []time.Time{start.Add(tc.timeout)}, c.deadlines)
				time.Sleep(time.Nanosecond)
				set()
				require.Len(t, c.deadlines, 2)
				require.Equal(t, time.Now().Add(tc.timeout), c.deadlines[1])
				time.Sleep(tc.timeout)
				set()
				require.Len(t, c.deadlines, 3)
				require.Equal(t, time.Now().Add(tc.timeout), c.deadlines[2])
			})
		})
	}
	writeDeadlineSetter(nil, 0)()
}
