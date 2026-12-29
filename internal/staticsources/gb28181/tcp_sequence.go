package gb28181

// A gateway can send duplicate RTP packets over an ordered TCP connection.
// Keep one timestamp per recent sequence number without retaining payloads.
// Bit n records receipt of last-n, including across 16-bit wraparound.
type tcpSequence struct {
	last       uint16
	seen       uint64
	timestamps [64]uint32
}

func (t *tcpSequence) observe(seq uint16, timestamp uint32) (lost uint16, duplicate bool) {
	if t.seen == 0 {
		t.last = seq
	} else if delta := seq - t.last; delta > 0 && delta < 1<<15 {
		lost = delta - 1
		t.seen <<= delta
		t.last = seq
	}

	// A late arrival must not rewind the loss counter or overwrite a
	// newer timestamp outside its window.
	bit := uint64(1) << (t.last - seq)
	if bit == 0 {
		return 0, false
	}
	slot := &t.timestamps[seq%uint16(len(t.timestamps))]
	duplicate = t.seen&bit != 0 && *slot == timestamp
	t.seen |= bit
	*slot = timestamp
	return lost, duplicate
}
