package udp

import "time"

const (
	reorderWindow = 64
	reorderDelay  = 80 * time.Millisecond
)

type reorderSlot[T any] struct {
	packet   *T
	deadline time.Time
}

// Reorderer orders a single 16-bit packet sequence space across wraparound.
// Call Push with a nil packet at Deadline even if the sender has gone quiet.
type Reorderer[T any] struct {
	// IsStart optionally identifies a plausible first fragment. A continuation
	// can wait for its predecessor only until the normal time or sequence limit.
	IsStart func(*T) bool
	// MaxDelay bounds the wait per gap. Zero selects the default.
	MaxDelay time.Duration
	Deadline time.Time

	started  bool
	next     uint16
	end      uint16 // exclusive, next == end means the window is empty
	swapped  *T
	queue    *[reorderWindow]reorderSlot[T]
	lastLate uint16
	lateRun  int
}

// ReorderCounts reports deltas for one call to Push.
type ReorderCounts struct {
	Missing, Reordered, Late uint64
}

func (b *Reorderer[T]) nextDeadline() time.Time {
	delay := b.MaxDelay
	if delay <= 0 {
		delay = reorderDelay
	}
	return time.Now().Add(delay)
}

// CanBorrow reports whether Push will deliver this packet immediately
// without retaining it. The caller must consume the result before reuse.
func (b *Reorderer[T]) CanBorrow(seq uint16) bool {
	return b.started && b.next == b.end && seq == b.next
}

// Push appends the packets ready for delivery to dst. In-order packets
// bypass the queue. A gap expires with the oldest packet behind it.
func (b *Reorderer[T]) Push(dst []*T, seq uint16, pkt *T) ([]*T, ReorderCounts) {
	var expired ReorderCounts
	if b.next != b.end && pkt != nil && time.Until(b.Deadline) <= 0 {
		// A busy socket may be selected before the timer. Expire only
		// overdue gaps before admitting this packet into the window.
		dst, expired = b.pushPending(dst, 0, nil)
	}
	if pkt != nil && b.started && seq == b.next {
		b.lateRun = 0
		dst = append(dst, pkt)
		b.next++
		if seq == b.end {
			b.end++
			return dst, expired
		}
		if b.swapped != nil {
			dst = append(dst, b.swapped)
			b.swapped = nil
			b.next++
			b.Deadline = time.Time{}
			expired.Reordered = 1
			return dst, expired
		}
		return b.drain(dst, expired, true)
	}

	ready, counts := b.pushPending(dst, seq, pkt)
	counts.Missing += expired.Missing
	return ready, counts
}

func (b *Reorderer[T]) pushPending(dst []*T, seq uint16, pkt *T) ([]*T, ReorderCounts) {
	var counts ReorderCounts
	if b.swapped != nil {
		if pkt == nil {
			if time.Until(b.Deadline) > 0 {
				return dst, counts
			}
			dst = append(dst, b.swapped)
			b.swapped = nil
			b.next = b.end
			b.Deadline = time.Time{}
			return dst, ReorderCounts{Missing: 1}
		}
		// A second gap or duplicate uses the normal window rules.
		b.queue = new([reorderWindow]reorderSlot[T])
		b.queue[b.next%reorderWindow].deadline = b.Deadline
		b.queue[(b.next+1)%reorderWindow].packet = b.swapped
		b.swapped = nil
	}
	if pkt == nil {
		return b.drain(dst, counts, false)
	}
	if !b.started && (b.next == b.end || (seq != b.next && b.next-seq < reorderWindow)) {
		return b.start(dst, seq, pkt)
	}

	if int16(seq-b.next) < 0 {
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
		*b = Reorderer[T]{IsStart: b.IsStart, MaxDelay: b.MaxDelay}
		return b.start(dst, seq, pkt)
	}
	b.lateRun = 0

	// Release buffered runs before a distant packet can reuse their slots.
	for seq-b.next >= reorderWindow && b.next != b.end {
		dst = b.skip(dst, &counts)
	}
	if b.next == b.end && (seq == b.next || seq-b.next >= reorderWindow) {
		// The queue is empty. Even a large sequence jump is constant time.
		counts.Missing += uint64(seq - b.next)
		b.next, b.end = seq+1, seq+1
		b.Deadline = time.Time{}
		return append(dst, pkt), counts
	}

	if b.queue == nil {
		// Adjacent swaps need only one pointer, even on a new route.
		if seq == b.next+1 {
			b.swapped = pkt
			b.end = seq + 1
			b.Deadline = b.nextDeadline()
			return dst, counts
		}
		b.queue = new([reorderWindow]reorderSlot[T])
	}
	slot := &b.queue[seq%reorderWindow]
	if slot.packet != nil {
		counts.Late++
		return dst, counts
	}
	// Only newly exposed holes need a deadline. Filling an earlier hole
	// cannot extend the wait for any other missing packet.
	if seq-b.next >= b.end-b.next {
		if b.end != seq {
			deadline := b.nextDeadline()
			for b.end != seq {
				b.queue[b.end%reorderWindow].deadline = deadline
				b.end++
			}
		}
		b.end++
	}
	slot.packet = pkt
	return b.drain(dst, counts, false)
}

// Before the first start fragment, the window can grow backwards. All
// newly exposed holes are already blocking the oldest buffered fragment.
func (b *Reorderer[T]) start(dst []*T, seq uint16, pkt *T) ([]*T, ReorderCounts) {
	var counts ReorderCounts
	b.lateRun = 0
	b.started = b.IsStart == nil || b.IsStart(pkt)
	if b.next == b.end {
		if b.started {
			b.next, b.end = seq+1, seq+1
			return append(dst, pkt), counts
		}
		b.queue = new([reorderWindow]reorderSlot[T])
		b.Deadline = b.nextDeadline()
		b.next, b.end = seq, seq+1
		b.queue[seq%reorderWindow] = reorderSlot[T]{pkt, b.Deadline}
		return dst, counts
	}

	// A prepend can alias the tail. Deliver the incoming packet directly
	// and skip the intervening gap only if the tail still doesn't fit.
	recovered := b.started
	if b.started || b.end-seq > reorderWindow {
		b.started = true
		dst = append(dst, pkt)
		seq++
		if b.end-seq > reorderWindow {
			counts.Missing = uint64(b.next - seq)
			seq = b.next
		}
	}
	for b.next != seq {
		b.next--
		b.queue[b.next%reorderWindow].deadline = b.Deadline
	}
	if !b.started {
		b.queue[seq%reorderWindow].packet = pkt
	}
	return b.drain(dst, counts, recovered && counts.Missing == 0)
}

func (b *Reorderer[T]) pop(dst []*T) []*T {
	for b.next != b.end {
		slot := &b.queue[b.next%reorderWindow]
		if slot.packet == nil {
			break
		}
		dst = append(dst, slot.packet)
		slot.packet = nil
		b.next++
	}
	return dst
}

func (b *Reorderer[T]) skip(dst []*T, counts *ReorderCounts) []*T {
	b.started = true
	// The last slot of a nonempty window always holds a packet.
	for b.queue[b.next%reorderWindow].packet == nil {
		counts.Missing++
		b.next++
	}
	return b.pop(dst)
}

func (b *Reorderer[T]) drain(dst []*T, counts ReorderCounts, recovered bool) ([]*T, ReorderCounts) {
	if b.started {
		n := len(dst)
		dst = b.pop(dst)
		if recovered {
			counts.Reordered = uint64(len(dst) - n)
		}
	}
	for b.next != b.end {
		b.Deadline = b.queue[b.next%reorderWindow].deadline
		if time.Until(b.Deadline) > 0 {
			return dst, counts
		}
		dst = b.skip(dst, &counts)
	}
	b.Deadline = time.Time{}
	return dst, counts
}
