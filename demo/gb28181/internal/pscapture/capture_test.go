//go:build gb35114

package pscapture

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/pion/rtp"
)

func TestCapture(t *testing.T) {
	framed := func(seq uint16, end bool, payload []byte) []byte {
		b, err := (&rtp.Packet{Header: rtp.Header{Version: 2, SSRC: ssrc, PayloadType: payloadType, SequenceNumber: seq,
			Marker: end}, Payload: payload}).Marshal()
		if err != nil {
			t.Fatal(err)
		}
		return append(binary.BigEndian.AppendUint16(nil, uint16(len(b))), b...)
	}
	parts := [][]byte{{0, 0}, framed(65534, true, []byte{9, 8, 7}), framed(65535, false, []byte{0, 0, 1}),
		framed(0, false, []byte{0xba, 4}), framed(1, true, []byte{1, 2, 3}), framed(2, true, []byte{4, 5})}
	data := bytes.Join(parts, nil)
	want := []byte{0, 0, 1, 0xba, 4, 1, 2, 3, 4, 5}
	var out bytes.Buffer
	n, err := (&Reader{src: bytes.NewReader(data)}).Capture(&out, 2, len(want))
	if err != nil || n != len(want) || !bytes.Equal(out.Bytes(), want) {
		t.Fatalf("recorded %x, %v", out.Bytes(), err)
	}
	for i := range data {
		if _, err = (&Reader{src: bytes.NewReader(data[:i])}).Capture(&out, 2, len(want)); err == nil {
			t.Fatalf("accepted truncated frame at %d", i)
		}
	}
	if _, err = (&Reader{src: bytes.NewReader(data)}).Capture(&out, 2, len(want)-1); err == nil {
		t.Fatal("ignored recording limit")
	}
	// The second capture must check the boundary with the previous one.
	parts[5] = framed(3, true, []byte{4, 5})
	r := &Reader{src: bytes.NewReader(bytes.Join(parts, nil))}
	if _, err = r.Capture(&out, 1, len(want)); err != nil {
		t.Fatal(err)
	}
	if _, err = r.Capture(&out, 1, len(want)); err == nil {
		t.Fatal("ignored discontinuity between samples")
	}
	parts[4] = nil
	if _, err = (&Reader{src: bytes.NewReader(bytes.Join(parts, nil))}).Capture(&out, 1, len(want)); err == nil {
		t.Fatal("accepted sequence gap")
	}
}
