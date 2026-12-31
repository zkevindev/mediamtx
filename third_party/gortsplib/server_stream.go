package gortsplib

import (
	"encoding/binary"
	"fmt"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/rtp"

	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/headers"
	"github.com/bluenviron/gortsplib/v5/pkg/liberrors"
	"github.com/bluenviron/gortsplib/v5/pkg/mikey"
	"github.com/bluenviron/gortsplib/v5/pkg/rtpsender"
)

func serverStreamExtractExistingSSRCs(medias map[*description.Media]*serverStreamMedia) []uint32 {
	n := 0
	for _, media := range medias {
		for range media.formats {
			n++
		}
	}

	if n == 0 {
		return nil
	}

	ret := make([]uint32, n)
	n = 0

	for _, media := range medias {
		for _, forma := range media.formats {
			ret[n] = forma.localSSRC
			n++
		}
	}

	return ret
}

// StreamMediaMulticastParams used to request specific Multicast configuration for each media in a stream
type StreamMediaMulticastParams struct {
	IP       net.IP
	RTPPort  int
	RTCPPort int
}

// ServerStream represents a media stream.
// This is in charge of
// - storing stream description and statistics
// - distributing the stream to each reader
// - allocating multicast listeners
type ServerStream struct {
	// Parent server.
	Server *Server

	// Stream description.
	Desc *description.Session

	// (optional) Stream-specific Multicast settings.
	MulticastParams map[*description.Media]StreamMediaMulticastParams

	descMutex            sync.RWMutex
	mutex                sync.RWMutex
	readers              map[*ServerSession]struct{}
	multicastReaderCount int
	activeUnicastReaders map[*ServerSession]struct{}
	medias               map[*description.Media]*serverStreamMedia
	closed               bool
}

// Initialize initializes a ServerStream.
func (st *ServerStream) Initialize() error {
	if st.Server == nil || st.Server.sessions == nil {
		return fmt.Errorf("server not present or not initialized")
	}

	st.readers = make(map[*ServerSession]struct{})
	st.activeUnicastReaders = make(map[*ServerSession]struct{})

	st.medias = make(map[*description.Media]*serverStreamMedia, len(st.Desc.Medias))

	for i, medi := range st.Desc.Medias {
		localSSRCs, err := generateLocalSSRCs(
			serverStreamExtractExistingSSRCs(st.medias),
			medi.Formats,
		)
		if err != nil {
			return err
		}

		sm := &serverStreamMedia{
			st:         st,
			media:      medi,
			trackID:    i,
			localSSRCs: localSSRCs,
			tlsConfig:  st.Server.TLSConfig,
		}
		err = sm.initialize()
		if err != nil {
			return err
		}

		st.medias[medi] = sm
	}

	return nil
}

// Close closes a ServerStream.
func (st *ServerStream) Close() {
	st.mutex.Lock()

	st.closed = true

	for ss := range st.readers {
		st.readerSetInactiveUnsafe(ss)
		st.readerRemoveUnsafe(ss)
		ss.Close()
	}

	st.mutex.Unlock()
}

// WritePacketRTP writes a RTP packet to all the readers of the stream.
func (st *ServerStream) WritePacketRTP(medi *description.Media, pkt *rtp.Packet) error {
	return st.WritePacketRTPWithNTP(medi, pkt, st.Server.TimeNow())
}

// WritePacketRTPWithNTP writes a RTP packet to all the readers of the stream.
// ntp is the absolute timestamp of the packet, and is sent with periodic RTCP sender reports.
func (st *ServerStream) WritePacketRTPWithNTP(medi *description.Media, pkt *rtp.Packet, ntp time.Time) error {
	st.mutex.RLock()
	defer st.mutex.RUnlock()

	if st.closed {
		return liberrors.ErrServerStreamClosed{}
	}

	sm := st.medias[medi]
	sf := sm.formats[pkt.PayloadType]
	return sf.writePacketRTP(pkt, ntp)
}

// WritePacketRTCP writes a RTCP packet to all the readers of the stream.
func (st *ServerStream) WritePacketRTCP(medi *description.Media, pkt rtcp.Packet) error {
	st.mutex.RLock()
	defer st.mutex.RUnlock()

	if st.closed {
		return liberrors.ErrServerStreamClosed{}
	}

	sm := st.medias[medi]
	return sm.writePacketRTCP(pkt)
}

// ReloadDesc reloads the stream description.
// The updated description is sent to clients in DESCRIBE responses.
// Currently, only the following parameters can be safely changed and reloaded:
// - SPS and PPS of H264 formats
// - VPS, SPS and PPS of H265 formats
// - Config of MPEG4Video formats
func (st *ServerStream) ReloadDesc() {
	st.descMutex.Lock()
	defer st.descMutex.Unlock()

	for _, sm := range st.medias {
		for _, sf := range sm.formats {
			sf.formatForDesc = cloneFormatShallow(sf.format)
		}
	}
}

// Stats returns stream statistics.
func (st *ServerStream) Stats() *ServerStreamStats {
	mediaStats := func() map[*description.Media]ServerStreamStatsMedia {
		ret := make(map[*description.Media]ServerStreamStatsMedia, len(st.medias))
		for med, sm := range st.medias {
			ret[med] = sm.stats()
		}
		return ret
	}()

	return &ServerStreamStats{
		OutboundBytes: func() uint64 {
			v := uint64(0)
			for _, ms := range mediaStats {
				v += ms.OutboundBytes
			}
			return v
		}(),
		OutboundRTPPackets: func() uint64 {
			v := uint64(0)
			for _, ms := range mediaStats {
				for _, f := range ms.Formats {
					v += f.OutboundRTPPackets
				}
			}
			return v
		}(),
		OutboundRTCPPackets: func() uint64 {
			v := uint64(0)
			for _, ms := range mediaStats {
				v += ms.OutboundRTCPPackets
			}
			return v
		}(),
		Medias: mediaStats,
		// deprecated
		BytesSent: func() uint64 {
			v := uint64(0)
			for _, ms := range mediaStats {
				v += ms.OutboundBytes
			}
			return v
		}(),
		RTPPacketsSent: func() uint64 {
			v := uint64(0)
			for _, ms := range mediaStats {
				for _, f := range ms.Formats {
					v += f.OutboundRTPPackets
				}
			}
			return v
		}(),
		RTCPPacketsSent: func() uint64 {
			v := uint64(0)
			for _, ms := range mediaStats {
				v += ms.OutboundRTCPPackets
			}
			return v
		}(),
	}
}

func (st *ServerStream) readerAdd(ss *ServerSession) error {
	st.mutex.Lock()
	defer st.mutex.Unlock()

	if st.closed {
		return liberrors.ErrServerStreamClosed{}
	}

	if ss.setuppedTransport.Protocol == ProtocolUDPMulticast {
		if st.multicastReaderCount == 0 {
			for i, medi := range st.Desc.Medias {
				ssm := st.medias[medi]

				var ip net.IP
				var rtpPort int
				var rtcpPort int

				if params, ok := st.MulticastParams[ssm.media]; ok {
					ip = params.IP
					rtpPort = params.RTPPort
					rtcpPort = params.RTCPPort
				} else {
					var err error
					ip, err = st.Server.getMulticastIP()
					if err != nil {
						for _, prev := range st.Desc.Medias[:i] {
							prevMedia := st.medias[prev]
							prevMedia.multicastWriter.close()
							prevMedia.multicastWriter = nil
						}
						return err
					}

					rtpPort = st.Server.MulticastRTPPort
					rtcpPort = st.Server.MulticastRTCPPort
				}

				smm := &serverMulticastWriterMedia{
					media:              ssm.media,
					maxPacketSize:      st.Server.MaxPacketSize,
					udpReadBufferSize:  st.Server.UDPReadBufferSize,
					udpWriteBufferSize: st.Server.UDPWriteBufferSize,
					listenPacket:       st.Server.ListenPacket,
					writeQueueSize:     st.Server.WriteQueueSize,
					writeTimeout:       st.Server.WriteTimeout,
					ip:                 ip,
					rtpPort:            rtpPort,
					rtcpPort:           rtcpPort,
					srtpOutCtx:         ssm.srtpOutCtx,
					onListenError:      st.Server.listenError,
				}
				err := smm.initialize()
				if err != nil {
					for _, prev := range st.Desc.Medias[:i] {
						prevMedia := st.medias[prev]
						prevMedia.multicastWriter.close()
						prevMedia.multicastWriter = nil
					}
					return err
				}
				ssm.multicastWriter = smm

				for _, ssf := range ssm.formats {
					smf := &serverMulticastWriterFormat{
						senderReportPeriod:       st.Server.SenderReportPeriod,
						timeNow:                  st.Server.TimeNow,
						disableRTCPSenderReports: st.Server.DisableRTCPSenderReports,
						smm:                      smm,
						format:                   ssf.format,
					}
					smf.initialize()
					smm.formats[ssf.format.PayloadType()] = smf
					ssf.multicastWriter = smf
				}
			}
		}
		st.multicastReaderCount++
	}

	st.readers[ss] = struct{}{}

	return nil
}

func (st *ServerStream) readerRemove(ss *ServerSession) {
	st.mutex.Lock()
	defer st.mutex.Unlock()

	if st.closed {
		return
	}

	st.readerRemoveUnsafe(ss)
}

func (st *ServerStream) readerRemoveUnsafe(ss *ServerSession) {
	delete(st.readers, ss)

	if ss.setuppedTransport.Protocol == ProtocolUDPMulticast {
		st.multicastReaderCount--
		if st.multicastReaderCount == 0 {
			for _, media := range st.medias {
				media.multicastWriter.close()
				media.multicastWriter = nil
			}
		}
	}
}

func (st *ServerStream) readerSetActive(ss *ServerSession) {
	st.mutex.Lock()
	defer st.mutex.Unlock()

	if st.closed {
		return
	}

	if ss.setuppedTransport.Protocol == ProtocolUDPMulticast {
		for medi, sm := range ss.setuppedMedias {
			streamMedia := st.medias[medi]
			streamMedia.multicastWriter.rtcpl.activateSharedClient(
				ss.author.ip(), streamMedia.multicastWriter.rtcpl.port(), ss, sm.readPacketRTCPUDPPlay)
		}
	} else {
		st.activeUnicastReaders[ss] = struct{}{}
	}
}

func (st *ServerStream) readerSetInactive(ss *ServerSession) {
	st.mutex.Lock()
	defer st.mutex.Unlock()

	if st.closed {
		return
	}

	st.readerSetInactiveUnsafe(ss)
}

func (st *ServerStream) readerSetInactiveUnsafe(ss *ServerSession) {
	if ss.setuppedTransport.Protocol == ProtocolUDPMulticast {
		for medi := range ss.setuppedMedias {
			streamMedia := st.medias[medi]
			streamMedia.multicastWriter.rtcpl.removeSharedClient(ss.author.ip(), streamMedia.multicastWriter.rtcpl.port(), ss)
		}
	} else {
		delete(st.activeUnicastReaders, ss)
	}
}

func (st *ServerStream) descForDescribe(
	multicast bool,
	backChannels bool,
) (*description.Session, error) {
	out := &description.Session{
		Title:     st.Desc.Title,
		Multicast: multicast,
		FECGroups: st.Desc.FECGroups,
	}

	st.descMutex.RLock()
	defer st.descMutex.RUnlock()

	for i, medi := range st.Desc.Medias {
		if !medi.IsBackChannel || backChannels {
			sm := st.medias[medi]

			var keyMgmtMikey *mikey.Message
			if st.Server.TLSConfig != nil {
				var err error
				keyMgmtMikey, err = sm.srtpOutCtx.ToMIKEY()
				if err != nil {
					return nil, err
				}
			}

			var profile headers.TransportProfile
			if st.Server.TLSConfig != nil {
				profile = headers.TransportProfileSAVP
			} else {
				profile = headers.TransportProfileAVP
			}

			formatsForDesc := make([]format.Format, len(medi.Formats))

			for i, forma := range medi.Formats {
				formatsForDesc[i] = cloneFormatShallow(sm.formats[forma.PayloadType()].formatForDesc)
			}

			out.Medias = append(out.Medias, &description.Media{
				Type:          medi.Type,
				ID:            medi.ID,
				Language:      medi.Language,
				IsBackChannel: medi.IsBackChannel,
				// we have to use trackID=number in order to support clients
				// like the Grandstream GXV3500.
				Control:      "trackID=" + strconv.FormatInt(int64(i), 10),
				Profile:      profile,
				KeyMgmtMikey: keyMgmtMikey,
				Formats:      formatsForDesc,
			})
		}
	}

	return out, nil
}

// Each selected session owns one reference, including sessions that
// reject the batch. A discarded queue leaves an unmatched count, so that
// batch goes to GC rather than being recycled while another writer uses it.
type sharedVideoBatch struct {
	remaining atomic.Int64
	wire      []byte
	chunks    [][]byte
}

var sharedVideoPool = sync.Pool{New: func() any { return new(sharedVideoBatch) }}

func newSharedVideoBatch(size int, readers uint64) *sharedVideoBatch {
	var b *sharedVideoBatch
	if size <= interleavedBatchSize {
		b = sharedVideoPool.Get().(*sharedVideoBatch)
	} else {
		b = new(sharedVideoBatch)
	}
	if cap(b.wire) < size {
		b.wire = make([]byte, size)
	} else {
		b.wire = b.wire[:size]
	}
	b.remaining.Store(int64(readers))
	return b
}

func (b *sharedVideoBatch) release() {
	if b.remaining.Add(-1) == 0 {
		b.recycle()
	}
}

func (b *sharedVideoBatch) recycle() {
	// Avoid retaining large keyframes or slices of an older backing array.
	if cap(b.wire) <= interleavedBatchSize {
		clear(b.chunks)
		b.chunks = b.chunks[:0]
		sharedVideoPool.Put(b)
	}
}

// TryWriteVideoBatch sends a complete AU when all subscribed readers can
// share identical interleaved bytes. False means no packet was submitted.
func (st *ServerStream) TryWriteVideoBatch(medi *description.Media, pkts []*rtp.Packet, ntp time.Time) bool {
	st.mutex.RLock()
	defer st.mutex.RUnlock()

	if st.closed || st.Server.TLSConfig != nil || len(pkts) < 2 || len(pkts) > st.Server.WriteQueueSize {
		return false
	}
	sm := st.medias[medi]
	if sm == nil || sm.multicastWriter != nil || sm.srtpOutCtx != nil {
		return false
	}
	first := pkts[0]
	sf := sm.formats[first.PayloadType]
	if sf == nil {
		return false
	}
	switch sf.format.(type) {
	case *format.H264, *format.H265:
	default:
		return false
	}
	channel := -1
	readers := uint64(0)
	for r := range st.activeUnicastReaders {
		if m := r.setuppedMedias[medi]; m != nil {
			if r.setuppedTransport.Protocol != ProtocolTCP || r.tcpConn.tunnel != TunnelNone ||
				m.srtpOutCtx != nil || (channel >= 0 && channel != m.tcpChannel) {
				return false
			}
			channel = m.tcpChannel
			readers++
		}
	}
	if readers == 0 {
		return false
	}

	// Validate the entire AU before committing any data. Keep the buffers
	// immutable until the last session has drained its own queue.
	total := 0
	for _, p := range pkts {
		n := p.MarshalSize()
		if p.PayloadType != first.PayloadType || p.Timestamp != first.Timestamp || n > st.Server.MaxPacketSize {
			return false
		}
		total += n + 4
	}
	batch := newSharedVideoBatch(total, readers)
	wire := batch.wire
	start, pos := 0, 0
	for _, p := range pkts {
		pkt := *p
		pkt.SSRC = sf.localSSRC
		n, err := pkt.MarshalTo(wire[pos+4:])
		if err != nil {
			batch.recycle()
			return false
		}
		if pos-start+4+n > interleavedBatchSize {
			batch.chunks = append(batch.chunks, wire[start:pos])
			start = pos
		}
		wire[pos], wire[pos+1] = base.InterleavedFrameMagicByte, byte(channel)
		binary.BigEndian.PutUint16(wire[pos+2:], uint16(n))
		pos += 4 + n
	}
	batch.chunks = append(batch.chunks, wire[start:])
	size := uint64(total - 4*len(pkts))
	var report rtpsender.Batch
	for _, p := range pkts {
		p.SSRC = sf.localSSRC
		report.Add(p, sf.format.PTSEqualsDTS(p))
	}
	for r := range st.activeUnicastReaders {
		if m := r.setuppedMedias[medi]; m != nil {
			f := m.formats[first.PayloadType]
			f.rtpSender.ProcessBatch(report, ntp)
			m.bytesSent.Add(size)
			if err := r.queueVideoBatch(len(pkts), batch); err != nil {
				r.onStreamWriteError(err)
			}
		}
	}
	sm.bytesSent.Add(size * readers)
	sf.updateRTPInfo(pkts[len(pkts)-1], ntp, readers*uint64(len(pkts)))
	return true
}

// TryUpdateIdleVideo records RTP-Info for a locally fragmented frame when
// DESCRIBE created this stream but no transport needs the actual packets.
func (st *ServerStream) TryUpdateIdleVideo(medi *description.Media, pt uint8, packetSize int, last uint16, ts uint32, ntp time.Time) bool {
	st.mutex.RLock()
	defer st.mutex.RUnlock()
	if st.closed || len(st.activeUnicastReaders) != 0 || st.Server.TLSConfig != nil || packetSize > st.Server.MaxPacketSize {
		return false
	}
	sm := st.medias[medi]
	if sm == nil || sm.multicastWriter != nil || sm.srtpOutCtx != nil || sm.formats[pt] == nil {
		return false
	}
	sm.formats[pt].updateRTPInfo(&rtp.Packet{Header: rtp.Header{SequenceNumber: last, Timestamp: ts}}, ntp, 0)
	return true
}
