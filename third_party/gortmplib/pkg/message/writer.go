package message

import (
	"io"
	"sync"

	"github.com/bluenviron/gortmplib/pkg/bytecounter"
	"github.com/bluenviron/gortmplib/pkg/rawmessage"
)

// Writer is a message writer.
// It also drains incoming messages.
type Writer struct {
	BW               io.Writer
	BCW              *bytecounter.Writer
	CheckAcknowledge bool

	mutex sync.Mutex
	rmw   *rawmessage.Writer
}

// Initialize initializes the Writer.
func (w *Writer) Initialize() {
	w.rmw = &rawmessage.Writer{
		BW:               w.BW,
		BCW:              w.BCW,
		CheckAcknowledge: w.CheckAcknowledge,
	}
	w.rmw.Initialize()
}

// NewWriter allocates a Writer.
//
// Deprecated: use Initialize() instead.
func NewWriter(
	bw io.Writer,
	bcw *bytecounter.Writer,
	checkAcknowledge bool,
) *Writer {
	w := &Writer{
		BW:               bw,
		BCW:              bcw,
		CheckAcknowledge: checkAcknowledge,
	}
	w.Initialize()
	return w
}

// SetAcknowledgeValue sets the value of the last received acknowledge.
func (w *Writer) SetAcknowledgeValue(v uint32) {
	w.rmw.SetAcknowledgeValue(v)
}

// Write writes a message. It is safe to call it concurrently.
func (w *Writer) Write(msg Message) error {
	// this is necessary to synchronize rmw.Write with SetChunkSize and SetWindowAckSize.
	w.mutex.Lock()
	defer w.mutex.Unlock()

	// Marshal only the five-byte video prefix. The caller's AU remains
	// immutable and is borrowed until the synchronous write returns.
	if v, ok := msg.(*Video); ok && v.FrameType != VideoFrameTypeCommand &&
		v.Type == 0 && v.PacketType == VideoPacketTypeAU && len(v.AU) != 0 {
		header := *v
		header.AU = nil
		raw, err := header.marshal()
		if err != nil {
			return err
		}
		return w.rmw.WriteWithPayload(raw, v.AU)
	}

	// As with video, marshal only the codec prefix. AAC configuration and
	// empty messages must retain the original marshal path.
	if a, ok := msg.(*Audio); ok && a.Codec != 0 && len(a.AU) != 0 &&
		(a.Codec != CodecMPEG4Audio || a.AACType == AudioAACTypeAU) {
		header := *a
		header.AU = nil
		raw, err := header.marshal()
		if err != nil {
			return err
		}
		return w.rmw.WriteWithPayload(raw, a.AU)
	}

	raw, err := msg.marshal()
	if err != nil {
		return err
	}

	return w.writeRaw(msg, raw, false)
}

// WriteControlBatch writes a sequence of related setup messages in order.
// Validate all messages before changing any chunk stream state. Keep chunk
// size changes effective for the very next message, even within the batch.
func (rw *ReadWriter) WriteControlBatch(msgs ...Message) error {
	w := rw.w
	w.mutex.Lock()
	defer w.mutex.Unlock()
	raw := make([]*rawmessage.Message, len(msgs))
	for i, msg := range msgs {
		m, err := msg.marshal()
		if err != nil {
			return err
		}
		raw[i] = m
	}
	for i, msg := range msgs {
		if err := w.writeRaw(msg, raw[i], i+1 < len(msgs)); err != nil {
			return err
		}
	}
	return nil
}

func (w *Writer) writeRaw(msg Message, raw *rawmessage.Message, more bool) error {
	var err error
	if more {
		err = w.rmw.WriteBuffered(raw)
	} else {
		err = w.rmw.Write(raw)
	}
	if err != nil {
		return err
	}

	switch tmsg := msg.(type) {
	case *SetChunkSize:
		w.rmw.SetChunkSize(tmsg.Value)

	case *SetWindowAckSize:
		w.rmw.SetWindowAckSize(tmsg.Value)
	}

	return nil
}
