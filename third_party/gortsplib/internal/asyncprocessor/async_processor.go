// Package asyncprocessor contains an asynchronous processor.
package asyncprocessor

import (
	"context"

	"github.com/bluenviron/gortsplib/v5/pkg/ringbuffer"
)

// Processor is an asynchronous queue processor
// that allows to detach the routine that is reading a stream
// from the routine that is writing a stream.
type Processor struct {
	BufferSize int
	OnError    func(context.Context, error)
	// Consumer optionally handles non-callback, non-Group queue items directly
	// so callers can enqueue shared payloads without per-item wrapper objects.
	Consumer func(*Processor, any) error

	running   bool
	buffer    *ringbuffer.RingBuffer
	ctx       context.Context
	ctxCancel func()

	done chan struct{}
}

// Initialize initializes the processor.
func (w *Processor) Initialize() {
	w.buffer, _ = ringbuffer.New(uint64(w.BufferSize))
	w.ctx, w.ctxCancel = context.WithCancel(context.Background())
	w.done = make(chan struct{})
}

// Close closes the processor.
func (w *Processor) Close() {
	w.ctxCancel()
	w.buffer.Close()

	if w.running {
		<-w.done
	}
}

// Start starts the processor.
func (w *Processor) Start() {
	w.running = true
	go w.run()
}

func (w *Processor) run() {
	defer close(w.done)

	w.runInner()
}

func (w *Processor) runInner() {
	for {
		tmp, ok := w.buffer.Pull()
		if !ok {
			return
		}

		var err error
		if cb, ok := tmp.(func() error); ok {
			err = cb()
		} else if job, ok := tmp.(Group); ok {
			err = job.Run(w)
		} else if w.Consumer != nil {
			err = w.Consumer(w, tmp)
		} else {
			panic("unexpected queue item")
		}
		if err != nil {
			w.OnError(w.ctx, err)
			return
		}
	}
}

// Push pushes data to the queue.
func (w *Processor) Push(cb func() error) bool {
	return w.buffer.Push(cb)
}

// PushBatch charges one queue slot per packet, even though the batch has one callback.
func (w *Processor) PushBatch(count int, cb func() error) bool {
	return w.buffer.PushWeighted(cb, uint64(count))
}

// Group may combine compatible, already queued operations on the writer goroutine.
type Group interface {
	Run(*Processor) error
}

// PushGroup charges queue capacity in packets, as for PushBatch.
func (w *Processor) PushGroup(count int, job Group) bool {
	return w.buffer.PushWeighted(job, uint64(count))
}

// PushItem enqueues an arbitrary item for Consumer, weighted by packet count.
func (w *Processor) PushItem(count int, item any) bool {
	return w.buffer.PushWeighted(item, uint64(count))
}

// TryPullIf consumes a compatible neighbor without waiting or skipping a barrier.
func (w *Processor) TryPullIf(matches func(any) bool) (any, bool) {
	return w.buffer.TryPullIf(matches)
}
