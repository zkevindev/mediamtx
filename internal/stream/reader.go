package stream

import (
	"fmt"
	"sync"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/ringbuffer"

	"github.com/bluenviron/mediamtx/internal/counterdumper"
	"github.com/bluenviron/mediamtx/internal/logger"
	"github.com/bluenviron/mediamtx/internal/unit"
)

// OnDataFunc is the callback passed to OnData().
type OnDataFunc func(*unit.Unit) error

// Reader is a stream reader.
type Reader struct {
	CameraSource      bool
	SkipOutboundBytes bool
	// FrameVideo consumes complete video frames and accepts VideoFragments
	// instead of materialized H264/H265 RTP packets during live delivery.
	FrameVideo bool
	// AVCCVideo enables shared video marshaling. The reader consumes H264/H265
	// access units without requiring live or replayed RTP packets.
	AVCCVideo bool
	// BatchAudio requests bounded AAC batching with the next live video frame.
	BatchAudio bool
	// BatchReplay optionally wraps multi-GOP history on the reader goroutine.
	// It must call replay synchronously and flush before live delivery starts.
	BatchReplay func(replay func() error) error
	// Flush optionally flushes buffered output after draining immediately
	// available queued items on the reader goroutine.
	Flush func() error
	// OnWorkerError optionally interrupts a blocked transport on delivery
	// failure. It runs on the queue worker and must not wait for removal.
	OnWorkerError func(error)
	// SharedVideoRTP requests complete read-only H264/H265 packet sets.
	// The RTSP session supplies its own sequence numbers and SSRC.
	SharedVideoRTP bool
	// FragmentedVideo accepts deferred fragmentation on the bound playback writer.
	FragmentedVideo bool
	// BorrowUnit allows a timeline to reuse its Unit header after OnData returns.
	// A callback may retain immutable packets, but must not retain the Unit pointer.
	BorrowUnit bool
	// BindPlayback optionally moves cached playback to a serial transport
	// writer. Enqueue must never block the publisher or call consume inline.
	BindPlayback func(consume func(any) error) func(int, any) bool
	// Deliver original PS packets to outputs that handle their own RTP size limit.
	PreserveMPEGPSPackets bool
	Parent                logger.Writer

	// Frozen before start. Unlike streamFormat.onDatas this is safe to read
	// from the consumer even while another reader joins or leaves.
	extraCallbacks          map[*streamFormat]OnDataFunc
	cbFmt0, cbFmt1          *streamFormat
	cbFn0, cbFn1            OnDataFunc
	audioTranscoders        map[format.Format]audioConversion
	onDatas                 map[*description.Media]map[format.Format]OnDataFunc
	queueSize               int
	enqueue                 func(int, any) bool
	consumeMu               sync.Mutex
	replayMu                sync.Mutex
	replayGroups            []cachedGOP
	batcher                 *audioVideoBatch
	batchQueue              weightedQueue
	batchSkip               int
	buffer                  *ringbuffer.RingBuffer
	done                    chan struct{}
	outboundFramesDiscarded *counterdumper.Dumper

	// out
	err chan error
}

// OnData registers a callback that is called when data from given format is available.
func (r *Reader) OnData(origMedia *description.Media, origFormat format.Format, cb OnDataFunc) {
	if r.onDatas == nil {
		r.onDatas = make(map[*description.Media]map[format.Format]OnDataFunc)
	}
	if r.onDatas[origMedia] == nil {
		r.onDatas[origMedia] = make(map[format.Format]OnDataFunc)
	}
	r.onDatas[origMedia][origFormat] = cb
}

// Formats returns all formats for which the reader has registered a OnData callback.
func (r *Reader) Formats() []format.Format {
	n := 0
	for _, formats := range r.onDatas {
		for range formats {
			n++
		}
	}

	if n == 0 {
		return nil
	}

	out := make([]format.Format, n)
	n = 0

	for _, formats := range r.onDatas {
		for forma := range formats {
			out[n] = forma
			n++
		}
	}

	return out
}

// OutputFormats returns the formats delivered to callbacks after audio conversion.
func (r *Reader) OutputFormats() []format.Format {
	formats := r.Formats()
	for i, f := range formats {
		if conversion, ok := r.audioTranscoders[f]; ok {
			formats[i] = conversion.output
		}
	}
	return formats
}

// OutboundFramesDiscarded returns the number of frames discarded because the reader is too slow.
func (r *Reader) OutboundFramesDiscarded() uint64 {
	return r.outboundFramesDiscarded.Get()
}

// error returns whenever there's an error.
// It can be called only after stream.AddReader().
func (r *Reader) Error() chan error {
	return r.err
}

// Done is closed when the reader is being removed.
func (r *Reader) Done() <-chan struct{} {
	return r.done
}

// Most subscribers have just video and audio. Allocate a map only for
// additional formats, keeping the hot lookups independent of that map.
func (r *Reader) addLiveCallback(sf *streamFormat, fn OnDataFunc) {
	switch {
	case r.cbFmt0 == nil:
		r.cbFmt0, r.cbFn0 = sf, fn
	case r.cbFmt1 == nil:
		r.cbFmt1, r.cbFn1 = sf, fn
	default:
		if r.extraCallbacks == nil {
			r.extraCallbacks = make(map[*streamFormat]OnDataFunc)
		}
		r.extraCallbacks[sf] = fn
	}
}

func (r *Reader) start(replay func() error) {
	r.done = make(chan struct{})
	r.enqueue = nil
	r.outboundFramesDiscarded = &counterdumper.Dumper{
		OnReport: func(val uint64) {
			r.Parent.Log(logger.Warn, "reader is too slow, discarding %d %s",
				val,
				func() string {
					if val == 1 {
						return "frame"
					}
					return "frames"
				}())
		},
	}
	r.outboundFramesDiscarded.Start()

	if r.BindPlayback != nil && r.cbFmt0 != nil && len(r.audioTranscoders) == 0 {
		done := r.done
		r.enqueue = r.BindPlayback(func(cb any) error {
			return r.consume(done, cb)
		})
		if r.enqueue != nil {
			r.startBatching()
			r.err = make(chan error, 1)
			// Registration holds Stream.mutex exclusively until the snapshot
			// is queued. No live unit can overtake the replay.
			if replay != nil && !r.enqueue(1, replay) {
				r.err <- fmt.Errorf("playback writer closed")
			}
			return
		}
	}
	r.err = make(chan error)
	r.buffer, _ = ringbuffer.New(uint64(r.queueSize))
	r.startBatching()
	go r.run(replay)
}

func (r *Reader) releaseReplayGroups() {
	r.replayMu.Lock()
	groups := r.replayGroups
	r.replayGroups = nil
	r.replayMu.Unlock()
	releaseGroups(groups)
}

func (r *Reader) stop() {
	close(r.done)
	if r.enqueue != nil {
		// Stop waits only for the active callback. The transport may drop
		// queued work during shutdown without ever invoking it.
		r.consumeMu.Lock()
		close(r.err)
		r.consumeMu.Unlock()
	} else {
		r.buffer.Close()
	}
	r.outboundFramesDiscarded.Stop()
	<-r.err //nolint:errcheck
	r.releaseReplayGroups()
}

func (r *Reader) run(replay func() error) {
	// Keep the entire live queue available while sending the snapshot.
	var err error
	if replay != nil {
		err = replay()
		if err == nil && r.Flush != nil {
			err = r.Flush()
		}
	}
	if err == nil {
		err = r.runInner()
	}
	if r.OnWorkerError != nil && err != nil {
		select {
		case <-r.done: // Normal removal also interrupts Pull.
		default:
			r.OnWorkerError(err)
		}
	}
	r.err <- err
	close(r.err)
}

// liveDelivery is shared across readers of the same immutable packet set.
// Each queue still has its own capacity, drop policy and playback timeline.
type liveDelivery struct {
	format *streamFormat
	unit   *unit.Unit
	size   uint64
}

func alwaysPull(any) bool {
	return true
}

func (r *Reader) runInner() error {
	var tryPull func(func(any) bool) (any, bool)
	if r.Flush != nil {
		if tp, ok := any(r.buffer).(interface {
			TryPullIf(func(any) bool) (any, bool)
		}); ok {
			tryPull = tp.TryPullIf
		}
	}

	for {
		cb, ok := r.buffer.Pull()
		if !ok {
			return fmt.Errorf("terminated")
		}

		err := r.deliver(cb)
		if err != nil {
			return err
		}

		if r.Flush != nil {
			if tryPull != nil {
				for range 16 {
					next, hasNext := tryPull(alwaysPull)
					if !hasNext {
						break
					}
					if err = r.deliver(next); err != nil {
						return err
					}
				}
			}
			if err = r.Flush(); err != nil {
				return err
			}
		}
	}
}

func (r *Reader) consume(done <-chan struct{}, cb any) error {
	r.consumeMu.Lock()
	defer r.consumeMu.Unlock()
	select {
	case <-done:
		return nil
	default:
	}
	err := r.deliver(cb)
	if err != nil {
		select {
		case r.err <- err:
		default:
		}
	}
	return err
}

func (r *Reader) deliver(cb any) error {
	switch d := cb.(type) {
	case *liveDelivery:
		return r.deliverLive(d)
	case *liveBatch:
		for _, item := range d.items[:d.n] {
			if err := r.deliverLive(item); err != nil {
				return err
			}
		}
		return nil
	default:
		return cb.(func() error)()
	}
}

func (r *Reader) deliverLive(d *liveDelivery) error {
	if !r.SkipOutboundBytes {
		d.format.outboundBytes.Add(d.size)
	}
	var fn OnDataFunc
	switch d.format {
	case r.cbFmt0:
		fn = r.cbFn0
	case r.cbFmt1:
		fn = r.cbFn1
	default:
		fn = r.extraCallbacks[d.format]
	}
	return fn(d.unit)
}

func (d *liveDelivery) packetCount() int {
	if f := d.unit.VideoFragments; f != nil {
		return f.Count
	}
	return max(1, len(d.unit.RTPPackets))
}

func (r *Reader) push(cb any) {
	var ok bool
	if r.enqueue != nil {
		weight := 1
		if d, shared := cb.(*liveDelivery); shared {
			weight = d.packetCount()
		}
		ok = r.enqueue(weight, cb)
	} else {
		ok = r.buffer.Push(cb)
	}
	if !ok {
		r.outboundFramesDiscarded.Increase()
	}
}
