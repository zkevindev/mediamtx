package gortsplib

import (
	"bytes"
	"encoding/binary"
	"reflect"
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/gortsplib/v5/internal/bytecounter"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/rtpsender"
)

func TestFusionBatchPromotion(t *testing.T) {
	out := &fusionSink{vector: true}
	ss := &ServerSession{s: &Server{MaxPacketSize: 1450},
		tcpConn: &ServerConn{nconn: out, bc: bytecounter.New(out, nil, nil)}}
	sender := &rtpsender.Sender{}
	sender.Initialize()
	defer sender.Close()
	f := &serverSessionFormat{ssm: &serverSessionMedia{ss: ss, tcpChannel: 6},
		format: &format.H264{PayloadTyp: 96}, localSSRC: 777, rtpSender: sender}
	b := &interleavedBatch{vector: ss.tcpConn.bc.RTPBufferWriter()}
	defer b.release()
	var want []byte
	for _, count := range []int{1, 1, 4} {
		var packets []*rtp.Packet
		for i := range count {
			p := &rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 96, SSRC: 777,
				SequenceNumber: uint16(i)}, Payload: bytes.Repeat([]byte{byte(0x41 + i)}, 1100)}
			packets = append(packets, p)
			wire, err := p.Marshal()
			require.NoError(t, err)
			want = append(want, '$', 6)
			want = binary.BigEndian.AppendUint16(want, uint16(len(wire)))
			want = append(want, wire...)
		}
		require.NoError(t, b.appendPackets(f, packets, 0, time.Now()))
	}
	require.Equal(t, 9, b.count)
	require.NoError(t, b.flush(ss))
	require.Equal(t, want, out.data.Bytes())
	require.Equal(t, 1, out.writes)
}

func BenchmarkFusionBatchStorage(b *testing.B) {
	var slot *interleavedBatch
	b.ReportAllocs()
	for b.Loop() {
		slot = new(interleavedBatch)
	}
	b.ReportMetric(float64(reflect.TypeOf(*slot).Size()), "B/batch")
}
