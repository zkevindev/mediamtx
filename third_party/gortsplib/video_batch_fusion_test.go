package gortsplib

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/gortsplib/v5/internal/asyncprocessor"
	"github.com/bluenviron/gortsplib/v5/internal/bytecounter"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/liberrors"
	"github.com/bluenviron/gortsplib/v5/pkg/rtpsender"
)

type fusionSink struct {
	net.Conn
	data         bytes.Buffer
	writes       int
	short        bool
	vector       bool
	firstPayload *byte
}

func (s *fusionSink) SetWriteDeadline(time.Time) error { return nil }
func (s *fusionSink) Write(p []byte) (int, error) {
	s.writes++
	if s.short {
		return len(p) - 1, nil
	}
	return s.data.Write(p)
}

func (s *fusionSink) SupportsRTPBuffers() bool { return s.vector }
func (s *fusionSink) WriteRTPBuffers(parts *net.Buffers) (int64, error) {
	s.writes++
	if s.short {
		return 5, nil
	}
	if s.firstPayload == nil {
		s.firstPayload = &(*parts)[1][0]
	}
	return parts.WriteTo(&s.data)
}

func TestFusionVideoBatch(t *testing.T) {
	t.Run("contiguous", func(t *testing.T) { testFusionVideoBatch(t, false) })
	t.Run("vector", func(t *testing.T) { testFusionVideoBatch(t, true) })
}

func testFusionVideoBatch(t *testing.T, vector bool) {
	out := &fusionSink{vector: vector}
	media := &description.Media{Type: description.MediaTypeVideo}
	ss := &ServerSession{
		s:                 &Server{MaxPacketSize: 1450},
		tcpConn:           &ServerConn{nconn: out, bc: bytecounter.New(out, nil, nil)},
		setuppedTransport: &SessionTransport{Protocol: ProtocolTCP},
	}
	sm := &serverSessionMedia{ss: ss, tcpChannel: 6}
	ss.setuppedMedias = map[*description.Media]*serverSessionMedia{media: sm}
	sender := &rtpsender.Sender{}
	sender.Initialize()
	defer sender.Close()
	f := &serverSessionFormat{ssm: sm, format: &format.H264{PayloadTyp: 96}, localSSRC: 123, rtpSender: sender}
	sm.formats = map[uint8]*serverSessionFormat{96: f}
	done := make(chan error, 1)
	ss.writer = &asyncprocessor.Processor{BufferSize: 64, OnError: func(_ context.Context, err error) { done <- err }}
	ss.writer.Initialize()
	defer ss.writer.Close()

	var want []byte
	var pkts []*rtp.Packet
	seq := uint16(65530)
	for i := range 60 {
		p := &rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 96, SequenceNumber: uint16(i), SSRC: 777, Timestamp: 300, Marker: i == 59}, Payload: bytes.Repeat([]byte{0x65}, 1300)}
		pkts = append(pkts, p)
		copyPkt := *p
		copyPkt.SSRC, copyPkt.SequenceNumber = 123, seq+uint16(i)
		b, err := copyPkt.Marshal()
		require.NoError(t, err)
		want = append(want, '$', 6)
		want = binary.BigEndian.AppendUint16(want, uint16(len(b)))
		want = append(want, b...)
	}
	ntp := time.Now()
	require.NoError(t, ss.WriteRTPBatch(media, pkts, seq, ntp))
	require.ErrorIs(t, ss.WriteRTPBatch(media, pkts[:5], 0, ntp), liberrors.ErrServerWriteQueueFull{})
	require.True(t, ss.writer.Push(func() error { done <- nil; return nil }))
	ss.writer.Start()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(time.Second):
		t.Fatal("no batch")
	}
	require.Equal(t, want, out.data.Bytes())
	if vector {
		require.Equal(t, 2, out.writes)
	} else {
		require.Equal(t, 3, out.writes)
	}
	if vector {
		require.Same(t, &pkts[0].Payload[0], out.firstPayload)
	}
	require.EqualValues(t, len(want), ss.tcpConn.bc.BytesSent())
	require.EqualValues(t, len(want)-4*len(pkts), sm.bytesSent.Load())
	require.EqualValues(t, 60, sender.Stats().Sent)
	require.EqualValues(t, 53, sender.Stats().LastSequenceNumber)
	for i, p := range pkts {
		require.EqualValues(t, i, p.SequenceNumber)
		require.EqualValues(t, 777, p.SSRC)
	}
	out.short = true
	if vector {
		before := ss.tcpConn.bc.BytesSent()
		require.ErrorIs(t, (&interleavedRTP{f, pkts[:2], seq, ntp}).Run(ss.writer), io.ErrShortWrite)
		require.Equal(t, before+5, ss.tcpConn.bc.BytesSent())
	}
	require.ErrorIs(t, (&interleavedRTP{f, pkts[:1], seq, ntp}).Run(ss.writer), io.ErrShortWrite)
	ss.s.MaxPacketSize = 64
	require.Error(t, (&interleavedRTP{f, pkts[:1], seq, ntp}).Run(ss.writer))
}

func TestFusionSharedVideoBatch(t *testing.T) {
	t.Run("pooled", func(t *testing.T) { testFusionSharedVideoBatch(t, 12, 1) })
	t.Run("large", func(t *testing.T) { testFusionSharedVideoBatch(t, 40, 2) })
}

func testFusionSharedVideoBatch(t *testing.T, count, writes int) {
	t.Helper()
	media := &description.Media{Type: description.MediaTypeVideo}
	srv := &Server{MaxPacketSize: 1450, WriteQueueSize: 64}
	st := &ServerStream{Server: srv, activeUnicastReaders: make(map[*ServerSession]struct{})}
	sm := &serverStreamMedia{st: st, media: media}
	sf := &serverStreamFormat{ssm: sm, format: &format.H265{PayloadTyp: 96}, localSSRC: 777}
	sm.formats = map[uint8]*serverStreamFormat{96: sf}
	st.medias = map[*description.Media]*serverStreamMedia{media: sm}

	clients := make(map[*ServerSession]*fusionSink)
	done := make(chan error, 2)
	var last *ServerSession
	for range 2 {
		out := &fusionSink{}
		ss := &ServerSession{
			s: srv, tcpConn: &ServerConn{nconn: out, bc: bytecounter.New(out, nil, nil)},
			setuppedTransport: &SessionTransport{Protocol: ProtocolTCP},
			writer:            &asyncprocessor.Processor{BufferSize: 64, OnError: func(_ context.Context, err error) { done <- err }},
		}
		ss.writer.Initialize()
		defer ss.writer.Close()
		m := &serverSessionMedia{ss: ss, tcpChannel: 2}
		ss.setuppedMedias = map[*description.Media]*serverSessionMedia{media: m}
		sender := &rtpsender.Sender{}
		sender.Initialize()
		defer sender.Close()
		m.formats = map[uint8]*serverSessionFormat{96: {ssm: m, format: sf.format, localSSRC: 777, rtpSender: sender}}
		clients[ss] = out
		st.activeUnicastReaders[ss] = struct{}{}
		last = ss
	}
	var pkts []*rtp.Packet
	var want []byte
	for i := range count {
		p := &rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 96, Timestamp: 100, SequenceNumber: uint16(i), SSRC: 777, Marker: i == count-1}, Payload: bytes.Repeat([]byte{0x26, 1}, 650)}
		b, err := p.Marshal()
		require.NoError(t, err)
		want = append(want, '$', 2)
		want = binary.BigEndian.AppendUint16(want, uint16(len(b)))
		want = append(want, b...)
		p.SSRC = 10
		pkts = append(pkts, p)
	}
	ntp := time.Now()
	last.setuppedTransport.Protocol = ProtocolUDP
	require.False(t, st.TryWriteVideoBatch(media, pkts, ntp))
	last.setuppedTransport.Protocol = ProtocolTCP
	last.setuppedMedias[media].tcpChannel = 4
	require.False(t, st.TryWriteVideoBatch(media, pkts, ntp))
	last.setuppedMedias[media].tcpChannel = 2
	pkts[1].Timestamp++
	require.False(t, st.TryWriteVideoBatch(media, pkts, ntp))
	pkts[1].Timestamp--
	require.Zero(t, sm.bytesSent.Load())
	require.True(t, st.TryWriteVideoBatch(media, pkts, ntp))
	require.EqualValues(t, 2*count, sf.stats().OutboundRTPPackets)
	require.EqualValues(t, 2*(len(want)-4*len(pkts)), sm.bytesSent.Load())
	require.EqualValues(t, count, *sf.rtpInfoEntry(ntp).SequenceNumber)
	for _, p := range pkts {
		p.SSRC = 111
		p.Payload[0] = 0
	}
	for ss, out := range clients {
		require.True(t, ss.writer.Push(func() error { done <- nil; return nil }))
		ss.writer.Start()
		select {
		case err := <-done:
			require.NoError(t, err)
		case <-time.After(time.Second):
			t.Fatal("shared batch not delivered")
		}
		require.Equal(t, want, out.data.Bytes())
		require.Equal(t, writes, out.writes)
		require.EqualValues(t, len(want)-4*len(pkts), ss.setuppedMedias[media].bytesSent.Load())
	}
}

func TestFusionInterleavedOrder(t *testing.T) {
	out := &fusionSink{}
	done := make(chan error, 1)
	ss := &ServerSession{
		s:                 &Server{MaxPacketSize: 1450},
		tcpConn:           &ServerConn{nconn: out, bc: bytecounter.New(out, nil, nil)},
		setuppedTransport: &SessionTransport{Protocol: ProtocolTCP},
		setuppedMedias:    make(map[*description.Media]*serverSessionMedia),
		writer:            &asyncprocessor.Processor{BufferSize: 32, OnError: func(_ context.Context, err error) { done <- err }},
	}
	ss.writer.Initialize()
	defer ss.writer.Close()
	video := &description.Media{Type: description.MediaTypeVideo}
	audio := &description.Media{Type: description.MediaTypeAudio}
	for i, media := range []*description.Media{video, audio} {
		sm := &serverSessionMedia{ss: ss, tcpChannel: 2 * i}
		ss.setuppedMedias[media] = sm
		sender := &rtpsender.Sender{}
		sender.Initialize()
		defer sender.Close()
		var forma format.Format = &format.H264{PayloadTyp: 96}
		if media == audio {
			forma = &format.MPEG4Audio{PayloadTyp: 96}
		}
		sm.formats = map[uint8]*serverSessionFormat{96: {ssm: sm, format: forma, localSSRC: uint32(i + 10), rtpSender: sender}}
	}
	var expected []byte
	for i := range 19 {
		if i == 2 {
			// Same queue as RTCP. It must not be bypassed, even with room in the buffer.
			require.True(t, ss.writer.Push(func() error { return ss.writeInterleavedBatch([]byte("barrier")) }))
			expected = append(expected, "barrier"...)
		}
		media := video
		if i%2 == 1 {
			media = audio
		}
		p := &rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 96, SSRC: 333, SequenceNumber: uint16(i), Marker: true}, Payload: []byte{0x65, byte(i)}}
		seq := p.SequenceNumber
		if media == video {
			seq += 100
		}
		require.NoError(t, ss.WriteRTPBatch(media, []*rtp.Packet{p}, seq, time.Now()))
		q := *p
		q.SSRC = uint32(i%2 + 10)
		q.SequenceNumber = seq
		b, err := q.Marshal()
		require.NoError(t, err)
		expected = append(expected, '$', byte(2*(i%2)))
		expected = binary.BigEndian.AppendUint16(expected, uint16(len(b)))
		expected = append(expected, b...)
	}
	require.True(t, ss.writer.Push(func() error { done <- nil; return nil }))
	ss.writer.Start()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(time.Second):
		t.Fatal("no interleaved output")
	}
	require.Equal(t, expected, out.data.Bytes())
	require.Equal(t, 4, out.writes) // 2 operations, barrier, 16 operations, 1 operation
	require.EqualValues(t, 10, ss.setuppedMedias[video].formats[96].rtpSender.Stats().Sent)
	require.EqualValues(t, 9, ss.setuppedMedias[audio].formats[96].rtpSender.Stats().Sent)
}

func TestFusionNoSubscribersRTPInfo(t *testing.T) {
	st := &ServerStream{Server: &Server{MaxPacketSize: 64}}
	f := &serverStreamFormat{ssm: &serverStreamMedia{st: st}, localSSRC: 55, format: &format.H264{PayloadTyp: 96}}
	p := &rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 96, SequenceNumber: 17, Timestamp: 90000}, Payload: make([]byte, 53)}
	now := time.Now()
	require.Error(t, f.writePacketRTP(p, now))
	require.Nil(t, f.rtpInfoEntry(now))
	p.Payload = p.Payload[:52]
	require.NoError(t, f.writePacketRTP(p, now))
	require.EqualValues(t, 55, p.SSRC)
	require.EqualValues(t, 18, *f.rtpInfoEntry(now).SequenceNumber)
	require.Zero(t, f.stats().OutboundRTPPackets)
	require.Zero(t, f.ssm.bytesSent.Load())
}

func TestFusionPlaybackReadyNeighbors(t *testing.T) {
	for _, vector := range []bool{false, true} {
		out := &fusionSink{vector: vector}
		done := make(chan error, 1)
		w := &asyncprocessor.Processor{BufferSize: 64, OnError: func(_ context.Context, err error) { done <- err }}
		w.Initialize()
		ss := &ServerSession{
			s:                 &Server{MaxPacketSize: 1450},
			tcpConn:           &ServerConn{nconn: out, bc: bytecounter.New(out, nil, nil)},
			setuppedTransport: &SessionTransport{Protocol: ProtocolTCP},
			setuppedMedias:    make(map[*description.Media]*serverSessionMedia),
			writer:            w,
		}
		m := &description.Media{Type: description.MediaTypeVideo}
		sm := &serverSessionMedia{ss: ss, tcpChannel: 4}
		ss.setuppedMedias[m] = sm
		sender := &rtpsender.Sender{}
		sender.Initialize()
		defer sender.Close()
		defer w.Close()
		sm.formats = map[uint8]*serverSessionFormat{96: {
			ssm: sm, format: &format.H264{PayloadTyp: 96}, localSSRC: 123, rtpSender: sender,
		}}
		var write func(*description.Media, []*rtp.Packet, uint16, time.Time) error
		push, write, _ := ss.BindPlayback(func(value any) error {
			group := value.([]*rtp.Packet)
			return write(m, group, group[0].SequenceNumber, time.Now())
		})
		var want []byte
		seq := uint16(65534)
		for i, n := range []int{1, 1, 32, 1, 1} {
			if i == 3 {
				require.True(t, w.Push(func() error { return ss.writeInterleavedBatch([]byte("control")) }))
				want = append(want, "control"...)
			}
			var group []*rtp.Packet
			for j := range n {
				p := &rtp.Packet{
					Header:  rtp.Header{Version: 2, PayloadType: 96, SequenceNumber: seq, Timestamp: uint32(i), Marker: j+1 == n},
					Payload: []byte{0x65, byte(j)},
				}
				group = append(group, p)
				local := *p
				local.SSRC = 123
				b, err := local.Marshal()
				require.NoError(t, err)
				want = append(want, '$', 4)
				want = binary.BigEndian.AppendUint16(want, uint16(len(b)))
				want = append(want, b...)
				seq++
			}
			require.True(t, push(n, group))
		}
		require.True(t, w.Push(func() error { done <- nil; return nil }))
		w.Start()
		select {
		case err := <-done:
			require.NoError(t, err)
		case <-time.After(time.Second):
			t.Fatal("playback did not drain")
		}
		require.Equal(t, want, out.data.Bytes())
		require.EqualValues(t, len(want), ss.tcpConn.bc.BytesSent())
		require.EqualValues(t, 36, sender.Stats().Sent)
		require.Equal(t, seq-1, sender.Stats().LastSequenceNumber)
		// First AU, queued neighbors, control barrier, two ready singles.
		// The contiguous prefix plus 32 header/payload pairs needs two vectors.
		if vector {
			require.Equal(t, 5, out.writes)
		} else {
			require.Equal(t, 4, out.writes)
		}
	}
}

func TestFusionBatchPrefixOnError(t *testing.T) {
	sender := &rtpsender.Sender{}
	sender.Initialize()
	defer sender.Close()
	ss := &ServerSession{s: &Server{MaxPacketSize: 64}}
	f := &serverSessionFormat{
		ssm:       &serverSessionMedia{ss: ss},
		format:    &format.H264{PayloadTyp: 96},
		localSSRC: 8,
		rtpSender: sender,
	}
	b := &interleavedBatch{}
	packets := []*rtp.Packet{
		{Header: rtp.Header{Version: 2, PayloadType: 96, Timestamp: 12}, Payload: []byte{0x65, 1}},
		{Header: rtp.Header{Version: 2, PayloadType: 96}, Payload: make([]byte, 65)},
	}
	require.ErrorIs(t, b.appendPackets(f, packets, 27, time.Now()), io.ErrShortBuffer)
	stats := sender.Stats()
	require.NotNil(t, stats)
	require.EqualValues(t, 1, stats.Sent)
	require.EqualValues(t, 27, stats.LastSequenceNumber)
	require.EqualValues(t, 12, stats.LastRTP)
}

func TestFusionInterleavedBatchLimits(t *testing.T) {
	var b interleavedBatch
	require.True(t, b.fits(interleavedBatchSize, false))
	require.False(t, b.fits(interleavedBatchSize+1, false))

	// A contiguous prefix consumes one slot, leaving room for 31 header/body pairs.
	b.size = 1
	for range 31 {
		require.True(t, b.fits(2, true))
		b.addVector([]byte{1}, []byte{2})
		b.size += 2
	}
	require.Equal(t, 63, b.count)
	require.False(t, b.fits(1, true))
	require.False(t, b.fits(1, false))

	b.reset()
	for range 32 {
		require.True(t, b.fits(2, true))
		b.addVector([]byte{1}, []byte{2})
		b.size += 2
	}
	require.False(t, b.fits(1, true))
	b.reset()
	b.size, b.count = 64*1024-1, 60
	require.True(t, b.fits(1, true))
	require.False(t, b.fits(2, true))
}

func TestFusionSharedVideoBatchLifetime(t *testing.T) {
	// Hold one reader back while the others fail or finish. Never inspect
	// batch after the last reader drains, since the pool may then reuse it.
	batch := newSharedVideoBatch(512, 5)
	want := bytes.Repeat([]byte{0x5a}, 512)
	copy(batch.wire, want)
	batch.chunks = append(batch.chunks, batch.wire)

	require.NoError(t, (&ServerSession{}).queueVideoBatch(2, batch))
	require.EqualValues(t, 4, batch.remaining.Load())
	newSession := func(out *fusionSink) (*ServerSession, chan error) {
		done := make(chan error, 1)
		ss := &ServerSession{
			s: &Server{}, tcpConn: &ServerConn{nconn: out, bc: bytecounter.New(out, nil, nil)},
			writer: &asyncprocessor.Processor{BufferSize: 4, OnError: func(_ context.Context, err error) { done <- err }},
		}
		ss.writer.Initialize()
		t.Cleanup(ss.writer.Close)
		return ss, done
	}
	out := &fusionSink{}
	slow, finished := newSession(out)
	require.NoError(t, slow.queueVideoBatch(2, batch))
	require.ErrorIs(t, slow.queueVideoBatch(3, batch), liberrors.ErrServerWriteQueueFull{})
	require.EqualValues(t, 3, batch.remaining.Load())
	for i, short := range []bool{true, false} {
		ss, done := newSession(&fusionSink{short: short})
		require.NoError(t, ss.queueVideoBatch(2, batch))
		require.True(t, ss.writer.Push(func() error { done <- nil; return nil }))
		ss.writer.Start()
		select {
		case err := <-done:
			if short {
				require.ErrorIs(t, err, io.ErrShortWrite)
			} else {
				require.NoError(t, err)
			}
		case <-time.After(time.Second):
			t.Fatal("writer did not finish")
		}
		require.EqualValues(t, 2-i, batch.remaining.Load())
	}
	require.True(t, slow.writer.Push(func() error { finished <- nil; return nil }))
	slow.writer.Start()
	select {
	case err := <-finished:
		require.NoError(t, err)
	case <-time.After(time.Second):
		t.Fatal("delayed writer did not finish")
	}
	require.Equal(t, want, out.data.Bytes())
}
