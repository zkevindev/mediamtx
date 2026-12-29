package stream

import (
	"github.com/bluenviron/gortsplib/v5/pkg/format"

	"github.com/bluenviron/mediamtx/internal/unit"
)

// AudioTranscoder converts one audio track in source order. Output units are
// immutable and can outlive the transcoder and be read by multiple readers.
type AudioTranscoder interface {
	Transcode(*unit.Unit) ([]*unit.Unit, error)
	Close()
}

type audioConversion struct {
	output format.Format
	create func() AudioTranscoder
}

// TranscodeAudio requests the camera audio fallback for this input format. The
// reader still registers the source format with OnData for tracking purposes.
// Each supported input has a single fixed output (G.711 to AAC, AAC to Opus).
func (r *Reader) TranscodeAudio(input, output format.Format, create func() AudioTranscoder) {
	if r.audioTranscoders == nil {
		r.audioTranscoders = make(map[format.Format]audioConversion)
	}
	r.audioTranscoders[input] = audioConversion{output: output, create: create}
}

type audioBatch struct {
	input  *unit.Unit
	ready  chan struct{}
	output []*unit.Unit
	err    error
}

// The stream lock protects subscriptions and submission. The worker never
// needs this lock and never calls a reader or writes to a network connection.
type sharedAudio struct {
	readers map[*Reader]OnDataFunc
	queue   chan *audioBatch
	stop    chan struct{}
	done    chan struct{}
}

func (sf *streamFormat) addReader(r *Reader, onData OnDataFunc) {
	create := r.audioTranscoders[sf.origFormat].create
	if create == nil {
		sf.onDatas[r] = onData
		return
	}

	if sf.audio == nil {
		sf.audio = &sharedAudio{
			readers: make(map[*Reader]OnDataFunc),
			queue:   make(chan *audioBatch, r.queueSize),
			stop:    make(chan struct{}),
			done:    make(chan struct{}),
		}
		go sf.audio.run(create)
	}
	sf.audio.readers[r] = onData
}

func (sf *streamFormat) removeReader(r *Reader) {
	delete(sf.onDatas, r)
	if sf.audio != nil {
		delete(sf.audio.readers, r)
		if len(sf.audio.readers) == 0 {
			sf.closeAudio()
		}
	}
}

// The path can close while its network readers are still shutting down.
func (s *Stream) closeSharedAudio() {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	for _, sm := range s.medias {
		for _, sf := range sm.formats {
			if sf.audio != nil {
				sf.closeAudio()
			}
		}
	}
}

func (sf *streamFormat) closeAudio() {
	close(sf.audio.stop)
	<-sf.audio.done
	sf.audio = nil
}

func (a *sharedAudio) run(create func() AudioTranscoder) {
	defer close(a.done)
	var codec AudioTranscoder
	defer func() {
		if codec != nil {
			codec.Close()
		}
	}()

	for {
		select {
		case b := <-a.queue:
			if codec == nil {
				codec = create()
			}
			b.output, b.err = codec.Transcode(b.input)
			b.input = nil
			close(b.ready)
			if b.err != nil {
				codec.Close()
				codec = nil
			}

		case <-a.stop:
			return
		}
	}
}

// Schedule once, then queue the result alongside video in each reader. This
// preserves A/V ordering even when encoding takes longer than the next frame.
func (sf *streamFormat) pushAudio(u *unit.Unit, size uint64) {
	a := sf.audio
	b := &audioBatch{input: u, ready: make(chan struct{})}
	select {
	case a.queue <- b:
	default:
		for r := range a.readers {
			r.outboundFramesDiscarded.Increase()
		}
		return
	}

	for r, onData := range a.readers {
		r.push(func() error {
			select {
			case <-b.ready:
			case <-a.stop:
				return nil
			}
			if !r.SkipOutboundBytes {
				sf.outboundBytes.Add(size)
			}
			for _, out := range b.output {
				if err := onData(out); err != nil {
					return err
				}
			}
			return b.err
		})
	}
}
