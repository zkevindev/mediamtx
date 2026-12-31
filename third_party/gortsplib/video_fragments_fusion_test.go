package gortsplib

import (
	"bytes"
	"encoding/binary"
	"io"
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/gortsplib/v5/internal/bytecounter"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph264"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph265"
	"github.com/bluenviron/gortsplib/v5/pkg/rtpsender"
)

func TestFusionVideoFragments(t *testing.T) {
	for _, vector := range []bool{true, false} {
		for _, header := range [][]byte{{0x41}, {0x03, 0x0a}} {
			for _, limit := range []int{1438, 64, 4084, 8180} {
				for _, size := range []int{limit, limit + 1, len(header) + 2*(limit-len(header)-1), 71001} {
					testFusionVideoFragments(t, vector, header, limit, size)
				}
				if limit > 1438 {
					testFusionVideoFragments(t, vector, header, limit, limit-1)
				}
			}
		}
	}
}

func testFusionVideoFragments(t *testing.T, vector bool, header []byte, limit, size int) {
	t.Helper()
	out := &fusionSink{vector: vector}
	ss := &ServerSession{s: &Server{MaxPacketSize: 1450}, tcpConn: &ServerConn{nconn: out, bc: bytecounter.New(out, nil, nil)}, setuppedTransport: &SessionTransport{Protocol: ProtocolTCP}}
	media := &description.Media{Type: description.MediaTypeVideo}
	sm := &serverSessionMedia{ss: ss, tcpChannel: 4}
	ss.setuppedMedias = map[*description.Media]*serverSessionMedia{media: sm}
	sender := &rtpsender.Sender{}
	sender.Initialize()
	defer sender.Close()
	f := &serverSessionFormat{ssm: sm, localSSRC: 456, rtpSender: sender}
	sm.formats = map[uint8]*serverSessionFormat{97: f}
	b := &interleavedBatch{vector: ss.tcpConn.bc.RTPBufferWriter()}
	q := &playbackQueue{session: ss, batch: b}
	if limit > 1438 {
		q.packetSize = limit + 12
	}
	seq := uint16(65535)
	ts := uint32(0x12345678)
	nalu := make([]byte, size)
	for i := range nalu {
		nalu[i] = byte(i)
	}
	copy(nalu, header)
	original := bytes.Clone(nalu)
	var enc interface {
		Init() error
		Encode([][]byte) ([]*rtp.Packet, error)
	}
	if len(header) == 1 {
		f.format = &format.H264{PayloadTyp: 97, PacketizationMode: 1}
		enc = &rtph264.Encoder{PayloadType: 97, SSRC: &f.localSSRC, InitialSequenceNumber: &seq, PayloadMaxSize: limit, PacketizationMode: 1}
	} else {
		f.format = &format.H265{PayloadTyp: 97}
		enc = &rtph265.Encoder{PayloadType: 97, SSRC: &f.localSSRC, InitialSequenceNumber: &seq, PayloadMaxSize: limit}
	}
	require.NoError(t, enc.Init())
	pkts, err := enc.Encode([][]byte{nalu})
	require.NoError(t, err)
	var expected []byte
	for _, pkt := range pkts {
		pkt.Timestamp = ts
		require.False(t, f.format.PTSEqualsDTS(pkt))
		data, err := pkt.Marshal()
		require.NoError(t, err)
		expected = append(expected, '$', 4)
		expected = binary.BigEndian.AppendUint16(expected, uint16(len(data)))
		expected = append(expected, data...)
	}
	now := time.Now()
	sender.ProcessPacket(&rtp.Packet{Header: rtp.Header{SSRC: f.localSSRC, Timestamp: 999}}, now, true)
	require.NoError(t, q.writeFragments(media, 97, nalu, limit, ts, seq, now.Add(time.Second)))
	require.Equal(t, expected, out.data.Bytes())
	require.Equal(t, original, nalu)
	if vector {
		offset := len(header)
		if size < limit {
			offset = 0
		}
		require.Same(t, &nalu[offset], out.firstPayload)
	}
	require.EqualValues(t, len(expected)-4*len(pkts), sm.bytesSent.Load())
	require.EqualValues(t, len(expected), ss.tcpConn.bc.BytesSent())
	stats := sender.Stats()
	require.EqualValues(t, len(pkts)+1, stats.Sent)
	require.Equal(t, seq+uint16(len(pkts)-1), stats.LastSequenceNumber)
	require.EqualValues(t, 999, stats.LastRTP)
	require.Equal(t, now, stats.LastNTP)
	require.ErrorIs(t, q.writeFragments(media, 97, nalu, max(1450, limit+1), ts, seq, now), io.ErrShortBuffer)
	require.ErrorIs(t, q.writeFragments(media, 97, nalu, 3, ts, seq, now), io.ErrShortBuffer)
	q.started = false
	out.short = true
	require.ErrorIs(t, q.writeFragments(media, 97, nalu, limit, ts, seq, now), io.ErrShortWrite)
	require.Zero(t, b.size)
	require.Zero(t, b.count)
}

func TestFusionIdleVideo(t *testing.T) {
	media := &description.Media{Type: description.MediaTypeVideo}
	st := &ServerStream{Server: &Server{MaxPacketSize: 1450}, activeUnicastReaders: make(map[*ServerSession]struct{})}
	sf := &serverStreamFormat{format: &format.H264{PayloadTyp: 96}}
	sm := &serverStreamMedia{st: st, media: media, formats: map[uint8]*serverStreamFormat{96: sf}}
	st.medias = map[*description.Media]*serverStreamMedia{media: sm}
	now := time.Now()
	require.True(t, st.TryUpdateIdleVideo(media, 96, 1450, 65535, 90000, now))
	require.EqualValues(t, 0, *sf.rtpInfoEntry(now).SequenceNumber)
	require.EqualValues(t, 81000, *sf.rtpInfoEntry(now).Timestamp)
	require.Zero(t, sf.stats().OutboundRTPPackets)
	require.False(t, st.TryUpdateIdleVideo(media, 96, 1451, 1, 1, now))
	sm.multicastWriter = &serverMulticastWriterMedia{}
	require.False(t, st.TryUpdateIdleVideo(media, 96, 1450, 1, 1, now))
	sm.multicastWriter = nil
	st.activeUnicastReaders[&ServerSession{}] = struct{}{}
	require.False(t, st.TryUpdateIdleVideo(media, 96, 1450, 1, 1, now))
	require.EqualValues(t, 0, *sf.rtpInfoEntry(now).SequenceNumber)
}
