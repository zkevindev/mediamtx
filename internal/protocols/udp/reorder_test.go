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
		require.False(t, b.Deadline.IsZero())
		time.Sleep(reorderDelay)
		check(-1, ReorderCounts{Missing: reorderWindow - 3}, 5+reorderWindow)
		for _, slot := range b.queue {
			require.Nil(t, slot.packet)
		}
		require.True(t, b.Deadline.IsZero())
	})
}

func TestReorderExpiredArrival(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b Reorderer[uint16]
		n := uint16(65530)
		b.Push(nil, n, new(n))
		for range 100 {
			// The socket and gap timer are both readable. The result must
			// be independent of which one the runtime selects first.
			n += 2
			p := new(n)
			b.Push(nil, n, p)
			time.Sleep(reorderDelay)
			ready, counts := b.Push(nil, n-1, new(n-1))
			require.Equal(t, []*uint16{p}, ready)
			require.Equal(t, ReorderCounts{Missing: 1, Late: 1}, counts)
			require.True(t, b.Deadline.IsZero())
		}
		// Expire one hole while the following gap is still recoverable.
		b.Push(nil, n+2, new(n+2))
		time.Sleep(reorderDelay / 2)
		b.Push(nil, n+4, new(n+4))
		time.Sleep(reorderDelay / 2)
		ready, counts := b.Push(nil, n+3, new(n+3))
		require.Equal(t, []*uint16{new(n + 2), new(n + 3), new(n + 4)}, ready)
		require.Equal(t, ReorderCounts{Missing: 1, Reordered: 1}, counts)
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
	require.Nil(t, b.queue)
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

func TestReorderPrependFullWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, distance := range []uint16{1, 3} {
			b := Reorderer[uint16]{IsStart: func(*uint16) bool { return false }}
			first := new(uint16(65534))
			last := new(*first + reorderWindow - 1)
			earlier := new(*first - distance)
			b.Push(nil, *first, first)
			time.Sleep(time.Millisecond)
			b.Push(nil, *last, last)

			// An earlier continuation must not overwrite the tail, even
			// when its sequence maps to exactly the same slot.
			ready, counts := b.Push(nil, *earlier, earlier)
			require.Equal(t, []*uint16{earlier, first}, ready)
			require.Equal(t, ReorderCounts{Missing: uint64(distance - 1)}, counts)
			require.Equal(t, reorderDelay, time.Until(b.Deadline))
			time.Sleep(reorderDelay)
			ready, counts = b.Push(nil, 0, nil)
			require.Equal(t, []*uint16{last}, ready)
			require.Equal(t, ReorderCounts{Missing: reorderWindow - 2}, counts)
			require.True(t, b.Deadline.IsZero())
		}
	})
}

func TestReorderLargeJump(t *testing.T) {
	var b Reorderer[uint16]
	b.Push(nil, 100, new(uint16(100)))
	require.Nil(t, b.queue)
	p102, p105, jump := new(uint16(102)), new(uint16(105)), new(uint16(30100))
	b.Push(nil, *p105, p105)
	b.Push(nil, *p102, p102)
	ready, counts := b.Push(nil, *jump, jump)
	require.Equal(t, []*uint16{p102, p105, jump}, ready)
	require.Equal(t, ReorderCounts{Missing: 29997}, counts)
	require.True(t, b.Deadline.IsZero())
}

func TestReorderAdjacentSwap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b Reorderer[uint16]
		b.Push(nil, 65534, new(uint16(65534)))
		first, second := new(uint16(65535)), new(uint16(0))
		b.Push(nil, *second, second)
		ready, counts := b.Push(nil, *first, first)
		require.Equal(t, []*uint16{first, second}, ready)
		require.Equal(t, ReorderCounts{Reordered: 1}, counts)
		require.True(t, b.Deadline.IsZero())
		require.Nil(t, b.swapped)
		require.Nil(t, b.queue)

		// Transition to a wider gap just before the first gap expires.
		p2, p4 := new(uint16(2)), new(uint16(4))
		b.Push(nil, *p2, p2)
		time.Sleep(reorderDelay - time.Millisecond)
		b.Push(nil, *p4, p4)
		time.Sleep(time.Millisecond)
		ready, counts = b.Push(nil, 0, nil)
		require.Equal(t, []*uint16{p2}, ready)
		require.Equal(t, ReorderCounts{Missing: 1}, counts)
		require.Equal(t, reorderDelay-time.Millisecond, time.Until(b.Deadline))
	})
}

func TestReorderCanBorrow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := Reorderer[uint16]{IsStart: func(p *uint16) bool { return *p == 65534 }}
		var scratch uint16
		for _, tc := range []struct {
			seq    uint16
			borrow bool
			want   []uint16
		}{
			{65535, false, nil},
			{65534, false, []uint16{65534, 65535}},
			{0, true, []uint16{0}},
			{2, false, nil},
			{1, false, []uint16{1, 2}},
			{3, true, []uint16{3}},
			{3, false, nil},
		} {
			scratch = tc.seq
			require.Equal(t, tc.borrow, r.CanBorrow(tc.seq))
			pkt := &scratch
			if !tc.borrow {
				pkt = new(scratch)
			}
			ready, _ := r.Push(nil, tc.seq, pkt)
			require.Len(t, ready, len(tc.want))
			for i, p := range ready {
				require.Equal(t, tc.want[i], *p)
			}
		}
	})
}

func TestReorderCustomDelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := Reorderer[int]{MaxDelay: 200 * time.Millisecond}
		b.Push(nil, 1, new(1))
		b.Push(nil, 3, new(3))
		time.Sleep(120 * time.Millisecond)
		packets, counts := b.Push(nil, 2, new(2))
		require.Equal(t, ReorderCounts{Reordered: 1}, counts)
		require.Equal(t, []*int{new(2), new(3)}, packets)
		b.Push(nil, 5, new(5))
		time.Sleep(200 * time.Millisecond)
		packets, counts = b.Push(nil, 0, nil)
		require.Equal(t, ReorderCounts{Missing: 1}, counts)
		require.Equal(t, []*int{new(5)}, packets)
	})
}
