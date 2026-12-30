package tcp

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSequence(t *testing.T) {
	var tracker Sequence[uint32]
	check := func(seq uint16, timestamp uint32, wantLost uint16, wantDuplicate bool) {
		t.Helper()
		lost, duplicate := tracker.Observe(seq, timestamp)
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

func TestSequenceRestart(t *testing.T) {
	var s Sequence[uint32]
	for _, tc := range []struct {
		seq  uint16
		lost uint16
		copy bool
	}{
		{5000, 0, false},
		{0, 0, false},
		{0, 0, true},
		{1, 0, false},
		{0, 0, true},
		{3, 1, false},
		{4, 0, false},
	} {
		lost, duplicate := s.Observe(tc.seq, 100)
		require.Equal(t, tc.lost, lost)
		require.Equal(t, tc.copy, duplicate)
	}
}

// One operation observes one framed packet. The duplicate case repeats
// the first of every three packets after the third one.
func BenchmarkSequence(b *testing.B) {
	for _, tc := range []struct {
		name    string
		offsets [4]uint16
		step    uint16
	}{
		{"InOrder", [4]uint16{0, 1, 2, 3}, 4},
		{"DelayedCopy", [4]uint16{0, 1, 2, 0}, 3},
	} {
		b.Run(tc.name, func(b *testing.B) {
			var tracker Sequence[uint32]
			var base, i uint16
			b.ReportAllocs()
			for b.Loop() {
				seq := base + tc.offsets[i]
				lost, duplicate := tracker.Observe(seq, uint32(base))
				if lost != 0 || duplicate != (i == 3 && tc.step == 3) {
					b.Fatal("unexpected loss or duplicate")
				}
				i = (i + 1) & 3
				if i == 0 {
					base += tc.step
				}
			}
		})
	}
}
