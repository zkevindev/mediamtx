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

const (
	maxBodySize       = 10 * 1024 * 1024
	maxDirectBodySize = 64 * 1024
)

// Only private assembly blocks can be recycled. The returned message can
// outlive the reader and must always have its own backing array.
type bodyBlock [maxDirectBodySize]byte

var bodyBlockPool = sync.Pool{New: func() any { return new(bodyBlock) }}

type readerChunkStream struct {
	mr                    *Reader
	curTimestamp          uint32
	curTimestampAvailable bool
	curType               uint8
	curMessageStreamID    uint32
	curBodyLen            uint32
	curBodyFragments      []*bodyBlock
	curBody               []byte
	curBodyRecv           uint32
	curTimestampDelta     uint32
	hasExtendedTimestamp  bool
}

// Pass nil on abort. On completion copy only the declared body length,
// excluding stale bytes beyond the last fragment.
func (rc *readerChunkStream) releaseFragments(dst []byte) {
	for i, block := range rc.curBodyFragments {
		if len(dst) > 0 {
			dst = dst[copy(dst, block[:]):]
		}
		rc.curBodyFragments[i] = nil
		bodyBlockPool.Put(block)
	}
	rc.curBodyFragments = rc.curBodyFragments[:0]
}

func (rc *readerChunkStream) abortMessage() {
	rc.curBodyLen = 0
	rc.curBody = nil
	rc.releaseFragments(nil)
	rc.curBodyRecv = 0
}

func (rc *readerChunkStream) checkAck() error {
	if rc.mr.ackWindowSize != 0 {
		count := uint32(rc.mr.BCR.Count())
		diff := count - rc.mr.LastAckCount

		if diff > rc.mr.ackWindowSize {
			err := rc.mr.OnAckNeeded(count)
			if err != nil {
				return err
			}

			rc.mr.LastAckCount += rc.mr.ackWindowSize
		}
	}

	return nil
}

func (rc *readerChunkStream) readHeader(typ byte) error {
	if typ != 0 && !rc.curTimestampAvailable {
		return fmt.Errorf("received type %d chunk without previous chunk", typ)
	}
	if typ != 3 && rc.curBodyRecv != 0 {
		return fmt.Errorf("received type %d chunk but expected type 3 chunk", typ)
	}

	r := rc.mr
	switch typ {
	case 0:
		var c chunk.Chunk0
		if err := c.ReadHeader(r.bufr, &r.header); err != nil {
			return err
		}
		rc.curMessageStreamID = c.MessageStreamID
		rc.curType = c.Type
		rc.curTimestamp = c.Timestamp
		rc.curTimestampAvailable = true
		rc.curTimestampDelta = 0
		rc.curBodyLen = c.BodyLen
		rc.hasExtendedTimestamp = c.Timestamp >= 0xFFFFFF

	case 1:
		var c chunk.Chunk1
		if err := c.ReadHeader(r.bufr, &r.header); err != nil {
			return err
		}
		rc.curType = c.Type
		rc.curTimestamp += c.TimestampDelta
		rc.curTimestampDelta = c.TimestampDelta
		rc.curBodyLen = c.BodyLen
		rc.hasExtendedTimestamp = c.TimestampDelta >= 0xFFFFFF

	case 2:
		var c chunk.Chunk2
		if err := c.ReadHeader(r.bufr, &r.header); err != nil {
			return err
		}
		rc.curTimestamp += c.TimestampDelta
		rc.curTimestampDelta = c.TimestampDelta
		rc.hasExtendedTimestamp = c.TimestampDelta >= 0xFFFFFF

	default:
		// The basic header was already checked. A continuation consumes
		// the extended timestamp but does not advance the media clock.
		if rc.hasExtendedTimestamp {
			if _, err := io.ReadFull(r.bufr, r.header[:4]); err != nil {
				return err
			}
		}
		if rc.curBodyRecv == 0 {
			rc.curTimestamp += rc.curTimestampDelta
		}
	}
	if rc.curBodyLen > maxBodySize {
		return fmt.Errorf("body size (%d) exceeds maximum (%d)", rc.curBodyLen, maxBodySize)
	}
	return nil
}

// Read directly into the final, independently owned sample, even for the
// first chunk. For large fragmented messages grow in bounded blocks instead
// of reserving the declared length or allocating one slice per tiny chunk.
func (rc *readerChunkStream) readBody() error {
	n := min(rc.curBodyLen-rc.curBodyRecv, rc.mr.chunkSize)
	if rc.curBodyRecv == 0 && (rc.curBodyLen <= maxDirectBodySize || n == rc.curBodyLen) {
		rc.curBody = make([]byte, rc.curBodyLen)
	}
	if rc.curBody != nil {
		if _, err := io.ReadFull(rc.mr.bufr, rc.curBody[rc.curBodyRecv:rc.curBodyRecv+n]); err != nil {
			return err
		}
		rc.curBodyRecv += n
	} else {
		for n > 0 {
			offset := rc.curBodyRecv % maxDirectBodySize
			if offset == 0 {
				block := bodyBlockPool.Get().(*bodyBlock)
				rc.curBodyFragments = append(rc.curBodyFragments, block)
			}
			block := rc.curBodyFragments[len(rc.curBodyFragments)-1]
			part := min(n, uint32(len(block))-offset)
			if _, err := io.ReadFull(rc.mr.bufr, block[offset:offset+part]); err != nil {
				return err
			}
			rc.curBodyRecv += part
			n -= part
		}
	}
	return rc.checkAck()
}

// Reader is a raw message reader.
type Reader struct {
	BR           io.Reader
	BCR          *bytecounter.Reader
	OnAckNeeded  func(uint32) error
	LastAckCount uint32

	bufr          *bufio.Reader
	chunkSize     uint32
	ackWindowSize uint32
	header        [12]byte
	chunkStreams  map[byte]*readerChunkStream
}

// Initialize initializes the Reader.
func (r *Reader) Initialize() {
	// Playback peers send mostly control messages. Large chunk bodies
	// can still be read directly into the destination by bufio.Reader.
	r.bufr = bufio.NewReaderSize(r.BR, 1024)
	r.chunkSize = 128
	r.chunkStreams = make(map[byte]*readerChunkStream)
}

// NewReader allocates a Reader.
//
// Deprecated: use Initialize() instead.
func NewReader(
	br io.Reader,
	bcr *bytecounter.Reader,
	onAckNeeded func(uint32) error,
) *Reader {
	r := &Reader{
		BR:          br,
		BCR:         bcr,
		OnAckNeeded: onAckNeeded,
	}
	r.Initialize()
	return r
}

// SetChunkSize sets the maximum chunk size.
func (r *Reader) SetChunkSize(v uint32) error {
	if v == 0 {
		return fmt.Errorf("invalid chunk size: 0")
	}
	if v > maxBodySize {
		return fmt.Errorf("chunk size (%d) exceeds maximum (%d)", v, maxBodySize)
	}

	r.chunkSize = v
	return nil
}

// SetWindowAckSize sets the window acknowledgement size.
func (r *Reader) SetWindowAckSize(v uint32) {
	r.ackWindowSize = v
}

// AbortChunkStream discards any in-progress message assembly state for a chunk stream.
func (r *Reader) AbortChunkStream(v uint32) {
	if v < 2 || v > 63 {
		return
	}

	rc, ok := r.chunkStreams[byte(v)]
	if !ok || rc.curBodyRecv == 0 {
		return
	}

	rc.abortMessage()
}

// Read reads a Message.
func (r *Reader) Read() (*Message, error) {
	var msg Message
	if err := r.ReadInto(&msg); err != nil {
		return nil, err
	}
	return &msg, nil
}

// ReadInto reuses only the destination descriptor. Its previous Body is
// never overwritten and can remain in asynchronous playback queues.
func (r *Reader) ReadInto(msg *Message) error {
	for {
		byt, err := r.bufr.ReadByte()
		if err != nil {
			return err
		}

		typ := byt >> 6
		chunkStreamID := byt & 0x3F

		if chunkStreamID < 2 {
			return fmt.Errorf("extended chunk stream IDs are not supported (yet)")
		}

		rc, ok := r.chunkStreams[chunkStreamID]
		if !ok {
			rc = &readerChunkStream{mr: r}
			r.chunkStreams[chunkStreamID] = rc
		}

		if typ != 3 {
			r.bufr.UnreadByte() //nolint:errcheck
		}

		if err := rc.readHeader(typ); err != nil {
			return err
		}
		if err := rc.readBody(); err != nil {
			return err
		}
		if rc.curBodyRecv != rc.curBodyLen {
			continue
		}

		body := rc.curBody
		if body == nil {
			body = make([]byte, rc.curBodyLen)
			rc.releaseFragments(body)
		}
		rc.curBody = nil
		rc.curBodyRecv = 0

		*msg = Message{
			ChunkStreamID:   chunkStreamID,
			Timestamp:       time.Duration(rc.curTimestamp) * time.Millisecond,
			Type:            rc.curType,
			MessageStreamID: rc.curMessageStreamID,
			Body:            body,
		}
		return nil
	}
}
