package udp

import "testing"

// One operation feeds 64 datagrams into a single route. Prepare the arrival
// order and output storage outside the timer. Check every delivery, including
// wraparound, so dropping packets cannot make a benchmark faster.
func BenchmarkReorder(b *testing.B) {
	const batch = 64
	oneSwap := func(i uint16) uint16 {
		if i == 30 || i == 31 {
			return i ^ 1
		}
		return i
	}
	for _, tc := range []struct {
		name   string
		offset func(uint16) uint16
		want   ReorderCounts
		cold   bool
	}{
		{"InOrder", func(i uint16) uint16 { return i }, ReorderCounts{}, false},
		{"OneSwap", oneSwap, ReorderCounts{Reordered: 1}, false},
		{"SwapPairs", func(i uint16) uint16 { return i ^ 1 }, ReorderCounts{Reordered: 32}, false},
		{"Burst16", func(i uint16) uint16 { return i ^ 15 }, ReorderCounts{Reordered: 60}, false},
		{"SparseGaps", func(i uint16) uint16 { return (i%32)*2 + 1 - i/32 }, ReorderCounts{Reordered: 32}, false},
		{"Loss", func(i uint16) uint16 { return i + 1 }, ReorderCounts{Missing: 1}, false},
		{"ColdOneSwap", oneSwap, ReorderCounts{Reordered: 1}, true},
		{"ColdBurst16", func(i uint16) uint16 { return i ^ 15 }, ReorderCounts{Reordered: 60}, true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			var order [batch]uint16
			for i := range order {
				order[i] = tc.offset(uint16(i))
			}
			var r Reorderer[uint16]
			var base uint16
			var buf [batch]*uint16
			r.Push(buf[:0], base-1, &base)
			b.ReportAllocs()
			for b.Loop() {
				if tc.cold {
					r = Reorderer[uint16]{}
					r.Push(buf[:0], base-1, &base)
				}
				var total ReorderCounts
				ready := buf[:0]
				for i, offset := range order {
					var counts ReorderCounts
					ready, counts = r.Push(ready, base+offset, &order[i])
					total.Missing += counts.Missing
					total.Late += counts.Late
					total.Reordered += counts.Reordered
				}
				if len(ready) != batch || total != tc.want || !r.Deadline.IsZero() {
					b.Fatalf("delivered %d packets, counters %+v, deadline %v", len(ready), total, r.Deadline)
				}
				for i, p := range ready {
					if *p != uint16(i)+uint16(tc.want.Missing) {
						b.Fatalf("unexpected offset %d at position %d", *p, i)
					}
				}
				base += batch + uint16(tc.want.Missing)
			}
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/batch, "ns/packet")
		})
	}
}
