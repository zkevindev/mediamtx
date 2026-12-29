package udp

import "time"

const (
	reorderWindow = 64
	reorderDelay  = 80 * time.Millisecond
)

// Reorderer orders a single 16-bit packet sequence space across wraparound.
// The first gap sets a deadline that later arrivals cannot extend. Call
// Push with a nil packet at the deadline even if the sender has gone quiet.
type Reorderer[T any] struct {
	started  bool
	next     uint16
	queue    map[uint16]*T
	lastLate uint16
	lateRun  int
	Deadline time.Time
}

// ReorderCounts reports deltas for one call to Push.
type ReorderCounts struct {
	Missing, Reordered, Late uint64
}

// Push appends the packets ready for delivery to dst. In-order packets
// bypass the queue. An expired gap or full window drains all known packets.
func (b *Reorderer[T]) Push(dst []*T, seq uint16, pkt *T) ([]*T, ReorderCounts) {
	var counts ReorderCounts
	flush := pkt == nil
	if pkt != nil {
		if !b.started {
			b.next, b.started = seq, true
		}
		delta := int16(seq - b.next)
		if delta < 0 {
			// A restarted sender can reset its sequence without changing
			// its endpoint. Repeated copies of one packet never force a reset.
			if seq != b.lastLate+1 {
				b.lateRun = 0
			}
			b.lastLate = seq
			b.lateRun++
			if b.lateRun <= reorderWindow {
				counts.Late++
				return dst, counts
			}
			*b = Reorderer[T]{started: true, next: seq + 1}
			return append(dst, pkt), counts
		}
		b.lateRun = 0
		switch {
		case delta == 0:
			dst = append(dst, pkt)
			b.next++
		case b.queue[seq] != nil:
			counts.Late++
			return dst, counts
		default:
			if b.queue == nil {
				b.queue = make(map[uint16]*T)
			}
			b.queue[seq] = pkt
			if delta < reorderWindow {
				if b.Deadline.IsZero() {
					b.Deadline = time.Now().Add(reorderDelay)
				}
				return dst, counts
			}
			flush = true
		}
	}
	for len(b.queue) > 0 {
		if b.queue[b.next] == nil {
			if !flush {
				return dst, counts
			}
			skip := ^uint16(0)
			for n := range b.queue {
				skip = min(skip, n-b.next)
			}
			counts.Missing += uint64(skip)
			b.next += skip
		}
		if !flush {
			counts.Reordered++
		}
		dst = append(dst, b.queue[b.next])
		delete(b.queue, b.next)
		b.next++
	}
	b.Deadline = time.Time{}
	return dst, counts
}
