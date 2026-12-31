package rawmessage

import (
	"fmt"
	"io"
	"net"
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

// A typical video chunk is larger than the 4 KiB write buffer. On plain TCP
// connections writev avoids copying; on non-writev writers (e.g. TLS), coalesce
// chunks up to 32 KiB without retaining a large buffer per writer.
const (
	initialWriteBufSize = 1024
	defaultWriteBufSize = 4 * 1024
	maxChunkBuffer      = 32 * 1024
)

var chunkBufferPool = sync.Pool{New: func() any { return new([maxChunkBuffer]byte) }}

type buffersWriter interface {
	WriteBuffers(*net.Buffers) (int64, error)
}

func writeFull(w io.Writer, p []byte) error {
	n, err := w.Write(p)
	if err != nil {
		return err
	}
	if n != len(p) {
		return io.ErrShortWrite
	}
	return nil
}

func (wc *writerChunkStream) writeChunk(n int, prefix, body []byte) error {
	// check if we received an acknowledge
	if wc.mw.CheckAcknowledge && wc.mw.ackWindowSize != 0 {
		diff := uint32(wc.mw.BCW.Count()) - wc.mw.AckValue

		if diff > (wc.mw.ackWindowSize * 3 / 2) {
			return fmt.Errorf("no acknowledge received within window")
		}
	}

	mw := wc.mw
	size := n + len(prefix) + len(body)

	if len(mw.buf)+size <= defaultWriteBufSize {
		// A few queued AAC frames usually fit in 1 KiB. Preserve the
		// original flush threshold and grow only for larger batches.
		if len(mw.buf)+size > cap(mw.buf) {
			buf := make([]byte, len(mw.buf), defaultWriteBufSize)
			copy(buf, mw.buf)
			mw.buf = buf
		}
		mw.buf = append(mw.buf, mw.headerBuf[:n]...)
		if len(prefix) != 0 {
			mw.buf = append(mw.buf, prefix...)
		}
		if len(body) != 0 {
			mw.buf = append(mw.buf, body...)
		}
		return nil
	}

	// On writers that support writev (plain TCP *net.TCPConn via bytecounter),
	// flush any buffered bytes together with header, prefix and body in one
	// vectored syscall without copying the media payload.
	if mw.bwv != nil {
		// Usually the pending audio, header and codec prefix fit together.
		// Keep large control bodies and a full buffer on the split path.
		bufs := mw.vec[:0]
		if len(body) != 0 && len(mw.buf)+n+len(prefix) <= cap(mw.buf) {
			mw.buf = append(mw.buf, mw.headerBuf[:n]...)
			mw.buf = append(mw.buf, prefix...)
			bufs = append(bufs, mw.buf, body)
		} else {
			if len(mw.buf) != 0 {
				bufs = append(bufs, mw.buf)
			}
			bufs = append(bufs, mw.headerBuf[:n])
			if len(prefix) != 0 {
				bufs = append(bufs, prefix)
			}
			if len(body) != 0 {
				bufs = append(bufs, body)
			}
		}

		err := mw.writeBuffers(bufs)
		mw.buf = mw.buf[:0]
		return err
	}

	if len(mw.buf) != 0 {
		if err := writeFull(mw.BW, mw.buf); err != nil {
			mw.buf = mw.buf[:0]
			return err
		}
		mw.buf = mw.buf[:0]
	}

	if size > defaultWriteBufSize && size <= maxChunkBuffer {
		buf := chunkBufferPool.Get().(*[maxChunkBuffer]byte)
		copy(buf[:], mw.headerBuf[:n])
		copy(buf[n:], prefix)
		copy(buf[n+len(prefix):], body)
		err := writeFull(mw.BW, buf[:size])
		chunkBufferPool.Put(buf)
		return err
	}

	if err := writeFull(mw.BW, mw.headerBuf[:n]); err != nil {
		return err
	}
	if len(prefix) != 0 {
		if err := writeFull(mw.BW, prefix); err != nil {
			return err
		}
	}
	return writeFull(mw.BW, body)
}

// Continuations of one message have identical headers. Keep their vector
// bounded even for a large key frame, and share scratch space across writers.
type chunkBatch struct {
	header [5]byte
	vec    [34][]byte // bounded vector including pending audio and a codec prefix
}

var chunkBatchPool = sync.Pool{New: func() any { return new(chunkBatch) }}

func (wc *writerChunkStream) writeFragments(n int, cont chunk.Chunk3, extended bool, prefix, payload []byte) error {
	w := wc.mw
	batch := chunkBatchPool.Get().(*chunkBatch)
	defer chunkBatchPool.Put(batch)
	h := cont.MarshalHeaderTo(batch.header[:], extended)
	vec := batch.vec[:0]
	if len(w.buf) != 0 {
		vec = append(vec, w.buf)
		w.buf = w.buf[:0]
	}
	vec = append(vec, w.headerBuf[:n])
	if len(prefix) != 0 {
		vec = append(vec, prefix)
	}
	first := int(w.chunkSize) - len(prefix)
	vec = append(vec, payload[:first])
	payload = payload[first:]
	for len(payload) != 0 {
		for len(payload) != 0 && len(vec)+2 <= cap(vec) {
			size := min(len(payload), int(w.chunkSize))
			vec = append(vec, batch.header[:h], payload[:size])
			payload = payload[size:]
		}
		if err := w.writeBuffers(vec); err != nil {
			return err
		}
		vec = vec[:0]
	}
	return nil
}

func (w *Writer) writeBuffers(bufs net.Buffers) error {
	// WriteBuffers can advance the slice even on error. Clear the
	// original slots so the writer never retains a borrowed AU.
	w.bufs = bufs
	_, err := w.bwv.WriteBuffers(&w.bufs)
	w.bufs = nil
	clear(bufs)
	return err
}

func (wc *writerChunkStream) writeMessage(msg *Message, payload []byte) error {
	bodyLen := uint32(len(msg.Body) + len(payload))
	prefix := msg.Body

	// Round to milliseconds before computing timestamp deltas.
	timestamp := int64(msg.Timestamp / time.Millisecond)

	// Zero is valid for both fields. Track presence separately so that
	// the first packet and a timestamp rollback still use a full header.
	timestampDelta := timestamp - wc.lastTimestamp
	hasDelta := wc.hasTimestamp && timestampDelta >= 0

	cont := chunk.Chunk3{ChunkStreamID: msg.ChunkStreamID, ExtendedTimestamp: wc.extendedTimestamp}
	extended := wc.hasExtendedTimestamp
	var n int
	switch {
	case !hasDelta || wc.lastMessageStreamID != msg.MessageStreamID:
		ts := uint32(timestamp)
		n = chunk.Chunk0{
			ChunkStreamID:   msg.ChunkStreamID,
			Timestamp:       ts,
			Type:            msg.Type,
			MessageStreamID: msg.MessageStreamID,
			BodyLen:         bodyLen,
		}.MarshalHeaderTo(wc.mw.headerBuf[:], wc.hasExtendedTimestamp)
		extended = ts >= 0xFFFFFF
		cont.ExtendedTimestamp = ts

	case wc.lastType != msg.Type || wc.lastBodyLen != bodyLen:
		ts := uint32(timestampDelta)
		n = chunk.Chunk1{
			ChunkStreamID:  msg.ChunkStreamID,
			TimestampDelta: ts,
			Type:           msg.Type,
			BodyLen:        bodyLen,
		}.MarshalHeaderTo(wc.mw.headerBuf[:], wc.hasExtendedTimestamp)
		extended = ts >= 0xFFFFFF
		cont.ExtendedTimestamp = ts

	case !wc.hasDelta || wc.lastTimestampDelta != timestampDelta:
		ts := uint32(timestampDelta)
		n = chunk.Chunk2{
			ChunkStreamID:  msg.ChunkStreamID,
			TimestampDelta: ts,
		}.MarshalHeaderTo(wc.mw.headerBuf[:], wc.hasExtendedTimestamp)
		extended = ts >= 0xFFFFFF
		cont.ExtendedTimestamp = ts

	default:
		n = cont.MarshalHeaderTo(wc.mw.headerBuf[:], extended)
	}

	w := wc.mw
	// Only batch media with a complete prefix in the first chunk. ACK
	// windows must still be checked between individual chunks.
	if bodyLen > w.chunkSize && w.chunkSize >= defaultWriteBufSize &&
		uint32(len(prefix)) < w.chunkSize && w.batchFragments && !w.CheckAcknowledge {
		if err := wc.writeFragments(n, cont, extended, prefix, payload); err != nil {
			return err
		}
	} else {
		for {
			// A negotiated chunk size may even split the prefix itself.
			headLen := min(uint32(len(prefix)), w.chunkSize)
			dataLen := min(uint32(len(payload)), w.chunkSize-headLen)
			if err := wc.writeChunk(n, prefix[:headLen], payload[:dataLen]); err != nil {
				return err
			}
			prefix, payload = prefix[headLen:], payload[dataLen:]
			if len(prefix) == 0 && len(payload) == 0 {
				break
			}
			n = cont.MarshalHeaderTo(w.headerBuf[:], extended)
		}
	}

	wc.hasExtendedTimestamp = extended
	wc.extendedTimestamp = cont.ExtendedTimestamp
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

	mutex          sync.Mutex
	buf            []byte
	bwv            buffersWriter
	vec            [4][]byte
	bufs           net.Buffers
	autoFlush      bool
	batchFragments bool
	headerBuf      [16]byte
	chunkSize      uint32
	ackWindowSize  uint32
	chunkStreams   [8]*writerChunkStream
	extraStreams   map[byte]*writerChunkStream
}

// Initialize initializes the Writer.
func (w *Writer) Initialize() {
	w.buf = make([]byte, 0, initialWriteBufSize)
	if bwv, ok := w.BW.(buffersWriter); ok {
		w.bwv = bwv
		capability, reports := bwv.(interface{ SupportsWritev() bool })
		w.batchFragments = !reports || capability.SupportsWritev()
	}
	w.autoFlush = true
	w.chunkSize = 128
	clear(w.chunkStreams[:])
	w.extraStreams = nil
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

// SetAutoFlush controls whether WriteWithPayload flushes buffered bytes
// immediately. Control messages written via Write always flush.
func (w *Writer) SetAutoFlush(v bool) {
	w.mutex.Lock()
	defer w.mutex.Unlock()

	w.autoFlush = v
}

// Flush writes any buffered bytes to the underlying writer.
func (w *Writer) Flush() error {
	w.mutex.Lock()
	defer w.mutex.Unlock()

	return w.flushLocked()
}

func (w *Writer) flushLocked() error {
	if len(w.buf) == 0 {
		return nil
	}
	err := writeFull(w.BW, w.buf)
	w.buf = w.buf[:0]
	return err
}

// Control, commands, audio and video normally use IDs 2 through 6.
// Keep the per-ID compression state under the writer lock, and only
// allocate a map if the peer uses other chunk streams.
func (w *Writer) chunkStream(id byte) *writerChunkStream {
	if id < byte(len(w.chunkStreams)) {
		if w.chunkStreams[id] == nil {
			w.chunkStreams[id] = &writerChunkStream{mw: w}
		}
		return w.chunkStreams[id]
	}
	if w.extraStreams == nil {
		w.extraStreams = make(map[byte]*writerChunkStream)
	}
	if w.extraStreams[id] == nil {
		w.extraStreams[id] = &writerChunkStream{mw: w}
	}
	return w.extraStreams[id]
}

// Write writes a Message. It is safe to call it concurrently.
func (w *Writer) Write(msg *Message) error {
	return w.write(msg, nil, true)
}

// WriteWithPayload writes msg.Body followed by payload as a single message.
// Both slices are borrowed for the duration of this call only.
func (w *Writer) WriteWithPayload(msg *Message, payload []byte) error {
	w.mutex.Lock()
	defer w.mutex.Unlock()

	if err := w.chunkStream(msg.ChunkStreamID).writeMessage(msg, payload); err != nil {
		return err
	}
	if w.autoFlush {
		return w.flushLocked()
	}
	return nil
}

// WriteBuffered appends a control message without forcing a flush. The caller
// must serialize the entire group and end it with Write before any read.
func (w *Writer) WriteBuffered(msg *Message) error {
	return w.write(msg, nil, false)
}

func (w *Writer) write(msg *Message, payload []byte, flush bool) error {
	w.mutex.Lock()
	defer w.mutex.Unlock()

	if err := w.chunkStream(msg.ChunkStreamID).writeMessage(msg, payload); err != nil {
		return err
	}
	if flush {
		return w.flushLocked()
	}
	return nil
}
