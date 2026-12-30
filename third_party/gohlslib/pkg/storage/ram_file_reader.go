package storage

import (
	"io"
)

type ramFileReader struct {
	parts   []*partRAM
	curPart int
	curPos  int
}

func (r *ramFileReader) Read(p []byte) (int, error) {
	n := 0
	lenp := len(p)

	for {
		if r.curPart >= len(r.parts) {
			return n, io.EOF
		}

		curp := r.parts[r.curPart]
		buf := curp.buffer.Bytes()

		copied := copy(p[n:], buf[r.curPos:])
		r.curPos += copied
		n += copied

		if r.curPos == len(buf) {
			r.curPart++
			r.curPos = 0
		}

		if n == lenp {
			return n, nil
		}
	}
}

// WriteTo lets io.Copy send finalized, immutable parts directly to a
// synchronous writer. Only this reader's position advances on short writes.
func (r *ramFileReader) WriteTo(w io.Writer) (int64, error) {
	var total int64
	for r.curPart < len(r.parts) {
		buf := r.parts[r.curPart].buffer.Bytes()[r.curPos:]
		if len(buf) != 0 {
			n, err := w.Write(buf)
			if n < 0 || n > len(buf) {
				return total, io.ErrShortWrite
			}
			r.curPos += n
			total += int64(n)
			if err != nil {
				return total, err
			}
			if n != len(buf) {
				return total, io.ErrShortWrite
			}
		}
		r.curPart++
		r.curPos = 0
	}
	return total, nil
}
