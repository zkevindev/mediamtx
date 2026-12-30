package rtsp

import (
	"encoding/binary"
	"io"
	"net"
	"sync"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
)

const (
	maxBatchSize  = 32 * 1024
	maxBatchDelay = 2 * time.Millisecond
)

type batchListener struct{ net.Listener }

func (l batchListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &batchConn{Conn: c}, nil
}

// gortsplib writes one complete interleaved frame per Write. Coalesce adjacent
// fragments without changing the RTP headers, RTCP ordering or framing.
type batchConn struct {
	net.Conn
	mu    sync.Mutex
	video map[uint32]uint8
	buf   []byte
	timer *time.Timer
	err   error
}

func (c *batchConn) setMedias(stats *gortsplib.SessionStats) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if stats == nil {
		c.video = nil
		return
	}
	// Audio and video frequently both use PT 96 on distinct tracks.
	// Use the local SSRC assigned at SETUP to distinguish them.
	c.video = make(map[uint32]uint8)
	for _, m := range stats.Medias {
		for f, info := range m.Formats {
			switch f.(type) {
			case *format.H264, *format.H265:
				if pt := f.PayloadType(); pt >= 96 && pt < 128 {
					c.video[info.LocalSSRC] = pt
				}
			}
		}
	}
}

func (c *batchConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return 0, c.err
	}

	// Only negotiated dynamic video payload types. RTCP packet types
	// 192..223 cannot match. All other writes are ordering barriers.
	video := len(p) >= 16 && p[0] == base.InterleavedFrameMagicByte &&
		int(binary.BigEndian.Uint16(p[2:])) == len(p)-4 && p[4]>>6 == 2 &&
		p[5]&127 >= 96 && c.video[binary.BigEndian.Uint32(p[12:])] == p[5]&127
	if len(c.buf) != 0 && (!video || len(c.buf)+len(p) > maxBatchSize ||
		c.buf[1] != p[1] || binary.BigEndian.Uint64(c.buf[8:]) != binary.BigEndian.Uint64(p[8:])) {
		if err := c.flush(); err != nil {
			return 0, err
		}
	}

	if len(c.buf) == 0 {
		if !video || p[5]&0x80 != 0 || len(p) >= maxBatchSize {
			return c.Conn.Write(p)
		}
		if c.buf == nil {
			c.buf = make([]byte, 0, maxBatchSize)
		}
		// Do not hold a partial frame indefinitely if the marker is lost.
		var timer *time.Timer
		timer = time.AfterFunc(maxBatchDelay, func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			if c.timer == timer {
				if err := c.flush(); err != nil {
					c.Conn.Close() // interrupt the read loop on asynchronous write errors
				}
			}
		})
		c.timer = timer
	}
	c.buf = append(c.buf, p...)
	if p[5]&0x80 != 0 {
		if err := c.flush(); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

// Caller holds mu and has a non-empty batch.
func (c *batchConn) flush() error {
	c.timer.Stop()
	c.timer = nil
	n, err := c.Conn.Write(c.buf)
	if err == nil && n != len(c.buf) {
		err = io.ErrShortWrite
	}
	c.buf = c.buf[:0]
	c.err = err
	return err
}

func (c *batchConn) Close() error {
	// Close first to unblock a concurrent flush stalled on a slow client.
	err := c.Conn.Close()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	c.buf = nil
	c.err = net.ErrClosed
	return err
}

// SupportsRTPBuffers restricts scatter/gather to bare TCP. Packet capture
// and proxy wrappers must still see complete, contiguous writes.
func (c *batchConn) SupportsRTPBuffers() bool {
	_, ok := c.Conn.(*net.TCPConn)
	return ok
}

// WriteRTPBuffers keeps vector writes ordered with pending fragments and RTCP.
func (c *batchConn) WriteRTPBuffers(parts *net.Buffers) (int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return 0, c.err
	}
	if len(c.buf) != 0 {
		if err := c.flush(); err != nil {
			return 0, err
		}
	}
	return parts.WriteTo(c.Conn)
}
