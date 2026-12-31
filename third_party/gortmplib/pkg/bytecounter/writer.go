package bytecounter

import (
	"io"
	"net"
	"sync/atomic"
)

// Writer allows to count written bytes.
type Writer struct {
	w     io.Writer
	count atomic.Uint64
}

// NewWriter allocates a Writer.
func NewWriter(w io.Writer) *Writer {
	return &Writer{
		w: w,
	}
}

// Write implements io.Writer.
func (w *Writer) Write(p []byte) (int, error) {
	n, err := w.w.Write(p)
	w.count.Add(uint64(n))
	return n, err
}

// SupportsWritev reports whether WriteBuffers can send the entire vector
// through a TCP socket. Other writers, including TLS, write each slice.
func (w *Writer) SupportsWritev() bool {
	_, ok := w.w.(*net.TCPConn)
	return ok
}

// WriteBuffers writes multiple slices using writev when supported by the
// underlying writer (such as *net.TCPConn).
func (w *Writer) WriteBuffers(bufs *net.Buffers) (int64, error) {
	n, err := bufs.WriteTo(w.w)
	w.count.Add(uint64(n))
	return n, err
}

// Count returns sent bytes.
func (w *Writer) Count() uint64 {
	return w.count.Load()
}

// SetCount sets sent bytes.
func (w *Writer) SetCount(v uint64) {
	w.count.Store(v)
}
