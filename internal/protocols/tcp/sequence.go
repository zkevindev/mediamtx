// Package tcp contains helpers for framed media over ordered connections.
package tcp

// Sequence tracks a single 16-bit media sequence over TCP. A gateway can
// repeat an application packet even though the transport is ordered.
// Bit n records receipt of last-n, including across sequence wraparound.
// Tags identify copies of a packet without retaining payloads.
type Sequence[T comparable] struct {
	last uint16
	seen uint64
	tags [64]T

	probing bool
	first   uint16
	tag     T
}

// Observe reports skipped sequence numbers and duplicates within the last
// 64 sequence numbers. Start a new tracker for each connection and route.
func (t *Sequence[T]) Observe(seq uint16, tag T) (lost uint16, duplicate bool) {
	if t.probing {
		if seq == t.first && tag == t.tag {
			return 0, true
		}
		// Confirm a backward reset only after a second consecutive
		// packet. A lone old packet must not move the loss reference.
		if seq == t.first+1 && t.last-seq >= uint16(len(t.tags)) {
			t.last, t.seen = t.first, 1
			t.tags[t.first%uint16(len(t.tags))] = t.tag
		}
		t.probing = false
	}
	if t.seen == 0 {
		t.last = seq
	} else if delta := seq - t.last; delta > 0 && delta < 1<<15 {
		lost = delta - 1
		t.seen <<= delta
		t.last = seq
	}

	// A late arrival must not rewind the loss counter or overwrite a
	// newer tag outside its window.
	bit := uint64(1) << (t.last - seq)
	if bit == 0 {
		t.probing, t.first, t.tag = true, seq, tag
		return 0, false
	}
	slot := &t.tags[seq%uint16(len(t.tags))]
	duplicate = t.seen&bit != 0 && *slot == tag
	t.seen |= bit
	*slot = tag
	return lost, duplicate
}
