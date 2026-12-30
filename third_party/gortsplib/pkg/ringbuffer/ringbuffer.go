// Package ringbuffer contains a ring buffer.
package ringbuffer

import (
	"fmt"
	"sync"
)

// RingBuffer is a ring buffer.
type RingBuffer struct {
	size   uint64
	mutex  sync.Mutex
	cond   *sync.Cond
	buffer []weightedItem
	head   int
	count  int
	closed bool
	used   uint64
}

// New allocates a RingBuffer.
func New(size uint64) (*RingBuffer, error) {
	if size == 0 || (size&(size-1)) != 0 {
		return nil, fmt.Errorf("size must be a power of two")
	}

	// Keep the configured limit but allocate slots only as backlog grows.
	r := &RingBuffer{size: size, buffer: make([]weightedItem, min(size, 4))}
	r.cond = sync.NewCond(&r.mutex)
	return r, nil
}

// Close discards pending data and makes Pull return false.
func (r *RingBuffer) Close() {
	r.mutex.Lock()
	r.closed = true
	r.head, r.count, r.used = 0, 0, 0
	r.buffer = nil
	r.mutex.Unlock()
	r.cond.Broadcast()
}

// Reset restores Pull behavior after a Close.
func (r *RingBuffer) Reset() {
	r.mutex.Lock()
	defer r.mutex.Unlock()
	if len(r.buffer) == 0 || len(r.buffer) > 4 {
		r.buffer = make([]weightedItem, min(r.size, 4))
	} else {
		clear(r.buffer)
	}
	r.head, r.count, r.used = 0, 0, 0
	r.closed = false
}

// Push pushes data at the end of the buffer.
func (r *RingBuffer) Push(data any) bool {
	return r.PushWeighted(data, 1)
}

type weightedItem struct {
	data   any
	weight uint64
}

// PushWeighted enqueues one operation that occupies multiple packet slots.
func (r *RingBuffer) PushWeighted(data any, weight uint64) bool {
	r.mutex.Lock()
	if r.closed || data == nil || weight == 0 || weight > r.size-r.used {
		r.mutex.Unlock()
		return false
	}
	if r.count == len(r.buffer) {
		// All sizes are powers of two. count <= used < size here.
		buf := make([]weightedItem, 2*r.count)
		n := copy(buf, r.buffer[r.head:])
		copy(buf[n:], r.buffer[:r.head])
		r.buffer, r.head = buf, 0
	}
	r.used += weight
	// Keep the weight in the slot. Boxing a multi-packet item into an
	// interface would allocate once per frame and subscriber.
	r.buffer[(r.head+r.count)&(len(r.buffer)-1)] = weightedItem{data, weight}
	r.count++
	r.mutex.Unlock()
	r.cond.Signal()
	return true
}

// Pull pulls data from the beginning of the buffer.
func (r *RingBuffer) Pull() (any, bool) {
	r.mutex.Lock()
	defer r.mutex.Unlock()
	for r.count == 0 && !r.closed {
		r.cond.Wait()
	}
	if r.closed {
		return nil, false
	}

	return r.take(), true
}

// TryPullIf takes the next item only when it is already available and matches.
// The predicate runs under the queue lock and must not block.
func (r *RingBuffer) TryPullIf(matches func(any) bool) (any, bool) {
	r.mutex.Lock()
	defer r.mutex.Unlock()
	if r.count == 0 {
		return nil, false
	}
	if !matches(r.buffer[r.head].data) {
		return nil, false
	}
	return r.take(), true
}

func (r *RingBuffer) take() any {
	item := r.buffer[r.head]
	r.buffer[r.head] = weightedItem{}
	r.head = (r.head + 1) & (len(r.buffer) - 1)
	r.count--
	r.used -= item.weight
	return item.data
}
