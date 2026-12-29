package gb28181

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTCPSequence(t *testing.T) {
	var tracker tcpSequence
	check := func(seq uint16, timestamp uint32, wantLost uint16, wantDuplicate bool) {
		t.Helper()
		lost, duplicate := tracker.observe(seq, timestamp)
		require.Equal(t, wantLost, lost)
		require.Equal(t, wantDuplicate, duplicate)
	}
	check(65535, 0, 0, false)
	check(0, 0, 0, false)
	check(65535, 0, 0, true)
	check(0, 1, 0, false)
	check(2, 2, 1, false)
	check(1, 1, 0, false)
	check(1, 1, 0, true)
	check(3, 3, 0, false)
	check(65, 5, 61, false)
	check(1, 1, 0, false)
	check(65, 5, 0, true)
	check(66, 6, 0, false)
	check(130, 6, 63, false)
	check(130, 6, 0, true)
}
