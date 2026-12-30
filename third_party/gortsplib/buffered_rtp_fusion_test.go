package gortsplib

import (
	"bufio"
	"bytes"
	"testing"

	"github.com/pion/rtp"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/conn"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
)

func TestFusionBufferedRTP(t *testing.T) {
	ss := &ServerSession{}
	track := func() *bufferedRTP {
		return &bufferedRTP{cb: func(pkt *rtp.Packet) (bool, bool) { return !pkt.Marker, pkt.Marker }}
	}
	a, b := track(), track()
	first, second := make([]byte, 1472), make([]byte, 1472)
	a.deliver(ss, &rtp.Packet{}, first)
	b.deliver(ss, &rtp.Packet{}, second)
	require.Nil(t, ss.takeTCPBuffer(1472))
	end := &rtp.Packet{Header: rtp.Header{Marker: true}}
	a.deliver(ss, end, nil)
	require.Nil(t, ss.takeTCPBuffer(1471))
	require.Nil(t, ss.takeTCPBuffer(128))

	var wire bytes.Buffer
	for _, v := range []byte{1, 2} {
		data, err := (base.InterleavedFrame{Channel: 4, Payload: bytes.Repeat([]byte{v}, 1472)}).Marshal()
		require.NoError(t, err)
		wire.Write(data)
	}
	c := conn.NewConn(bufio.NewReaderSize(&wire, 32), nil)
	msg, err := c.ReadWithBuffer(ss.takeTCPBuffer)
	require.NoError(t, err)
	fr := msg.(*base.InterleavedFrame)
	require.Equal(t, 4, fr.Channel)
	require.Same(t, &first[0], &fr.Payload[0])
	require.Nil(t, ss.takeTCPBuffer(1472))
	_, err = c.ReadWithBuffer(ss.takeTCPBuffer)
	require.NoError(t, err)
	require.Equal(t, bytes.Repeat([]byte{1}, 1472), first)
	b.deliver(ss, end, nil)
	require.Same(t, &second[0], &ss.takeTCPBuffer(1472)[0])

	for _, n := range []int{0, 100, 2049, 65535} {
		a.deliver(ss, &rtp.Packet{}, make([]byte, n))
	}
	require.Empty(t, a.pending)
	for range 2 * maxTCPBuffers {
		a.deliver(ss, &rtp.Packet{}, make([]byte, 1472))
	}
	require.Len(t, a.pending, maxTCPBuffers)
	a.deliver(ss, end, nil)
	require.Empty(t, a.pending)
	require.Len(t, ss.tcpBuffers, maxTCPBuffers)
}

func TestFusionBufferedRTPRegistration(t *testing.T) {
	medi := &description.Media{}
	f := &format.H264{PayloadTyp: 96}
	st := &serverSessionFormat{}
	ss := &ServerSession{
		setuppedTransport: &SessionTransport{Protocol: ProtocolUDP},
		setuppedMedias: map[*description.Media]*serverSessionMedia{
			medi: {formats: map[uint8]*serverSessionFormat{96: st}},
		},
	}
	calls := 0
	cb := func(*rtp.Packet) (bool, bool) { calls++; return true, true }
	ss.OnPacketRTPBuffered(medi, f, cb)
	require.Nil(t, st.bufferedRTP)
	st.onPacketRTP(&rtp.Packet{})
	require.Equal(t, 1, calls)
	ss.setuppedTransport.Protocol = ProtocolTCP
	ss.OnPacketRTPBuffered(medi, f, cb)
	require.NotNil(t, st.bufferedRTP)
	ss.OnPacketRTP(medi, f, func(*rtp.Packet) {})
	require.Nil(t, st.bufferedRTP)
}

// BenchmarkFusionInterleavedRead isolates TCP framing and buffer management.
// Each group contains ten full-size fragments and one short tail.
func BenchmarkFusionInterleavedRead(b *testing.B) {
	var data []byte
	for i := range 11 {
		n := 1472
		if i == 10 {
			n = 450
		}
		fr, err := (base.InterleavedFrame{Payload: make([]byte, n)}).Marshal()
		require.NoError(b, err)
		data = append(data, fr...)
	}
	for _, mode := range []string{"owned", "borrowed"} {
		b.Run(mode, func(b *testing.B) {
			var input bytes.Reader
			c := conn.NewConn(bufio.NewReader(&input), nil)
			ss := &ServerSession{}
			track := bufferedRTP{cb: func(pkt *rtp.Packet) (bool, bool) { return !pkt.Marker, pkt.Marker }}
			var pkt rtp.Packet
			b.ReportAllocs()
			b.SetBytes(int64(len(data)))
			for b.Loop() {
				input.Reset(data)
				for i := range 11 {
					if mode == "owned" {
						if _, err := c.Read(); err != nil {
							b.Fatal(err)
						}
						continue
					}
					msg, err := c.ReadWithBuffer(ss.takeTCPBuffer)
					if err != nil {
						b.Fatal(err)
					}
					pkt.Marker = i == 10
					track.deliver(ss, &pkt, msg.(*base.InterleavedFrame).Payload)
				}
			}
		})
	}
}
