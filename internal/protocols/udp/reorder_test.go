package udp

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestReorder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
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
		time.Sleep(reorderDelay)
		check(-1, ReorderCounts{Missing: 2}, 2, 4)
		require.True(t, b.Deadline.IsZero())
		check(1, ReorderCounts{Late: 1})
		check(7, ReorderCounts{})
		check(5+reorderWindow, ReorderCounts{Missing: 2}, 7)
		require.Len(t, b.queue, 1)
		time.Sleep(reorderDelay)
		check(-1, ReorderCounts{Missing: reorderWindow - 3}, 5+reorderWindow)
		require.Empty(t, b.queue)
		require.True(t, b.Deadline.IsZero())
	})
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

func TestReorderSeparateGaps(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b Reorderer[uint16]
		b.Push(nil, 10, new(uint16(10)))
		p12, p14 := new(uint16(12)), new(uint16(14))
		b.Push(nil, 12, p12)
		time.Sleep(reorderDelay - time.Millisecond)
		b.Push(nil, 14, p14)
		time.Sleep(time.Millisecond)
		ready, counts := b.Push(nil, 0, nil)
		require.Equal(t, []*uint16{p12}, ready)
		require.Equal(t, ReorderCounts{Missing: 1}, counts)
		require.Equal(t, reorderDelay-time.Millisecond, time.Until(b.Deadline))
		p13 := new(uint16(13))
		ready, counts = b.Push(nil, 13, p13)
		require.Equal(t, []*uint16{p13, p14}, ready)
		require.Equal(t, ReorderCounts{Reordered: 1}, counts)
		require.True(t, b.Deadline.IsZero())
	})
}

func TestReorderFirstFragment(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := func(p *uint16) bool { return *p == 65535 }
		b := Reorderer[uint16]{IsStart: start}
		first, middle, last := new(uint16(65535)), new(uint16(0)), new(uint16(1))
		ready, counts := b.Push(nil, *first, first)
		require.Equal(t, []*uint16{first}, ready)
		require.Zero(t, counts)
		require.True(t, b.Deadline.IsZero())

		b = Reorderer[uint16]{IsStart: start}
		b.Push(nil, *last, last)
		b.Push(nil, *middle, middle)
		ready, counts = b.Push(nil, *first, first)
		require.Equal(t, []*uint16{first, middle, last}, ready)
		require.Equal(t, ReorderCounts{Reordered: 2}, counts)
		require.True(t, b.Deadline.IsZero())

		// An opaque stream joined mid-frame must not stall indefinitely.
		b = Reorderer[uint16]{IsStart: start}
		ready, _ = b.Push(nil, *last, last)
		require.Empty(t, ready)
		time.Sleep(reorderDelay)
		ready, counts = b.Push(nil, 0, nil)
		require.Equal(t, []*uint16{last}, ready)
		require.Zero(t, counts)
		require.True(t, b.Deadline.IsZero())
		_, counts = b.Push(nil, *first, first)
		require.Equal(t, ReorderCounts{Late: 1}, counts)

		b = Reorderer[uint16]{IsStart: start}
		for i := range uint16(reorderWindow) {
			ready, _ = b.Push(nil, i, new(i))
			require.Empty(t, ready)
		}
		ready, counts = b.Push(nil, reorderWindow, new(uint16(reorderWindow)))
		require.Len(t, ready, reorderWindow+1)
		require.Zero(t, counts)
		require.True(t, b.Deadline.IsZero())
	})
}

func TestReorderOldestBehindTwoGaps(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b Reorderer[uint16]
		b.Push(nil, 10, new(uint16(10)))
		p12, p14 := new(uint16(12)), new(uint16(14))
		b.Push(nil, 14, p14)
		time.Sleep(reorderDelay - time.Millisecond)
		b.Push(nil, 12, p12)
		time.Sleep(time.Millisecond)
		ready, counts := b.Push(nil, 0, nil)
		require.Equal(t, []*uint16{p12, p14}, ready)
		require.Equal(t, ReorderCounts{Missing: 2}, counts)
		require.True(t, b.Deadline.IsZero())
	})
}
