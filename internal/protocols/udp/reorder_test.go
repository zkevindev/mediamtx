package udp

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestReorder(t *testing.T) {
	var b Reorderer[uint16]
	check := func(seq int, counts ReorderCounts, want ...uint16) {
		t.Helper()
		var p *uint16
		if seq >= 0 {
			p = new(uint16(seq))
		}
		packets, actual := b.Push(nil, uint16(seq), p)
		require.Equal(t, counts, actual)
		require.Len(t, packets, len(want))
		for i, packet := range packets {
			require.Equal(t, want[i], *packet)
		}
	}
	check(65534, ReorderCounts{}, 65534)
	require.True(t, b.Deadline.IsZero())
	check(0, ReorderCounts{})
	deadline := b.Deadline
	require.False(t, deadline.IsZero())
	check(0, ReorderCounts{Late: 1})
	check(2, ReorderCounts{})
	check(65535, ReorderCounts{Reordered: 1}, 65535, 0)
	require.Equal(t, deadline, b.Deadline)
	check(4, ReorderCounts{})
	check(-1, ReorderCounts{Missing: 2}, 2, 4)
	require.True(t, b.Deadline.IsZero())
	check(1, ReorderCounts{Late: 1})
	check(7, ReorderCounts{})
	check(5+reorderWindow, ReorderCounts{Missing: reorderWindow - 1}, 7, 5+reorderWindow)
	require.Empty(t, b.queue)
	require.True(t, b.Deadline.IsZero())
}

func TestReorderRestart(t *testing.T) {
	var b Reorderer[uint16]
	b.Push(nil, 5000, new(uint16(5000)))
	b.Push(nil, 5002, new(uint16(5002)))
	for range 100 {
		ready, counts := b.Push(nil, 4999, new(uint16(4999)))
		require.Empty(t, ready)
		require.Equal(t, uint64(1), counts.Late)
	}
	for i := range uint16(reorderWindow) {
		ready, _ := b.Push(nil, i, new(i))
		require.Empty(t, ready)
	}
	p := new(uint16(reorderWindow))
	ready, counts := b.Push(nil, *p, p)
	require.Equal(t, []*uint16{p}, ready)
	require.Zero(t, counts)
	require.Empty(t, b.queue)
	require.True(t, b.Deadline.IsZero())
}
