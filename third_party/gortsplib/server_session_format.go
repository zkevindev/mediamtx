package gortsplib

import (
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"net"
	"runtime"
	"sync"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/rtp"

	"github.com/bluenviron/gortsplib/v5/internal/asyncprocessor"
	"github.com/bluenviron/gortsplib/v5/internal/bytecounter"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/liberrors"
	"github.com/bluenviron/gortsplib/v5/pkg/rtpreceiver"
	"github.com/bluenviron/gortsplib/v5/pkg/rtpsender"
)

type serverSessionFormat struct {
	ssm         *serverSessionMedia
	format      format.Format
	localSSRC   uint32
	onPacketRTP OnPacketRTPFunc
	bufferedRTP *bufferedRTP

	remoteSSRCMutex       sync.RWMutex          // record or back channel
	remoteSSRCFilled      bool                  // record or back channel
	remoteSSRCValue       uint32                // record or back channel
	rtpReceiver           *rtpreceiver.Receiver // record or back channel
	writePacketRTPInQueue func([]byte) error
	rtpSender             *rtpsender.Sender // play
}

func (ssf *serverSessionFormat) initialize() {
	udp := ssf.ssm.ss.setuppedTransport.Protocol == ProtocolUDP ||
		ssf.ssm.ss.setuppedTransport.Protocol == ProtocolUDPMulticast

	if udp {
		ssf.writePacketRTPInQueue = ssf.writePacketRTPInQueueUDP
	} else {
		ssf.writePacketRTPInQueue = ssf.writePacketRTPInQueueTCP
	}

	if ssf.ssm.ss.state == ServerSessionStatePreRecord || ssf.ssm.media.IsBackChannel {
		ssf.rtpReceiver = &rtpreceiver.Receiver{
			ClockRate:            ssf.format.ClockRate(),
			LocalSSRC:            ssf.localSSRC,
			UnrealiableTransport: udp,
			Period:               ssf.ssm.ss.s.ReceiverReportPeriod,
			TimeNow:              ssf.ssm.ss.s.TimeNow,
			WritePacketRTCP: func(pkt rtcp.Packet) {
				if udp {
					ssf.ssm.writePacketRTCP(pkt) //nolint:errcheck
				}
			},
		}
		err := ssf.rtpReceiver.Initialize()
		if err != nil {
			panic(err)
		}
	} else {
		ssf.rtpSender = &rtpsender.Sender{
			ClockRate: ssf.format.ClockRate(),
			Period:    ssf.ssm.ss.s.SenderReportPeriod,
			TimeNow:   ssf.ssm.ss.s.TimeNow,
			WritePacketRTCP: func(pkt rtcp.Packet) {
				if !ssf.ssm.ss.s.DisableRTCPSenderReports {
					ssf.ssm.writePacketRTCP(pkt) //nolint:errcheck
				}
			},
		}
		ssf.rtpSender.Initialize()
	}
}

func (ssf *serverSessionFormat) close() {
	if ssf.rtpReceiver != nil {
		ssf.rtpReceiver.Close()
		ssf.rtpReceiver = nil
	}
	if ssf.rtpSender != nil {
		ssf.rtpSender.Close()
		// do not set rtpSender to nil in order to preserve stats
	}
}

func (ssf *serverSessionFormat) stats() SessionStatsFormat { //nolint:dupl
	var recvStats *rtpreceiver.Stats
	if ssf.rtpReceiver != nil {
		recvStats = ssf.rtpReceiver.Stats()
	}

	var sentStats *rtpsender.Stats
	if ssf.rtpSender != nil {
		sentStats = ssf.rtpSender.Stats()
	}

	return SessionStatsFormat{
		InboundRTPPackets: func() uint64 {
			if recvStats != nil {
				return recvStats.Received
			}
			return 0
		}(),
		InboundRTPPacketsLost: func() uint64 {
			if recvStats != nil {
				return recvStats.Lost
			}
			return 0
		}(),
		InboundRTPPacketsJitter: func() float64 {
			if recvStats != nil {
				return recvStats.Jitter
			}
			return 0
		}(),
		InboundRTPPacketsLastSequenceNumber: func() uint16 {
			if recvStats != nil {
				return recvStats.LastSequenceNumber
			}
			return 0
		}(),
		InboundRTPPacketsLastRTP: func() uint32 {
			if recvStats != nil {
				return recvStats.LastRTP
			}
			return 0
		}(),
		InboundRTPPacketsLastNTP: func() time.Time {
			if recvStats != nil {
				return recvStats.LastNTP
			}
			return time.Time{}
		}(),
		OutboundRTPPackets: func() uint64 {
			if sentStats != nil {
				return sentStats.Sent
			}
			return 0
		}(),
		OutboundRTPPacketsReportedLost: func() uint64 {
			if sentStats != nil {
				return sentStats.ReportedLost
			}
			return 0
		}(),
		OutboundRTPPacketsLastSequenceNumber: func() uint16 {
			if sentStats != nil {
				return sentStats.LastSequenceNumber
			}
			return 0
		}(),
		OutboundRTPPacketsLastRTP: func() uint32 {
			if sentStats != nil {
				return sentStats.LastRTP
			}
			return 0
		}(),
		OutboundRTPPacketsLastNTP: func() time.Time {
			if sentStats != nil {
				return sentStats.LastNTP
			}
			return time.Time{}
		}(),
		LocalSSRC: ssf.localSSRC,
		RemoteSSRC: func() uint32 {
			if v, ok := ssf.remoteSSRC(); ok {
				return v
			}
			return 0
		}(),
		// deprecated
		RTPPacketsReceived: func() uint64 {
			if recvStats != nil {
				return recvStats.Received
			}
			return 0
		}(),
		RTPPacketsSent: func() uint64 {
			if sentStats != nil {
				return sentStats.Sent
			}
			return 0
		}(),
		RTPPacketsReportedLost: func() uint64 {
			if sentStats != nil {
				return sentStats.ReportedLost
			}
			return 0
		}(),
		RTPPacketsLost: func() uint64 {
			if recvStats != nil {
				return recvStats.Lost
			}
			return 0
		}(),
		RTPPacketsLastSequenceNumber: func() uint16 {
			if recvStats != nil {
				return recvStats.LastSequenceNumber
			}
			if sentStats != nil {
				return sentStats.LastSequenceNumber
			}
			return 0
		}(),
		RTPPacketsLastRTP: func() uint32 {
			if recvStats != nil {
				return recvStats.LastRTP
			}
			if sentStats != nil {
				return sentStats.LastRTP
			}
			return 0
		}(),
		RTPPacketsLastNTP: func() time.Time {
			if recvStats != nil {
				return recvStats.LastNTP
			}
			if sentStats != nil {
				return sentStats.LastNTP
			}
			return time.Time{}
		}(),
		RTPPacketsJitter: func() float64 {
			if recvStats != nil {
				return recvStats.Jitter
			}
			return 0
		}(),
	}
}

func (ssf *serverSessionFormat) remoteSSRC() (uint32, bool) {
	ssf.remoteSSRCMutex.RLock()
	defer ssf.remoteSSRCMutex.RUnlock()
	return ssf.remoteSSRCValue, ssf.remoteSSRCFilled
}

func (ssf *serverSessionFormat) readPacketRTP(payload []byte, header *rtp.Header, headerSize int, now time.Time) bool {
	if !ssf.remoteSSRCFilled {
		ssf.remoteSSRCMutex.Lock()
		ssf.remoteSSRCFilled = true
		ssf.remoteSSRCValue = header.SSRC
		ssf.remoteSSRCMutex.Unlock()

		// a wrong SSRC is an issue only when encryption is enabled, since it spams srtp.Context.DecryptRTP.
	} else if ssf.ssm.srtpInCtx != nil &&
		header.SSRC != ssf.remoteSSRCValue {
		ssf.ssm.onPacketRTPDecodeError(fmt.Errorf("received packet with wrong SSRC %d, expected %d",
			header.SSRC, ssf.remoteSSRCValue))
		return false
	}

	pkt, err := ssf.ssm.decodeRTP(payload, header, headerSize)
	if err != nil {
		ssf.ssm.onPacketRTPDecodeError(err)
		return false
	}

	pkts, lost := ssf.rtpReceiver.ProcessPacket2(pkt, now, ssf.format.PTSEqualsDTS(pkt))

	if lost != 0 {
		if h, ok := ssf.ssm.ss.s.Handler.(ServerHandlerOnPacketsLost); ok {
			h.OnPacketsLost(&ServerHandlerOnPacketsLostCtx{
				Session: ssf.ssm.ss,
				Lost:    lost,
			})
		} else {
			log.Printf("%d RTP %s lost",
				lost,
				func() string {
					if lost == 1 {
						return "packet"
					}
					return "packets"
				}())
		}
	}

	// Only the synchronous, unreordered packet can own this input buffer.
	if b := ssf.bufferedRTP; b != nil && ssf.ssm.srtpInCtx == nil && len(pkts) == 1 && pkts[0] == pkt {
		b.deliver(ssf.ssm.ss, pkt, payload)
		return true
	}
	for _, pkt := range pkts {
		ssf.onPacketRTP(pkt)
	}

	return true
}

// Keep full-size fragments only. Exact lengths avoid spending the video
// buffers on audio, RTCP or short tail packets. Never wait for a free slot.
const maxTCPBuffers = 32

type bufferedRTP struct {
	cb      func(*rtp.Packet) (borrow, release bool)
	pending [][]byte
}

func (b *bufferedRTP) deliver(ss *ServerSession, pkt *rtp.Packet, payload []byte) {
	borrow, release := b.cb(pkt)
	if borrow && len(payload) >= 1024 && cap(payload) <= 2048 && len(b.pending) < maxTCPBuffers {
		b.pending = append(b.pending, payload)
	}
	if release && len(b.pending) != 0 {
		n := min(len(b.pending), maxTCPBuffers-len(ss.tcpBuffers))
		ss.tcpBuffers = append(ss.tcpBuffers, b.pending[:n]...)
		clear(b.pending)
		b.pending = b.pending[:0]
	}
}

func (ss *ServerSession) takeTCPBuffer(size int) []byte {
	if size < 1024 || size > 2048 {
		return nil
	}
	for i := len(ss.tcpBuffers) - 1; i >= 0; i-- {
		if buf := ss.tcpBuffers[i]; len(buf) == size {
			last := len(ss.tcpBuffers) - 1
			ss.tcpBuffers[i] = ss.tcpBuffers[last]
			ss.tcpBuffers[last] = nil
			ss.tcpBuffers = ss.tcpBuffers[:last]
			return buf
		}
	}
	return nil
}

// Only a private, plaintext packet has a single owner. Shared stream packets
// may still be in another reader's queue when a write completes.
var sessionPacketPool = sync.Pool{New: func() any { return new([udpMaxPayloadSize]byte) }}

func (ssf *serverSessionFormat) writePacketRTP(pkt *rtp.Packet, ntp time.Time) error {
	pkt.SSRC = ssf.localSSRC

	maxSize := ssf.ssm.ss.s.MaxPacketSize
	if ssf.ssm.srtpOutCtx == nil {
		buf := sessionPacketPool.Get().(*[udpMaxPayloadSize]byte)
		n, err := pkt.MarshalTo(buf[:maxSize:maxSize])
		if err != nil {
			sessionPacketPool.Put(buf)
			return err
		}
		return ssf.queueRTP(pkt, ntp, ssf.format.PTSEqualsDTS(pkt), buf[:n:n], buf)
	}

	plain := make([]byte, maxSize-srtpOverhead)
	n, err := pkt.MarshalTo(plain)
	if err != nil {
		return err
	}
	encr, err := ssf.ssm.srtpOutCtx.EncryptRTP(make([]byte, maxSize), plain[:n], &pkt.Header)
	if err != nil {
		return err
	}
	return ssf.writePacketRTPEncoded(pkt, ntp, ssf.format.PTSEqualsDTS(pkt), encr)
}

func (ssf *serverSessionFormat) writePacketRTPEncoded(
	pkt *rtp.Packet,
	ntp time.Time,
	ptsEqualsDTS bool,
	payload []byte,
) error {
	return ssf.queueRTP(pkt, ntp, ptsEqualsDTS, payload, nil)
}

func (ssf *serverSessionFormat) queueRTP(
	pkt *rtp.Packet,
	ntp time.Time,
	ptsEqualsDTS bool,
	payload []byte,
	owned *[udpMaxPayloadSize]byte,
) error {
	ssf.rtpSender.ProcessPacket(pkt, ntp, ptsEqualsDTS)

	ssf.ssm.bytesSent.Add(uint64(len(payload)))

	ssf.ssm.ss.writerMutex.RLock()
	defer ssf.ssm.ss.writerMutex.RUnlock()

	writer := ssf.ssm.ss.writer
	if writer != nil && writer.Push(func() error {
		err := ssf.writePacketRTPInQueue(payload)
		if owned != nil {
			sessionPacketPool.Put(owned)
		}
		return err
	}) {
		// A queue discarded on shutdown simply releases its references to GC.
		return nil
	}

	if owned != nil {
		sessionPacketPool.Put(owned)
	}
	if writer == nil {
		return nil
	}
	return liberrors.ErrServerWriteQueueFull{}
}

func (ssf *serverSessionFormat) writePacketRTPInQueueUDP(payload []byte) error {
	return ssf.ssm.ss.s.udpRTPListener.write(payload, ssf.ssm.udpRTPWriteAddr)
}

func (ssf *serverSessionFormat) writePacketRTPInQueueTCP(payload []byte) error {
	return ssf.ssm.ss.writeInterleavedFrame(ssf.ssm.tcpChannel, payload)
}

const (
	interleavedBatchSize = 32 * 1024
	maxInterleavedJobs   = 16
)

var interleavedJobPool = sync.Pool{New: func() any { return new(interleavedRTP) }}
var interleavedPool = sync.Pool{New: func() any { return new(interleavedBatch) }}

// WriteRTPBatch queues immutable RTP packets from one video access unit or a single audio packet.
// The caller must never modify the packets or payloads after a successful call.
// Only for plain interleaved TCP PLAY. Sequence numbers and SSRC are private.
func (ss *ServerSession) WriteRTPBatch(media *description.Media, packets []*rtp.Packet, seq uint16, ntp time.Time) error {
	if len(packets) == 0 {
		return nil
	}
	f, err := ss.batchFormat(media, packets[0].PayloadType)
	if err != nil {
		return err
	}
	ss.writerMutex.RLock()
	defer ss.writerMutex.RUnlock()
	if ss.writer != nil {
		job := interleavedJobPool.Get().(*interleavedRTP)
		*job = interleavedRTP{f, packets, seq, ntp}
		if !ss.writer.PushGroup(len(packets), job) {
			job.release()
			return liberrors.ErrServerWriteQueueFull{}
		}
	}
	return nil
}

func (ss *ServerSession) queueVideoBatch(count int, batch *sharedVideoBatch) error {
	ss.writerMutex.RLock()
	defer ss.writerMutex.RUnlock()
	if ss.writer == nil {
		batch.release()
		return nil
	}
	if !ss.writer.PushBatch(count, func() error {
		defer batch.release()
		for _, chunk := range batch.chunks {
			if err := ss.writeInterleavedBatch(chunk); err != nil {
				return err
			}
		}
		return nil
	}) {
		batch.release()
		return liberrors.ErrServerWriteQueueFull{}
	}
	return nil
}

func (ss *ServerSession) writeInterleavedBatch(buf []byte) error {
	conn := ss.tcpConn
	conn.nconn.SetWriteDeadline(time.Now().Add(ss.s.WriteTimeout))
	n, err := conn.bc.Write(buf)
	if err == nil && n != len(buf) {
		return io.ErrShortWrite
	}
	return err
}

type interleavedRTP struct {
	format  *serverSessionFormat
	packets []*rtp.Packet
	seq     uint16
	ntp     time.Time
}

// Only recycle jobs rejected by the queue or fully copied to the wire
// buffer. Failed writes and abandoned queues can drop their jobs to GC.
func (job *interleavedRTP) release() {
	*job = interleavedRTP{}
	interleavedJobPool.Put(job)
}

// Each fragment uses a private interleaved/RTP header and the original
// immutable payload. Keep a contiguous fallback for padding and wrappers.
type interleavedBatch struct {
	// A vector needs at most 32 private headers (4 + 12 + 3 bytes each).
	// A single audio packet can precede them without requiring a large buffer.
	headers [32][19]byte
	inline  [udpMaxPayloadSize + 4]byte
	large   *[interleavedBatchSize]byte
	parts   [64][]byte
	vec     net.Buffers
	size    int
	count   int
	vector  bytecounter.RTPBufferWriter
}

var contiguousBatchPool = sync.Pool{New: func() any { return new([interleavedBatchSize]byte) }}

// Use contiguous storage only before the first vector. Promotion must
// preserve an existing prefix, including when it becomes the first iovec.
func (b *interleavedBatch) contiguous(end int) []byte {
	if b.large == nil {
		if end <= len(b.inline) {
			return b.inline[:end]
		}
		b.large = contiguousBatchPool.Get().(*[interleavedBatchSize]byte)
		copy(b.large[:], b.inline[:b.size])
	}
	return b.large[:end]
}

func (b *interleavedBatch) reset() {
	clear(b.parts[:b.count])
	b.size, b.count = 0, 0
	b.vec = nil
}

func (b *interleavedBatch) release() {
	b.reset()
	b.vector = nil
	if b.large != nil {
		contiguousBatchPool.Put(b.large)
		b.large = nil
	}
	interleavedPool.Put(b)
}

func (b *interleavedBatch) flush(ss *ServerSession) error {
	if b.size == 0 {
		return nil
	}
	defer b.reset()
	if b.count == 0 {
		return ss.writeInterleavedBatch(b.contiguous(b.size))
	}
	conn := ss.tcpConn
	conn.nconn.SetWriteDeadline(time.Now().Add(ss.s.WriteTimeout))
	b.vec = b.parts[:b.count]
	n, err := conn.bc.WriteRTPBuffers(b.vector, &b.vec)
	if err == nil && n != int64(b.size) {
		return io.ErrShortWrite
	}
	return err
}

// A vector stores only headers in the batch. Let large keyframes use
// the remaining iovecs without growing the contiguous fallback buffer.
func (b *interleavedBatch) fits(n int, vector bool) bool {
	if vector {
		return b.count+2 <= len(b.parts) && b.size+n <= 64*1024
	}
	return b.count == 0 && b.size+n <= interleavedBatchSize
}

func (b *interleavedBatch) appendPackets(f *serverSessionFormat, packets []*rtp.Packet, seq uint16, ntp time.Time) error {
	ss := f.ssm.ss
	limit := ss.s.MaxPacketSize
	size := 0
	var report rtpsender.Batch
	// Commit the successfully marshaled prefix on errors too.
	defer func() { f.rtpSender.ProcessBatch(report, ntp) }()
	for j, src := range packets {
		if src.PayloadType != f.format.PayloadType() {
			return fmt.Errorf("mixed payload types in RTP batch")
		}
		seqNum := seq + uint16(j)
		simple := !src.Padding && !src.Extension && len(src.CSRC) == 0 && len(src.Payload) != 0
		vector := b.vector != nil && (len(packets) > 1 || b.count != 0) && simple
		if simple && vector {
			n := 12 + len(src.Payload)
			if n > limit {
				return io.ErrShortBuffer
			}
			if b.size != 0 && !b.fits(n+4, true) {
				f.rtpSender.ProcessBatch(report, ntp)
				report = rtpsender.Batch{}
				if err := b.flush(ss); err != nil {
					return err
				}
			}
			frame := b.headers[b.count/2][:16]
			frame[0], frame[1] = base.InterleavedFrameMagicByte, byte(f.ssm.tcpChannel)
			binary.BigEndian.PutUint16(frame[2:], uint16(n))
			frame[4] = 0x80
			b1 := src.PayloadType & 0x7f
			if src.Marker {
				b1 |= 0x80
			}
			frame[5] = b1
			binary.BigEndian.PutUint16(frame[6:], seqNum)
			binary.BigEndian.PutUint32(frame[8:], src.Timestamp)
			binary.BigEndian.PutUint32(frame[12:], f.localSSRC)
			b.addVector(frame, src.Payload)
			pkt := *src
			pkt.SSRC, pkt.SequenceNumber = f.localSSRC, seqNum
			report.Add(&pkt, f.format.PTSEqualsDTS(src))
			size += n
			b.size += 4 + n
			continue
		}
		pkt := *src
		pkt.SSRC, pkt.SequenceNumber = f.localSSRC, seqNum
		if b.size != 0 && !b.fits(limit+4, vector) {
			f.rtpSender.ProcessBatch(report, ntp)
			report = rtpsender.Batch{}
			if err := b.flush(ss); err != nil {
				return err
			}
		}
		frame := b.contiguous(b.size + 4 + min(limit, pkt.MarshalSize()))[b.size:]
		n, err := pkt.MarshalTo(frame[4:])
		if err != nil {
			return err
		}
		frame[0], frame[1] = base.InterleavedFrameMagicByte, byte(f.ssm.tcpChannel)
		binary.BigEndian.PutUint16(frame[2:], uint16(n))
		report.Add(&pkt, f.format.PTSEqualsDTS(src))
		size += n
		b.size += 4 + n
	}
	f.ssm.bytesSent.Add(uint64(size))
	return nil
}

// Run drains only ready RTP operations. RTCP and control operations remain
// ordering barriers. Bound the work per turn even for a constantly full queue.
func (job *interleavedRTP) Run(w *asyncprocessor.Processor) error {
	ss := job.format.ssm.ss
	if ss.tcpConn.tunnel != TunnelNone {
		return fmt.Errorf("cannot write interleaved RTP batch on a tunnel")
	}
	b := interleavedPool.Get().(*interleavedBatch)
	b.vector = ss.tcpConn.bc.RTPBufferWriter()
	combined := false
	defer func() {
		b.release()
		if combined {
			runtime.Gosched()
		}
	}()
	for i := 0; ; i++ {
		if err := b.appendPackets(job.format, job.packets, job.seq, job.ntp); err != nil {
			return err
		}
		job.release()
		if i+1 == maxInterleavedJobs || !b.fits(ss.s.MaxPacketSize+4, b.count != 0) {
			break
		}
		next, ok := w.TryPullIf(func(v any) bool { _, ok := v.(*interleavedRTP); return ok })
		if !ok {
			break
		}
		combined = true
		job = next.(*interleavedRTP)
	}
	return b.flush(ss)
}

// BindPlayback binds a serial consumer to the writer of the current PLAY.
// The first function is a non-blocking enqueue, safe from publisher goroutines.
// The second writes immutable RTP and is valid only inside consume. Capturing
// this writer prevents work from a previous PLAY reaching a resumed session.
// The third writes a single fragmented non-key NALU in the same queue.
func (ss *ServerSession) BindPlayback(consume func(any) error) (
	func(int, any) bool,
	func(*description.Media, []*rtp.Packet, uint16, time.Time) error,
	func(*description.Media, uint8, []byte, int, uint32, uint16, time.Time) error,
) {
	return ss.BindPlaybackWithPacketSize(consume, 0)
}

// BindPlaybackWithPacketSize allows a TCP player to opt into larger packets
// for single, non-key video NALUs. The server and other sessions keep their MTU.
func (ss *ServerSession) BindPlaybackWithPacketSize(consume func(any) error, size int) (
	func(int, any) bool,
	func(*description.Media, []*rtp.Packet, uint16, time.Time) error,
	func(*description.Media, uint8, []byte, int, uint32, uint16, time.Time) error,
) {
	ss.writerMutex.RLock()
	w := ss.writer
	ss.writerMutex.RUnlock()
	if w == nil || ss.setuppedTransport.Protocol != ProtocolTCP || ss.s.TLSConfig != nil {
		return nil, nil, nil
	}
	if size > 8192 || size <= ss.s.MaxPacketSize {
		size = 0
	}
	q := &playbackQueue{session: ss, writer: w, consume: consume, packetSize: size}
	w.Consumer = q.run
	return q.push, q.write, q.writeFragments
}

type playbackQueue struct {
	packetSize int
	session    *ServerSession
	writer     *asyncprocessor.Processor
	consume    func(any) error
	batch      *interleavedBatch // writer goroutine only
	started    bool
	writes     int
}

// Wrap a func() error item (such as the one-time history replay closure) so the
// processor routes it through Consumer instead of running it outside a batch.
type playbackFunc struct {
	fn func() error
}

func isPlaybackItem(v any) bool {
	if _, ok := v.(func() error); ok {
		return false
	}
	if _, ok := v.(asyncprocessor.Group); ok {
		return false
	}
	return true
}

func (q *playbackQueue) push(count int, value any) bool {
	if fn, ok := value.(func() error); ok {
		value = playbackFunc{fn: fn}
	}
	// A single oversized AU can occupy a whole empty queue. Its wire
	// representation is still split into bounded writes.
	return q.writer.PushItem(min(max(count, 1), q.writer.BufferSize), value)
}

func (q *playbackQueue) run(w *asyncprocessor.Processor, value any) error {
	ss := q.session
	if ss.tcpConn.tunnel != TunnelNone {
		return fmt.Errorf("playback queue cannot write to tunnel")
	}
	b := interleavedPool.Get().(*interleavedBatch)
	b.vector = ss.tcpConn.bc.RTPBufferWriter()
	q.batch = b
	q.writes = 0
	defer func() {
		q.batch = nil
		b.release()
	}()
	for i := 1; ; i++ {
		if pf, ok := value.(playbackFunc); ok {
			value = pf.fn
		}
		if err := q.consume(value); err != nil {
			return err
		}
		// Drain only immediately available neighbors from this PLAY.
		// RTCP, control operations and other consumers are barriers.
		if i == maxInterleavedJobs || q.writes >= maxInterleavedJobs ||
			!b.fits(ss.s.MaxPacketSize+4, b.count != 0) {
			break
		}
		next, ok := w.TryPullIf(isPlaybackItem)
		if !ok {
			break
		}
		value = next
	}
	return b.flush(ss)
}

func (q *playbackQueue) write(media *description.Media, packets []*rtp.Packet, seq uint16, ntp time.Time) error {
	if len(packets) == 0 {
		return nil
	}
	f, err := q.session.batchFormat(media, packets[0].PayloadType)
	if err != nil {
		return err
	}
	if err := q.batch.appendPackets(f, packets, seq, ntp); err != nil {
		return err
	}
	return q.finishWrite()
}

func (q *playbackQueue) finishWrite() error {
	q.writes++
	if !q.started || q.writes%maxInterleavedJobs == 0 {
		// Send the first complete AU before draining the rest of a snapshot.
		// Give pending SETUP/PLAY requests a turn during a join burst.
		q.started = true
		if err := q.batch.flush(q.session); err != nil {
			return err
		}
		runtime.Gosched()
	}
	return nil
}

func (ss *ServerSession) batchFormat(media *description.Media, pt uint8) (*serverSessionFormat, error) {
	sm := ss.setuppedMedias[media]
	if sm == nil || sm.srtpOutCtx != nil || ss.s.TLSConfig != nil || ss.setuppedTransport.Protocol != ProtocolTCP {
		return nil, fmt.Errorf("invalid transport for interleaved RTP batch")
	}
	f := sm.formats[pt]
	if f == nil || f.rtpSender == nil {
		return nil, fmt.Errorf("invalid RTP batch format")
	}
	return f, nil
}

func (b *interleavedBatch) addVector(header, body []byte) {
	if b.count == 0 && b.size != 0 {
		b.parts[0] = b.contiguous(b.size)
		b.count = 1
	}
	b.parts[b.count], b.parts[b.count+1] = header, body
	b.count += 2
}

// Build only the private channel, RTP and FU headers. The vectors hold the
// original NALU until flush, even after the playback task has been released.
func (q *playbackQueue) writeFragments(media *description.Media, pt uint8, nalu []byte, limit int, ts uint32, seq uint16, ntp time.Time) error {
	f, err := q.session.batchFormat(media, pt)
	if err != nil {
		return err
	}
	b := q.batch
	if limit <= 3 || limit > max(q.session.s.MaxPacketSize, q.packetSize)-12 || limit > interleavedBatchSize-16 ||
		len(nalu) < 3 || (len(nalu) < limit && q.packetSize == 0) {
		return io.ErrShortBuffer
	}
	var fu [3]byte
	var prefix int
	switch f.format.(type) {
	case *format.H264:
		if nalu[0]&31 != 1 {
			return fmt.Errorf("expected H264 non-IDR slice")
		}
		prefix = 2
		fu[0], fu[1] = nalu[0]&0x60|28, 0x80|1
	case *format.H265:
		typ := (nalu[0] >> 1) & 63
		if typ >= 16 {
			return fmt.Errorf("expected H265 non-IRAP slice")
		}
		prefix = 3
		fu[0], fu[1], fu[2] = nalu[0]&0x81|49<<1, nalu[1], 0x80|typ
	default:
		return fmt.Errorf("unsupported FU format")
	}
	body := nalu
	if len(nalu) < limit {
		// The negotiated payload fits a single NALU. Keep its original header.
		prefix = 0
	} else {
		body = nalu[prefix-1:]
	}
	var report rtpsender.Batch
	sent := 0
	for len(body) > 0 {
		chunk := min(len(body), limit-prefix)
		n := 12 + prefix + chunk
		if !b.fits(n+4, b.vector != nil) {
			f.rtpSender.ProcessBatch(report, ntp)
			report = rtpsender.Batch{}
			if err := b.flush(q.session); err != nil {
				return err
			}
		}
		var frame []byte
		if b.vector != nil {
			frame = b.headers[b.count/2][:16+prefix]
		} else {
			frame = b.contiguous(b.size + 4 + n)[b.size:]
		}
		frame[0], frame[1] = base.InterleavedFrameMagicByte, byte(f.ssm.tcpChannel)
		binary.BigEndian.PutUint16(frame[2:], uint16(n))
		frame[4], frame[5] = 0x80, pt
		if chunk == len(body) {
			frame[5] |= 0x80
			if prefix != 0 {
				fu[prefix-1] |= 0x40
			}
		}
		binary.BigEndian.PutUint16(frame[6:], seq)
		binary.BigEndian.PutUint32(frame[8:], ts)
		binary.BigEndian.PutUint32(frame[12:], f.localSSRC)
		copy(frame[16:], fu[:prefix])
		if b.vector != nil {
			b.addVector(frame[:16+prefix], body[:chunk])
		} else {
			copy(frame[16+prefix:], body[:chunk])
		}
		b.size += 4 + n
		sent += n
		report.AddFragment(seq, n-12)
		seq++
		if prefix != 0 {
			fu[prefix-1] &= 0x7f
		}
		body = body[chunk:]
	}
	f.rtpSender.ProcessBatch(report, ntp)
	f.ssm.bytesSent.Add(uint64(sent))
	return q.finishWrite()
}
