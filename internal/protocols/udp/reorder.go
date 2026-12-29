package udp

import "time"

const (
	reorderWindow = 64
	reorderDelay  = 80 * time.Millisecond
)

type pendingPacket[T any] struct {
	packet   *T
	deadline time.Time
}

// Reorderer orders a single 16-bit packet sequence space across wraparound.
// Call Push with a nil packet at Deadline even if the sender has gone quiet.
type Reorderer[T any] struct {
	// IsStart optionally identifies a plausible first fragment. A continuation
	// can wait for its predecessor only until the normal time or sequence limit.
	IsStart  func(*T) bool
	Deadline time.Time

	started  bool
	next     uint16
	queue    map[uint16]pendingPacket[T]
	lastLate uint16
	lateRun  int
}

// ReorderCounts reports deltas for one call to Push.
type ReorderCounts struct {
	Missing, Reordered, Late uint64
}

// Push appends the packets ready for delivery to dst. In-order packets
// bypass the queue. A gap expires with the oldest packet behind it.
func (b *Reorderer[T]) Push(dst []*T, seq uint16, pkt *T) ([]*T, ReorderCounts) {
	var counts ReorderCounts
	if pkt != nil {
		if !b.started && (len(b.queue) == 0 || (int16(seq-b.next) < 0 && b.next-seq < reorderWindow)) {
			b.next = seq
			b.started = b.IsStart == nil || b.IsStart(pkt)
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
			*b = Reorderer[T]{IsStart: b.IsStart}
			return b.Push(dst, seq, pkt)
		}
		b.lateRun = 0
		switch {
		case delta == 0 && b.started:
			dst = append(dst, pkt)
			b.next++
			if len(b.queue) == 0 {
				return dst, counts
			}
		case b.queue[seq].packet != nil:
			counts.Late++
			return dst, counts
		default:
			if b.queue == nil {
				b.queue = make(map[uint16]pendingPacket[T])
			}
			now := time.Now()
			b.queue[seq] = pendingPacket[T]{pkt, now.Add(reorderDelay)}
			if b.Deadline.IsZero() {
				b.Deadline = now.Add(reorderDelay)
			}
			if b.started && delta < reorderWindow && now.Before(b.Deadline) {
				return dst, counts
			}
		}
	}
	return b.drain(dst)
}

func (b *Reorderer[T]) drain(dst []*T) ([]*T, ReorderCounts) {
	var counts ReorderCounts
	now := time.Now()
	recovered := b.started
	for len(b.queue) > 0 {
		if p := b.queue[b.next].packet; b.started && p != nil {
			if recovered {
				counts.Reordered++
			}
			dst = append(dst, p)
			delete(b.queue, b.next)
			b.next++
			continue
		}

		// The nearest packet need not be the oldest. Only cross gaps
		// blocking an expired packet or preventing the window from sliding.
		b.Deadline = time.Time{}
		var furthest uint16
		skip := ^uint16(0)
		for n, p := range b.queue {
			skip = min(skip, n-b.next)
			furthest = max(furthest, n-b.next)
			if b.Deadline.IsZero() || p.deadline.Before(b.Deadline) {
				b.Deadline = p.deadline
			}
		}
		if furthest < reorderWindow && now.Before(b.Deadline) {
			return dst, counts
		}
		b.started = true
		recovered = false
		counts.Missing += uint64(skip)
		b.next += skip
	}
	b.Deadline = time.Time{}
	return dst, counts
}
