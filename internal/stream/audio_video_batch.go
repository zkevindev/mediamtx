package stream

import (
	"sync"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/format"
)

// A single immutable queue item for all subscribers. Charge the queue for
// every unit, even though the reader wakes only once.
type liveBatch struct {
	items [4]*liveDelivery
	n     int
}

type weightedQueue interface {
	PushWeighted(any, uint64) bool
}

// One timer per track pair and delivery format, never one per viewer. The stream lock protects
// attachment to the formats. The mutex also serializes audio, video and
// timeout dispatch when the two tracks have independent publishers.
type audioVideoBatch struct {
	kind         int
	delay        time.Duration
	mu           sync.Mutex
	audio, video *streamFormat
	readers      map[*Reader]struct{}
	pending      *liveBatch
	timer        *time.Timer
	deadline     time.Time
}

const (
	avccBatch = iota
	rtpBatch
	batchKinds
)

const (
	audioBatchDelay = 60 * time.Millisecond
	rtpBatchDelay   = 25 * time.Millisecond
)

// BatchingAudio reports whether the live queue already groups audio with video.
// It is safe to call from the reader callbacks.
func (r *Reader) BatchingAudio() bool {
	return r.batcher != nil
}

func (r *Reader) startBatching() {
	r.batcher, r.batchQueue = nil, nil
	if !r.BatchAudio || r.SkipOutboundBytes || r.queueSize < 8 || r.cbFmt1 == nil ||
		len(r.extraCallbacks) != 0 || len(r.audioTranscoders) != 0 {
		return
	}
	kind, delay := avccBatch, audioBatchDelay
	var q weightedQueue
	switch {
	case r.enqueue != nil && r.SharedVideoRTP && !r.AVCCVideo:
		kind, delay = rtpBatch, rtpBatchDelay
	case r.enqueue == nil && r.AVCCVideo:
		var ok bool
		q, ok = any(r.buffer).(weightedQueue)
		if !ok {
			return
		}
	default:
		return
	}
	a, v := r.cbFmt0, r.cbFmt1
	if a.video {
		a, v = v, a
	}
	if _, ok := a.origFormat.(*format.MPEG4Audio); !ok || !v.video || a.video {
		return
	}
	if a.batches[kind] != v.batches[kind] {
		return
	}
	b := a.batches[kind]
	if b == nil {
		b = &audioVideoBatch{
			kind: kind, delay: delay,
			audio: a, video: v,
			readers: make(map[*Reader]struct{}),
		}
		a.batches[kind], v.batches[kind] = b, b
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	// Joining should neither flush everyone else nor duplicate audio from
	// before the new reader's GOP snapshot.
	r.batchSkip = 0
	if b.pending != nil {
		r.batchSkip = b.pending.n
	}
	r.batcher, r.batchQueue = b, q
	b.readers[r] = struct{}{}
}

func (r *Reader) stopBatching() {
	b := r.batcher
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.readers, r)
	if len(b.readers) == 0 {
		b.audio.batches[b.kind], b.video.batches[b.kind] = nil, nil
		b.pending = nil
		if b.timer != nil {
			b.timer.Stop()
		}
	}
}

func (b *audioVideoBatch) push(d *liveDelivery) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pending == nil {
		// Avoid adding audio latency to a single RTSP player. Finish an
		// existing batch first if the other viewers leave while it is pending.
		if d.format == b.video || (b.kind == rtpBatch && len(b.readers) == 1) {
			for r := range b.readers {
				r.push(d)
			}
			return
		}
		b.pending = &liveBatch{}
		b.deadline = time.Now().Add(b.delay)
		if b.timer == nil {
			b.timer = time.AfterFunc(b.delay, b.timeout)
		} else {
			b.timer.Reset(b.delay)
		}
	}
	p := b.pending
	p.items[p.n] = d
	p.n++
	if d.format == b.video || p.n == len(p.items) {
		b.flush()
	}
}

func (b *audioVideoBatch) timeout() {
	b.mu.Lock()
	defer b.mu.Unlock()
	// A callback queued before Stop may run after a new batch starts.
	if b.pending != nil && !time.Now().Before(b.deadline) {
		b.flush()
	}
}

func (b *audioVideoBatch) flush() {
	p := b.pending
	if p == nil {
		return
	}
	b.timer.Stop()
	b.pending = nil
	weight := p.n
	if b.kind == rtpBatch {
		weight = 0
		for _, d := range p.items[:p.n] {
			weight += d.packetCount()
		}
	}
	for r := range b.readers {
		if r.batchSkip == 0 {
			if b.kind == rtpBatch {
				// Only a single oversized AU may occupy the entire empty writer.
				if weight <= r.queueSize && r.enqueue(weight, p) {
					continue
				}
			} else if r.batchQueue.PushWeighted(p, uint64(weight)) {
				continue
			}
		}
		// Preserve FIFO and individual drop accounting near capacity.
		for _, d := range p.items[r.batchSkip:p.n] {
			r.push(d)
		}
		r.batchSkip = 0
	}
}
