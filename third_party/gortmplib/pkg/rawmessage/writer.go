package rawmessage

import (
	"bufio"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/bluenviron/gortmplib/pkg/bytecounter"
	"github.com/bluenviron/gortmplib/pkg/chunk"
)

type writerChunkStream struct {
	mw                   *Writer
	hasTimestamp         bool
	hasDelta             bool
	lastMessageStreamID  uint32
	lastType             uint8
	lastBodyLen          uint32
	lastTimestamp        int64
	lastTimestampDelta   int64
	hasExtendedTimestamp bool
	extendedTimestamp    uint32
}

// A typical video chunk is larger than bufio's 4 KiB buffer. Coalesce its
// header, video prefix and data without retaining a large buffer per writer.
const maxChunkBuffer = 32 * 1024

var chunkBufferPool = sync.Pool{New: func() any { return new([maxChunkBuffer]byte) }}

func (wc *writerChunkStream) writeChunk(n int, prefix, body []byte) error {
	// check if we received an acknowledge
	if wc.mw.CheckAcknowledge && wc.mw.ackWindowSize != 0 {
		diff := uint32(wc.mw.BCW.Count()) - wc.mw.AckValue

		if diff > (wc.mw.ackWindowSize * 3 / 2) {
			return fmt.Errorf("no acknowledge received within window")
		}
	}

	size := n + len(prefix) + len(body)
	w := wc.mw.bufw
	if size > w.Size() && size <= maxChunkBuffer && w.Buffered() == 0 {
		buf := chunkBufferPool.Get().(*[maxChunkBuffer]byte)
		copy(buf[:], wc.mw.headerBuf[:n])
		copy(buf[n:], prefix)
		copy(buf[n+len(prefix):], body)
		_, err := w.Write(buf[:size])
		chunkBufferPool.Put(buf)
		return err
	}

	if _, err := w.Write(wc.mw.headerBuf[:n]); err != nil {
		return err
	}
	if len(prefix) != 0 {
		if _, err := w.Write(prefix); err != nil {
			return err
		}
	}
	_, err := w.Write(body)
	return err
}

func (wc *writerChunkStream) writeMessage(msg *Message, payload []byte) error {
	bodyLen := uint32(len(msg.Body) + len(payload))
	prefix := msg.Body
	firstChunk := true

	// convert timestamp to milliseconds before splitting message in chunks
	/// otherwise timestampDelta gets messed up.
	timestamp := int64(msg.Timestamp / time.Millisecond)

	// Zero is valid for both fields. Track presence separately so that
	// the first packet and a timestamp rollback still use a full header.
	timestampDelta := timestamp - wc.lastTimestamp
	hasDelta := wc.hasTimestamp && timestampDelta >= 0

	for {
		// A negotiated chunk size may even split the prefix itself.
		headLen := min(uint32(len(prefix)), wc.mw.chunkSize)
		dataLen := min(uint32(len(payload)), wc.mw.chunkSize-headLen)
		head, data := prefix[:headLen], payload[:dataLen]

		if firstChunk {
			firstChunk = false

			switch {
			case !hasDelta || wc.lastMessageStreamID != msg.MessageStreamID:
				ts := uint32(timestamp)
				n := chunk.Chunk0{
					ChunkStreamID:   msg.ChunkStreamID,
					Timestamp:       ts,
					Type:            msg.Type,
					MessageStreamID: msg.MessageStreamID,
					BodyLen:         bodyLen,
					Body:            data,
				}.MarshalHeaderTo(wc.mw.headerBuf[:], wc.hasExtendedTimestamp)
				if err := wc.writeChunk(n, head, data); err != nil {
					return err
				}
				wc.hasExtendedTimestamp = ts >= 0xFFFFFF
				wc.extendedTimestamp = ts

			case wc.lastType != msg.Type || wc.lastBodyLen != bodyLen:
				ts := uint32(timestampDelta)
				n := chunk.Chunk1{
					ChunkStreamID:  msg.ChunkStreamID,
					TimestampDelta: ts,
					Type:           msg.Type,
					BodyLen:        bodyLen,
					Body:           data,
				}.MarshalHeaderTo(wc.mw.headerBuf[:], wc.hasExtendedTimestamp)
				if err := wc.writeChunk(n, head, data); err != nil {
					return err
				}
				wc.hasExtendedTimestamp = ts >= 0xFFFFFF
				wc.extendedTimestamp = ts

			case !wc.hasDelta || wc.lastTimestampDelta != timestampDelta:
				ts := uint32(timestampDelta)
				n := chunk.Chunk2{
					ChunkStreamID:  msg.ChunkStreamID,
					TimestampDelta: ts,
					Body:           data,
				}.MarshalHeaderTo(wc.mw.headerBuf[:], wc.hasExtendedTimestamp)
				if err := wc.writeChunk(n, head, data); err != nil {
					return err
				}
				wc.hasExtendedTimestamp = ts >= 0xFFFFFF
				wc.extendedTimestamp = ts

			default:
				n := chunk.Chunk3{
					ChunkStreamID:     msg.ChunkStreamID,
					ExtendedTimestamp: wc.extendedTimestamp,
					Body:              data,
				}.MarshalHeaderTo(wc.mw.headerBuf[:], wc.hasExtendedTimestamp)
				if err := wc.writeChunk(n, head, data); err != nil {
					return err
				}
			}
		} else {
			n := chunk.Chunk3{
				ChunkStreamID:     msg.ChunkStreamID,
				ExtendedTimestamp: wc.extendedTimestamp,
				Body:              data,
			}.MarshalHeaderTo(wc.mw.headerBuf[:], wc.hasExtendedTimestamp)
			if err := wc.writeChunk(n, head, data); err != nil {
				return err
			}
		}

		prefix, payload = prefix[headLen:], payload[dataLen:]
		if len(prefix) == 0 && len(payload) == 0 {
			break
		}
	}

	wc.lastMessageStreamID = msg.MessageStreamID
	wc.lastType = msg.Type
	wc.lastBodyLen = bodyLen
	wc.lastTimestamp = timestamp
	wc.hasTimestamp = true
	wc.lastTimestampDelta = timestampDelta
	wc.hasDelta = hasDelta

	return nil
}

// Writer is a raw message writer.
type Writer struct {
	BW               io.Writer
	BCW              *bytecounter.Writer
	CheckAcknowledge bool
	AckValue         uint32

	mutex         sync.Mutex
	bufw          *bufio.Writer
	headerBuf     [16]byte
	chunkSize     uint32
	ackWindowSize uint32
	chunkStreams  map[byte]*writerChunkStream
}

// Initialize initializes the Writer.
func (w *Writer) Initialize() {
	w.bufw = bufio.NewWriter(w.BW)
	w.chunkSize = 128
	w.chunkStreams = make(map[byte]*writerChunkStream)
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

// SetChunkSize sets the maximum chunk size.
func (w *Writer) SetChunkSize(v uint32) {
	w.mutex.Lock()
	defer w.mutex.Unlock()

	w.chunkSize = v
}

// SetWindowAckSize sets the window acknowledgement size.
func (w *Writer) SetWindowAckSize(v uint32) {
	w.mutex.Lock()
	defer w.mutex.Unlock()

	w.ackWindowSize = v
}

// SetAcknowledgeValue sets the acknowledge sequence number.
func (w *Writer) SetAcknowledgeValue(v uint32) {
	w.mutex.Lock()
	defer w.mutex.Unlock()

	w.AckValue = v
}

// Write writes a Message. It is safe to call it concurrently.
func (w *Writer) Write(msg *Message) error {
	return w.WriteWithPayload(msg, nil)
}

// WriteWithPayload writes msg.Body followed by payload as a single message.
// Both slices are borrowed for the duration of this call only.
func (w *Writer) WriteWithPayload(msg *Message, payload []byte) error {
	return w.write(msg, payload, true)
}

// WriteBuffered appends a control message without forcing a flush. The caller
// must serialize the entire group and end it with Write before any read.
func (w *Writer) WriteBuffered(msg *Message) error {
	return w.write(msg, nil, false)
}

func (w *Writer) write(msg *Message, payload []byte, flush bool) error {
	w.mutex.Lock()
	defer w.mutex.Unlock()

	wc, ok := w.chunkStreams[msg.ChunkStreamID]
	if !ok {
		wc = &writerChunkStream{mw: w}
		w.chunkStreams[msg.ChunkStreamID] = wc
	}

	if err := wc.writeMessage(msg, payload); err != nil {
		return err
	}
	if flush {
		return w.bufw.Flush()
	}
	return nil
}
