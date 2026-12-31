package gb28181

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRTPTiming(t *testing.T) {
	var timing rtpTiming
	now := time.Now()
	timing.observe(65535, 1<<32-900, now)
	timing.observe(0, 900, now.Add(20*time.Millisecond))
	require.Equal(t, uint32(65536), timing.highest)
	require.Zero(t, timing.jitter.Load())
	timing.observe(65535, 900, now.Add(30*time.Millisecond))
	require.Equal(t, uint32(65536), timing.highest)
	require.Equal(t, int64(900), timing.jitter.Load())
}
