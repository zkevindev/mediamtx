package stream

import (
	"fmt"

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
	// Deliver original PS packets to outputs that handle their own RTP size limit.
	PreserveMPEGPSPackets bool
	Parent                logger.Writer

	audioTranscoders        map[format.Format]audioConversion
	onDatas                 map[*description.Media]map[format.Format]OnDataFunc
	queueSize               int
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

func (r *Reader) start(replay func() error) {
	buffer, _ := ringbuffer.New(uint64(r.queueSize))
	r.buffer = buffer
	r.done = make(chan struct{})
	r.err = make(chan error)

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

	go r.run(replay)
}

func (r *Reader) stop() {
	close(r.done)
	r.buffer.Close()
	r.outboundFramesDiscarded.Stop()
	<-r.err //nolint:errcheck
}

func (r *Reader) run(replay func() error) {
	// Keep the entire live queue available while sending the snapshot.
	var err error
	if replay != nil {
		err = replay()
	}
	if err == nil {
		err = r.runInner()
	}
	r.err <- err
	close(r.err)
}

func (r *Reader) runInner() error {
	for {
		cb, ok := r.buffer.Pull()
		if !ok {
			return fmt.Errorf("terminated")
		}

		err := cb.(func() error)()
		if err != nil {
			return err
		}
	}
}

func (r *Reader) push(cb func() error) {
	ok := r.buffer.Push(cb)
	if !ok {
		r.outboundFramesDiscarded.Increase()
	}
}
