package gb28181

import (
	"bytes"
	"encoding/binary"
	"io"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/require"
)

func TestTCPPacketReader(t *testing.T) {
	for _, tc := range []struct {
		name string
		wrap func(io.Reader) io.Reader
	}{
		{"burst", func(r io.Reader) io.Reader { return r }},
		{"split", iotest.OneByteReader},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var data []byte
			packets := [][]byte{{1}, bytes.Repeat([]byte{2}, 1400), bytes.Repeat([]byte{3}, 65535), {4, 5}}
			for _, pkt := range packets {
				data = append(data, 0, 0)
				data = binary.BigEndian.AppendUint16(data, uint16(len(pkt)))
				data = append(data, pkt...)
			}
			r := newTCPPacketReader(tc.wrap(bytes.NewReader(data)))
			for _, want := range packets {
				got, err := r.read()
				require.NoError(t, err)
				require.Equal(t, want, got)
			}
			_, err := r.read()
			require.ErrorIs(t, err, io.EOF)
		})
	}

	for _, data := range [][]byte{{0}, {0, 3, 1}, {0xff, 0xff, 1}} {
		r := newTCPPacketReader(bytes.NewReader(data))
		pkt, err := r.read()
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		require.Nil(t, pkt)
	}
}
