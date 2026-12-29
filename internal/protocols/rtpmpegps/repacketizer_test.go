package rtpmpegps

import (
	"bytes"
	"testing"

	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"
	"github.com/stretchr/testify/require"
)

func TestIsFormat(t *testing.T) {
	require.True(t, IsFormat(&format.Generic{RTPMa: "ps/90000"}))
	for _, f := range []format.Format{
		&format.Generic{RTPMa: "SVAC/90000"},
		&format.Generic{RTPMa: "PS/8000"},
		&format.Generic{RTPMa: "PS/90000/2"},
		&format.H264{PayloadTyp: 96},
	} {
		require.False(t, IsFormat(f))
	}
}

func TestRepacketizer(t *testing.T) {
	r := Repacketizer{MaxPacketSize: 100}
	in := &rtp.Packet{
		Version: 2, PayloadType: 103, SSRC: 77, SequenceNumber: 65534, Timestamp: 0xfffff000,
		Marker: true, CSRC: []uint32{1}, Padding: true, Payload: bytes.Repeat([]byte{0xdd}, 72),
	}
	in.Header.PaddingSize = 4
	require.NoError(t, in.SetExtension(1, []byte{0x01, 0x02}))
	require.Equal(t, 100, in.MarshalSize())
	out, err := r.Process([]*rtp.Packet{in})
	require.NoError(t, err)
	require.Same(t, in, out[0])

	// Only the padding crosses the limit. Removing it should suffice.
	padded := in.Clone()
	padded.Header.PaddingSize++
	out, err = r.Process([]*rtp.Packet{padded})
	require.NoError(t, err)
	require.Len(t, out, 1)
	require.False(t, out[0].Padding)
	require.Equal(t, 96, out[0].MarshalSize())
	require.True(t, padded.Padding)

	// Exercise both sequence and timestamp rollover, an input gap, and a
	// continuation packet without a marker. A second output starts independently.
	large := in.Clone()
	large.SequenceNumber++
	large.Payload = bytes.Repeat([]byte{0x01, 0xbb, 0x02, 0x1e}, 45)
	before := large.Clone()
	next := &rtp.Packet{
		Version: 2, PayloadType: 103, SSRC: 77, SequenceNumber: 1, Timestamp: 12,
		Payload: bytes.Repeat([]byte{0xff}, 89),
	}
	out, err = r.Process([]*rtp.Packet{large, next})
	require.NoError(t, err)
	require.Equal(t, before, large)
	require.Len(t, out, 5)
	for i, pkt := range out {
		require.Equal(t, []uint16{65535, 0, 1, 3, 4}[i], pkt.SequenceNumber)
		require.Equal(t, []int{100, 100, 36, 100, 13}[i], pkt.MarshalSize())
		require.Equal(t, i == 2, pkt.Marker)
		require.Equal(t, i == 0, pkt.Extension)
		require.False(t, pkt.Padding)
		require.Equal(t, uint8(103), pkt.PayloadType)
		require.Equal(t, uint32(77), pkt.SSRC)
		if i < 3 {
			require.Equal(t, large.Timestamp, pkt.Timestamp)
			require.Equal(t, large.CSRC, pkt.CSRC)
		} else {
			require.Equal(t, next.Timestamp, pkt.Timestamp)
		}
	}
	require.Equal(t, large.GetExtension(1), out[0].GetExtension(1))
	require.Equal(t, large.Payload, bytes.Join([][]byte{out[0].Payload, out[1].Payload, out[2].Payload}, nil))
	require.Equal(t, next.Payload, bytes.Join([][]byte{out[3].Payload, out[4].Payload}, nil))
	in.SequenceNumber = 2
	out, err = r.Process([]*rtp.Packet{in})
	require.NoError(t, err)
	require.Len(t, out, 1)
	require.Equal(t, uint16(5), out[0].SequenceNumber)
	require.Equal(t, in.Header.PaddingSize, out[0].Header.PaddingSize)
	require.Equal(t, in.GetExtension(1), out[0].GetExtension(1))

	other := Repacketizer{MaxPacketSize: 1452}
	out, err = other.Process([]*rtp.Packet{large})
	require.NoError(t, err)
	require.Same(t, large, out[0])
}

func TestRepacketizerLimits(t *testing.T) {
	r := Repacketizer{MaxPacketSize: 1452}
	in := &rtp.Packet{
		Version: 2, PayloadType: 103, SSRC: 77, SequenceNumber: 1, Marker: true,
		Payload: bytes.Repeat([]byte{0xa5}, 65535-12),
	}
	out, err := r.Process([]*rtp.Packet{in})
	require.NoError(t, err)
	require.Len(t, out, 46)
	var buf bytes.Buffer
	for i, pkt := range out {
		require.LessOrEqual(t, pkt.MarshalSize(), r.MaxPacketSize)
		require.Equal(t, uint16(i+1), pkt.SequenceNumber)
		require.Equal(t, i == len(out)-1, pkt.Marker)
		buf.Write(pkt.Payload)
	}
	require.Equal(t, in.Payload, buf.Bytes())

	// A large extension cannot be divided across RTP headers. Never release
	// a partial batch or advance the offset on a rejected input.
	bad := &rtp.Packet{Version: 2, Extension: true, ExtensionProfile: 0xabac, Payload: []byte{1}}
	require.NoError(t, bad.SetExtension(0, make([]byte, 1436)))
	out, err = r.Process([]*rtp.Packet{in, bad})
	require.Error(t, err)
	require.Empty(t, out)
	in.SequenceNumber++
	in.Payload = in.Payload[:1]
	out, err = r.Process([]*rtp.Packet{in})
	require.NoError(t, err)
	require.Equal(t, uint16(47), out[0].SequenceNumber)

	for _, limit := range []int{0, 12, 13} {
		small := Repacketizer{MaxPacketSize: limit}
		in.Payload = make([]byte, maxFragments+1)
		out, err = small.Process([]*rtp.Packet{in})
		require.Error(t, err)
		require.Empty(t, out)
	}
}
