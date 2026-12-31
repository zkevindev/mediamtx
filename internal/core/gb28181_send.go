package core

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/mpeg4audio"
	"github.com/google/uuid"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"

	"github.com/bluenviron/mediamtx/internal/defs"
	"github.com/bluenviron/mediamtx/internal/formatlabel"
	"github.com/bluenviron/mediamtx/internal/logger"
	"github.com/bluenviron/mediamtx/internal/protocols/gb28181"
	"github.com/bluenviron/mediamtx/internal/protocols/rtpmpegps"
	"github.com/bluenviron/mediamtx/internal/restrictnetwork"
	"github.com/bluenviron/mediamtx/internal/stream"
	"github.com/bluenviron/mediamtx/internal/unit"
)

const defaultGB28181SendTimeout = 30

func scalePTS90k(pts, clockRate int64) int64 {
	q := pts / clockRate
	r := pts % clockRate
	return q*90000 + r*90000/clockRate
}

func ensureH264Params(au [][]byte, sps, pps *[]byte) [][]byte {
	var hasSPS, hasPPS bool
	for _, nalu := range au {
		if len(nalu) == 0 {
			continue
		}
		switch h264.NALUType(nalu[0] & 0x1f) {
		case h264.NALUTypeSPS:
			hasSPS = true
			*sps = nalu
		case h264.NALUTypePPS:
			hasPPS = true
			*pps = nalu
		}
	}
	if (hasSPS && hasPPS) || len(*sps) == 0 || len(*pps) == 0 {
		return au
	}
	out := make([][]byte, 0, len(au)+2)
	if !hasSPS {
		out = append(out, *sps)
	}
	if !hasPPS {
		out = append(out, *pps)
	}
	return append(out, au...)
}

func ensureH265Params(au [][]byte, vps, sps, pps *[]byte) [][]byte {
	var hasVPS, hasSPS, hasPPS bool
	for _, nalu := range au {
		if len(nalu) < 2 {
			continue
		}
		switch h265.NALUType((nalu[0] >> 1) & 0x3f) {
		case h265.NALUType_VPS_NUT:
			hasVPS = true
			*vps = nalu
		case h265.NALUType_SPS_NUT:
			hasSPS = true
			*sps = nalu
		case h265.NALUType_PPS_NUT:
			hasPPS = true
			*pps = nalu
		}
	}
	if (hasVPS && hasSPS && hasPPS) || len(*vps) == 0 || len(*sps) == 0 || len(*pps) == 0 {
		return au
	}
	out := make([][]byte, 0, len(au)+3)
	if !hasVPS {
		out = append(out, *vps)
	}
	if !hasSPS {
		out = append(out, *sps)
	}
	if !hasPPS {
		out = append(out, *pps)
	}
	return append(out, au...)
}

type sharedUDPRouteKey struct {
	remote string
	ssrc   uint32
}

type sharedUDPSender struct {
	poolKey string
	conn    *net.UDPConn
	routes  map[sharedUDPRouteKey]struct{}
}

type gbSenderTrackSelection struct {
	codecs []string

	ps         format.Format
	videoMedia *description.Media
	videoH264  *format.H264
	videoH265  *format.H265
	videoType  byte

	audioMedia *description.Media
	audioG711  *format.G711
	audioAAC   *format.MPEG4Audio
	audioType  byte
}

func selectGBSenderTracks(desc *description.Session, onlyVideo, onlyAudio bool) (*gbSenderTrackSelection, error) {
	sel := &gbSenderTrackSelection{}

	// A PS track already multiplexes all elementary streams. Never silently
	// discard other media or treat a generic RTP track as PS based on PT.
	if len(desc.Medias) == 1 && len(desc.Medias[0].Formats) == 1 {
		media := desc.Medias[0]
		if ps := media.Formats[0]; rtpmpegps.IsFormat(ps) {
			if onlyVideo || onlyAudio {
				return nil, fmt.Errorf("PS passthrough does not support onlyVideo or onlyAudio")
			}
			sel.ps = ps
			sel.videoMedia = media
			sel.codecs = []string{string(formatlabel.MPEGPS)}
			return sel, nil
		}
	}

	if !onlyAudio {
		var avc *format.H264
		var hevc *format.H265
		if media := desc.FindFormat(&avc); media != nil {
			sel.videoMedia = media
			sel.videoH264 = avc
			sel.videoType = gb28181.H264
			sel.codecs = append(sel.codecs, string(formatlabel.H264))
		} else if media = desc.FindFormat(&hevc); media != nil {
			sel.videoMedia = media
			sel.videoH265 = hevc
			sel.videoType = gb28181.H265
			sel.codecs = append(sel.codecs, string(formatlabel.H265))
		}
	}

	if !onlyVideo {
		// Prefer G.711 over AAC for broad GB/T 28181 upstream platform compatibility.
		for _, media := range desc.Medias {
			for _, forma := range media.Formats {
				g711, ok := forma.(*format.G711)
				if ok && g711.ChannelCount == 1 && g711.SampleRate == 8000 {
					sel.audioMedia = media
					sel.audioG711 = g711
					sel.codecs = append(sel.codecs, string(formatlabel.G711))
					if g711.MULaw {
						sel.audioType = gb28181.PCMU
					} else {
						sel.audioType = gb28181.PCMA
					}
					break
				}
			}
			if sel.audioG711 != nil {
				break
			}
		}
		if sel.audioG711 == nil {
			var aac *format.MPEG4Audio
			if media := desc.FindFormat(&aac); media != nil && aac.Config != nil && aac.ClockRate() > 0 {
				sel.audioMedia = media
				sel.audioAAC = aac
				sel.audioType = gb28181.AAC
				sel.codecs = append(sel.codecs, string(formatlabel.MPEG4Audio))
			}
		}
	}

	if sel.videoType == 0 && sel.audioType == 0 {
		return nil, fmt.Errorf("stream has no GB28181-compatible tracks")
	}
	return sel, nil
}

func normalizeGBSend(req *defs.APIGB28181SendOpen) (uint32, error) {
	if err := validateReceiverStream(req.Stream); err != nil {
		return 0, err
	}
	if req.OnlyVideo && req.OnlyAudio {
		return 0, fmt.Errorf("onlyVideo and onlyAudio cannot both be true")
	}
	if req.SSRC == "" {
		return 0, fmt.Errorf("ssrc is required")
	}
	ssrcVal, err := strconv.ParseUint(req.SSRC, 10, 32)
	if err != nil || ssrcVal == 0 || len(req.SSRC) > 10 {
		return 0, fmt.Errorf("ssrc must be a nonzero decimal uint32 of at most ten digits")
	}
	req.SSRC = fmt.Sprintf("%010d", ssrcVal)

	if req.AudioRTP != "" {
		if req.OnlyVideo || (req.AudioRTP != "PCMA" && req.AudioRTP != "PCMU") {
			return 0, fmt.Errorf("audioRTP requires PCMA or PCMU and no video")
		}
		req.OnlyAudio = true
		pt := uint8(0)
		if req.AudioRTP == "PCMA" {
			pt = 8
		}
		if req.PayloadType != 0 && req.PayloadType != pt {
			return 0, fmt.Errorf("unexpected G.711 payload type")
		}
		req.PayloadType = pt
	} else if err = normalizeGBPayloadType(&req.PayloadType); err != nil {
		return 0, err
	}

	var remoteAddr netip.AddrPort
	switch req.Transport {
	case "", "udp":
		req.Transport = "udp"
	case "tcp", "tcp-active":
		req.Transport = "tcp-active"
	case "tcp-passive":
	default:
		return 0, fmt.Errorf("transport must be udp, tcp-active or tcp-passive")
	}

	if req.Transport == "tcp-passive" {
		if req.RemoteAddr != "" {
			return 0, fmt.Errorf("remoteAddr is not supported for tcp-passive")
		}
		if req.Timeout == 0 {
			req.Timeout = defaultGB28181SendTimeout
		}
	} else {
		remote, parseErr := netip.ParseAddrPort(req.RemoteAddr)
		ip := remote.Addr().Unmap()
		if parseErr != nil || remote.Port() == 0 || remote.Addr().Zone() != "" ||
			ip.IsUnspecified() || ip.IsMulticast() {
			return 0, fmt.Errorf("%s requires remoteAddr with a unicast IP and nonzero port", req.Transport)
		}
		// IPv4 and IPv4-mapped addresses identify the same UDP route.
		remoteAddr = netip.AddrPortFrom(ip, remote.Port())
		req.RemoteAddr = remoteAddr.String()
	}

	if req.RTCPMux && (req.Multiplex || req.Transport != "udp") {
		return 0, fmt.Errorf("rtcpMux requires a dedicated UDP socket")
	}
	if req.RTCPTimeout != 0 && (req.Multiplex || req.Transport != "udp") {
		return 0, fmt.Errorf("rtcpTimeout requires a dedicated UDP socket")
	}
	if req.Multiplex && req.Transport != "udp" {
		return 0, fmt.Errorf("multiplex is only supported for udp transport")
	}

	if req.LocalIP == "" {
		if remoteAddr.IsValid() && remoteAddr.Addr().Is6() {
			req.LocalIP = "::"
		} else {
			req.LocalIP = "0.0.0.0"
		}
	} else {
		ip, parseErr := netip.ParseAddr(req.LocalIP)
		if parseErr != nil || ip.Zone() != "" || ip.IsMulticast() {
			return 0, fmt.Errorf("invalid localIP")
		}
		ip = ip.Unmap()
		if remoteAddr.IsValid() && ip.Is4() != remoteAddr.Addr().Is4() && ip != netip.IPv6Unspecified() {
			return 0, fmt.Errorf("localIP and remoteAddr must use the same IP version")
		}
		req.LocalIP = ip.String()
	}

	return uint32(ssrcVal), nil
}

type gbSender struct {
	rawSequence  uint16
	pm           *pathManager
	id           string
	created      time.Time
	req          defs.APIGB28181SendOpen
	ssrc         uint32
	writeTimeout time.Duration
	maxPayload   int

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	path    defs.Path
	stream  *stream.Stream
	tracks  *gbSenderTrackSelection
	encoder gb28181.Encoder

	udpConn     *net.UDPConn
	udpShared   *sharedUDPSender
	udpRemote   *net.UDPAddr
	tcpConn     net.Conn
	tcpListener net.Listener

	closeTransportOnce sync.Once

	mu         sync.RWMutex
	state      defs.APIGB28181SendState
	localAddr  string
	localPort  uint16
	remoteAddr string
	lastError  string
	reader     *stream.Reader
	discarded  uint64

	// A reader can be stopped while mu is held. Its packet writer must
	// never acquire mu, including when publishing RTCP statistics.
	rtcpMu                              sync.Mutex
	rtcpOctets                          uint32
	nextReport                          time.Time
	lastReport                          time.Time
	lastLSR                             uint32
	senderReports, receiverReports      uint64
	fractionLost, jitterMS, roundTripMS *float64

	outboundBytes   atomic.Uint64
	outboundPackets atomic.Uint64
	extraPackets    atomic.Uint64
	oversizedDrops  atomic.Uint64
}

// Log implements logger.Writer.
func (s *gbSender) Log(level logger.Level, formatStr string, args ...any) {
	s.pm.Log(level, "[GB28181 sender %s] "+formatStr, append([]any{s.id}, args...)...)
}

// Close implements defs.Reader.
func (s *gbSender) Close() {
	s.cancel()
}

// APIReaderDescribe implements defs.Reader.
func (s *gbSender) APIReaderDescribe() *defs.APIPathReader {
	return &defs.APIPathReader{
		Type: defs.APIPathReaderTypeGB28181Sender,
		ID:   s.id,
	}
}

func (s *gbSender) snapshot() defs.APIGB28181SendSession {
	s.mu.RLock()
	state := s.state
	localAddr := s.localAddr
	localPort := s.localPort
	remoteAddr := s.remoteAddr
	lastError := s.lastError
	discarded := s.discarded
	var codecs []string
	var passthrough bool
	if s.tracks != nil {
		codecs = s.tracks.codecs
		passthrough = s.tracks.ps != nil
	}
	if s.reader != nil {
		discarded += s.reader.OutboundFramesDiscarded()
	}
	s.mu.RUnlock()
	s.rtcpMu.Lock()
	defer s.rtcpMu.Unlock()

	return defs.APIGB28181SendSession{
		RTCPMux:                    s.req.RTCPMux,
		RTCPSenderReports:          s.senderReports,
		RTCPReceiverReports:        s.receiverReports,
		RTCPFractionLost:           s.fractionLost,
		RTCPJitterMS:               s.jitterMS,
		RTCPRoundTripMS:            s.roundTripMS,
		Codecs:                     codecs,
		AudioRTP:                   s.req.AudioRTP,
		RTCPTimeout:                s.req.RTCPTimeout,
		ID:                         s.id,
		Stream:                     s.req.Stream,
		Created:                    s.created,
		State:                      state,
		Transport:                  s.req.Transport,
		LocalAddr:                  localAddr,
		LocalPort:                  localPort,
		Multiplex:                  s.req.Multiplex,
		RemoteAddr:                 remoteAddr,
		SSRC:                       s.req.SSRC,
		PayloadType:                s.req.PayloadType,
		Passthrough:                passthrough,
		OnlyVideo:                  s.req.OnlyVideo,
		OnlyAudio:                  s.req.OnlyAudio,
		Timeout:                    s.req.Timeout,
		OutboundBytes:              s.outboundBytes.Load(),
		OutboundRTPPackets:         s.outboundPackets.Load(),
		ExtraRTPPackets:            s.extraPackets.Load(),
		OversizedRTPPacketsDropped: s.oversizedDrops.Load(),
		OutboundFramesDiscarded:    discarded,
		LastError:                  lastError,
	}
}

func (s *gbSender) closeTransport() {
	s.closeTransportOnce.Do(func() {
		if s.udpShared != nil {
			s.pm.releaseSharedUDPSender(s.udpShared, sharedUDPRouteKey{remote: s.req.RemoteAddr, ssrc: s.ssrc})
		} else if s.udpConn != nil {
			_ = s.udpConn.Close()
		}
		if s.tcpConn != nil {
			_ = s.tcpConn.Close()
		}
		if s.tcpListener != nil {
			_ = s.tcpListener.Close()
		}
	})
}

func (s *gbSender) setError(err error) {
	if err == nil || errors.Is(err, context.Canceled) {
		return
	}
	s.mu.Lock()
	s.state = defs.APIGB28181SendStateError
	s.lastError = err.Error()
	s.mu.Unlock()
}

func (s *gbSender) run() {
	defer close(s.done)
	defer s.cancel()
	defer func() {
		s.closeTransport()
		if s.path != nil {
			s.path.RemoveReader(defs.PathRemoveReaderReq{Author: s})
		}
		s.pm.removeGBSender(s.id)
		s.pm.events.emit(mediaEvent{Event: "sender.stopped", Stream: s.req.Stream, SessionID: s.id})
	}()

	// Only the pool can close a shared socket, after the last route is gone.
	if s.udpShared == nil {
		stopTransport := context.AfterFunc(s.ctx, func() {
			s.mu.RLock()
			l := s.tcpListener
			tc := s.tcpConn
			s.mu.RUnlock()
			if l != nil {
				_ = l.Close()
			}
			if tc != nil {
				_ = tc.Close()
			}
			if s.udpConn != nil {
				_ = s.udpConn.Close()
			}
		})
		defer stopTransport()
	}

	if s.req.Transport == "tcp-passive" {
		if err := s.acceptPassive(); err != nil {
			s.setError(err)
			if !errors.Is(err, context.Canceled) {
				s.Log(logger.Warn, "passive accept failed: %v", err)
			}
			return
		}
	}

	if s.tcpConn != nil {
		// Detect EOF even while waiting for a keyframe or a stalled source.
		go func() {
			_, _ = io.Copy(io.Discard, s.tcpConn)
			s.cancel()
		}()
	}

	if s.req.RTCPTimeout > 0 || s.req.RTCPMux {
		go s.watchReports()
	}
	if err := s.streamLoop(); err != nil && !errors.Is(err, context.Canceled) {
		s.setError(err)
		s.Log(logger.Warn, "stopped: %v", err)
	}
}

func (s *gbSender) acceptPassive() error {
	l := s.tcpListener
	if tl, ok := l.(*net.TCPListener); ok && s.req.Timeout > 0 {
		_ = tl.SetDeadline(time.Now().Add(time.Duration(s.req.Timeout) * time.Second))
	}
	conn, err := l.Accept()
	_ = l.Close()
	if err != nil {
		if s.ctx.Err() != nil {
			return context.Canceled
		}
		return err
	}
	s.mu.Lock()
	s.tcpListener = nil
	s.tcpConn = conn
	s.remoteAddr = conn.RemoteAddr().String()
	s.state = defs.APIGB28181SendStateStreaming
	s.mu.Unlock()

	if s.ctx.Err() != nil {
		_ = conn.Close()
		return context.Canceled
	}
	return nil
}

// Keep queue drops for the lifetime of the sender, including across track changes.
func (s *gbSender) removeReaderLocked() {
	s.stream.RemoveReader(s.reader)
	s.discarded += s.reader.OutboundFramesDiscarded()
	s.reader = nil
}

// replaceStream runs on the path goroutine, including while a passive sender
// is waiting for its peer. Detach before reusing the encoder so RTP sequence
// numbers remain continuous and the first new keyframe cannot be missed.
func (s *gbSender) replaceStream(st *stream.Stream) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sel, err := s.selectTracks(st.OrigDesc)
	if err != nil {
		s.cancel()
		return
	}
	if s.reader != nil {
		s.removeReaderLocked()
		s.encoder.ChangeTracks(sel.videoType, sel.audioType)
		s.reader = s.newReader(sel)
		st.AddReader(s.reader)
	}
	s.stream, s.tracks = st, sel
}

func (s *gbSender) streamLoop() error {
	s.mu.Lock()
	sel := s.tracks
	s.encoder = gb28181.Encoder{
		SSRC: s.ssrc, PayloadType: s.req.PayloadType, MaxPayloadSize: s.maxPayload,
		VideoType: sel.videoType, AudioType: sel.audioType,
	}
	s.reader = s.newReader(sel)
	s.stream.AddReader(s.reader)
	r := s.reader
	s.mu.Unlock()

	s.Log(logger.Info, "streaming path '%s' via %s (%s -> %s, ssrc=%s)",
		s.req.Stream, s.req.Transport, s.localAddr, s.remoteAddr, s.req.SSRC)
	for {
		var err error
		select {
		case <-s.ctx.Done():
			err = context.Canceled
		case err = <-r.Error():
		}
		s.mu.Lock()
		if r == s.reader {
			s.removeReaderLocked()
			s.mu.Unlock()
			return err
		}
		// The previous queue was stopped by replaceStream.
		r = s.reader
		s.mu.Unlock()
	}
}

func (s *gbSender) newReader(sel *gbSenderTrackSelection) *stream.Reader {
	enc := &s.encoder

	var (
		extractDTS func([][]byte, int64) (int64, error)
		started    bool
		writeMu    sync.Mutex
		sendErr    error
	)

	sendPackets := func(pkts []*rtp.Packet) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		if sendErr != nil {
			return sendErr
		}
		for _, pkt := range pkts {
			if sel.ps != nil {
				// The input packet is shared with RTSP and other senders.
				out := *pkt
				out.SSRC, out.PayloadType = s.ssrc, s.req.PayloadType
				pkt = &out
			}
			raw, err := pkt.Marshal()
			if err != nil {
				sendErr = err
				return err
			}
			if err = s.writePacket(raw); err != nil {
				sendErr = err
				return err
			}
			if s.req.RTCPMux {
				s.sendReport(pkt)
			}
		}
		return nil
	}

	r := &stream.Reader{Parent: s}

	if sel.ps != nil {
		r.PreserveMPEGPSPackets = true
		// TCP keeps the original RFC 4571 packet boundaries. Each UDP
		// sender has its own sequence space, independent of RTSP and SRTP.
		resizer := rtpmpegps.Repacketizer{MaxPacketSize: s.pm.udpMaxPayloadSize}
		r.OnData(sel.videoMedia, sel.ps, func(u *unit.Unit) error {
			if s.req.Transport != "udp" {
				return sendPackets(u.RTPPackets)
			}
			pkts, err := resizer.Process(u.RTPPackets)
			if err != nil {
				if n := uint64(len(u.RTPPackets)); s.oversizedDrops.Add(n) == n {
					s.Log(logger.Warn, "dropping oversized PS packets: %v", err)
				}
				return nil
			}
			if err = sendPackets(pkts); err != nil {
				return err
			}
			if extra := len(pkts) - len(u.RTPPackets); extra > 0 {
				s.extraPackets.Add(uint64(extra))
			}
			return nil
		})
		return r
	}

	if sel.videoH264 != nil {
		d := &h264.DTSExtractor{}
		d.Initialize()
		extractDTS = d.Extract
		sps, pps := sel.videoH264.SPS, sel.videoH264.PPS
		r.OnData(sel.videoMedia, sel.videoH264, func(u *unit.Unit) error {
			if u.NilPayload() {
				return nil
			}
			au := u.Payload.(unit.PayloadH264)
			key := h264.IsRandomAccess(au)
			if !started && !key {
				return nil
			}
			if key {
				au = ensureH264Params(au, &sps, &pps)
			}
			dts, err := extractDTS(au, u.PTS)
			if err != nil {
				dts = u.PTS
			}
			annexB, err := h264.AnnexB(au).Marshal()
			if err != nil {
				return err
			}
			started = true
			pkts, err := enc.EncodeVideo(u.PTS, dts, annexB, key)
			if err != nil {
				return err
			}
			return sendPackets(pkts)
		})
	} else if sel.videoH265 != nil {
		d := &h265.DTSExtractor{}
		d.Initialize()
		extractDTS = d.Extract
		vps, sps, pps := sel.videoH265.VPS, sel.videoH265.SPS, sel.videoH265.PPS
		r.OnData(sel.videoMedia, sel.videoH265, func(u *unit.Unit) error {
			if u.NilPayload() {
				return nil
			}
			au := u.Payload.(unit.PayloadH265)
			key := h265.IsRandomAccess(au)
			if !started && !key {
				return nil
			}
			if key {
				au = ensureH265Params(au, &vps, &sps, &pps)
			}
			dts, err := extractDTS(au, u.PTS)
			if err != nil {
				dts = u.PTS
			}
			annexB, err := h264.AnnexB(au).Marshal()
			if err != nil {
				return err
			}
			started = true
			pkts, err := enc.EncodeVideo(u.PTS, dts, annexB, key)
			if err != nil {
				return err
			}
			return sendPackets(pkts)
		})
	}

	if sel.audioG711 != nil {
		clockRate := int64(sel.audioG711.ClockRate())
		r.OnData(sel.audioMedia, sel.audioG711, func(u *unit.Unit) error {
			if u.NilPayload() || (sel.videoType != 0 && !started) {
				return nil
			}
			payload := []byte(u.Payload.(unit.PayloadG711))
			if len(payload) == 0 {
				return nil
			}
			if s.req.AudioRTP != "" {
				for off := 0; off < len(payload); {
					end := min(len(payload), off+min(160, s.maxPayload))
					pkt := &rtp.Packet{
						Version:        2,
						Marker:         !started,
						PayloadType:    s.req.PayloadType,
						SSRC:           s.ssrc,
						Timestamp:      uint32(u.PTS) + uint32(off),
						SequenceNumber: s.rawSequence,
						Payload:        payload[off:end],
					}
					s.rawSequence++
					started = true
					if err := sendPackets([]*rtp.Packet{pkt}); err != nil {
						return err
					}
					off = end
				}
				return nil
			}
			pts90k := scalePTS90k(u.PTS, clockRate)
			pkts, err := enc.EncodeAudio(pts90k, payload)
			if err != nil {
				return err
			}
			return sendPackets(pkts)
		})
	} else if sel.audioAAC != nil {
		cfg := sel.audioAAC.Config
		clockRate := int64(sel.audioAAC.ClockRate())
		r.OnData(sel.audioMedia, sel.audioAAC, func(u *unit.Unit) error {
			if u.NilPayload() || (sel.videoType != 0 && !started) {
				return nil
			}
			for i, au := range u.Payload.(unit.PayloadMPEG4Audio) {
				adts, err := mpeg4audio.ADTSPackets{{
					Type:          cfg.Type,
					SampleRate:    cfg.SampleRate,
					ChannelConfig: cfg.ChannelConfig,
					AU:            au,
				}}.Marshal()
				if err != nil {
					return err
				}
				pts := u.PTS + int64(i)*mpeg4audio.SamplesPerAccessUnit
				pts90k := scalePTS90k(pts, clockRate)
				pkts, err := enc.EncodeAudio(pts90k, adts)
				if err != nil {
					return err
				}
				if err = sendPackets(pkts); err != nil {
					return err
				}
			}
			return nil
		})
	}

	return r
}

func (s *gbSender) writePacket(raw []byte) error {
	if s.req.Transport == "udp" {
		if s.writeTimeout > 0 && s.udpShared == nil {
			_ = s.udpConn.SetWriteDeadline(time.Now().Add(s.writeTimeout))
		}
		n, err := s.udpConn.WriteToUDP(raw, s.udpRemote)
		if err != nil {
			return err
		}
		s.outboundBytes.Add(uint64(n))
		s.outboundPackets.Add(1)
		return nil
	}

	if len(raw) > 0xffff {
		return fmt.Errorf("RTP packet exceeds RFC 4571 limit: %d", len(raw))
	}
	if s.writeTimeout > 0 {
		_ = s.tcpConn.SetWriteDeadline(time.Now().Add(s.writeTimeout))
	}
	frame := make([]byte, 2+len(raw))
	binary.BigEndian.PutUint16(frame[:2], uint16(len(raw)))
	copy(frame[2:], raw)
	n, err := s.tcpConn.Write(frame)
	if err != nil {
		return err
	}
	s.outboundBytes.Add(uint64(n))
	s.outboundPackets.Add(1)
	return nil
}

func bindSenderPort[T any](
	ctx context.Context,
	first, last int,
	host string,
	port uint16,
	open func(addr string) (T, error),
) (T, error) {
	if port != 0 || first == 0 {
		return open(net.JoinHostPort(host, strconv.Itoa(int(port))))
	}
	var zero T
	count := last - first + 1
	offset := rand.IntN(count)
	for i := range count {
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		n := first + (offset+i)%count
		res, err := open(net.JoinHostPort(host, strconv.Itoa(n)))
		if !errors.Is(err, syscall.EADDRINUSE) {
			return res, err
		}
	}
	return zero, fmt.Errorf("%w: GB28181 port range %d-%d exhausted", defs.ErrGB28181Conflict, first, last)
}

func (pm *pathManager) acquireSharedUDPSender(
	ctx context.Context,
	first, last int,
	localIP string,
	localPort uint16,
	route sharedUDPRouteKey,
) (*sharedUDPSender, error) {
	poolKey := net.JoinHostPort(localIP, strconv.Itoa(int(localPort)))

	// Serialize lookup, bind and publication so concurrent requests for a
	// fixed port cannot race each other to bind the same address.
	pm.gbSendPoolMu.Lock()
	defer pm.gbSendPoolMu.Unlock()

	if existing := pm.gbSendPool[poolKey]; existing != nil {
		if _, dup := existing.routes[route]; dup {
			return nil, fmt.Errorf("%w: duplicate remoteAddr and SSRC on shared UDP sender", defs.ErrGB28181Conflict)
		}
		existing.routes[route] = struct{}{}
		return existing, nil
	}

	conn, err := bindSenderPort(
		ctx, first, last, localIP, localPort,
		func(addr string) (*net.UDPConn, error) {
			network, hostPort := restrictnetwork.Restrict("udp", addr)
			laddr, resolveErr := net.ResolveUDPAddr(network, hostPort)
			if resolveErr != nil {
				return nil, resolveErr
			}
			return net.ListenUDP(network, laddr)
		},
	)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", defs.ErrGB28181Conflict, err)
	}
	if pm.udpWriteBufferSize != 0 {
		_ = conn.SetWriteBuffer(int(pm.udpWriteBufferSize))
	}

	sh := &sharedUDPSender{
		poolKey: poolKey,
		conn:    conn,
		routes:  map[sharedUDPRouteKey]struct{}{route: {}},
	}
	pm.gbSendPool[poolKey] = sh
	return sh, nil
}

func (pm *pathManager) releaseSharedUDPSender(sh *sharedUDPSender, route sharedUDPRouteKey) {
	pm.gbSendPoolMu.Lock()
	defer pm.gbSendPoolMu.Unlock()

	delete(sh.routes, route)
	if len(sh.routes) == 0 && pm.gbSendPool[sh.poolKey] == sh {
		delete(pm.gbSendPool, sh.poolKey)
		_ = sh.conn.Close()
	}
}

func (s *gbSender) openTransport(ctx context.Context, first, last int) error {
	switch s.req.Transport {
	case "udp":
		remote, err := net.ResolveUDPAddr("udp", s.req.RemoteAddr)
		if err != nil {
			return err
		}
		var conn *net.UDPConn
		if s.req.Multiplex {
			sh, acquireErr := s.pm.acquireSharedUDPSender(
				ctx, first, last, s.req.LocalIP, s.req.LocalPort,
				sharedUDPRouteKey{remote: s.req.RemoteAddr, ssrc: s.ssrc},
			)
			if acquireErr != nil {
				return acquireErr
			}
			s.udpShared = sh
			conn = sh.conn
		} else {
			conn, err = bindSenderPort(
				ctx, first, last, s.req.LocalIP, s.req.LocalPort,
				func(addr string) (*net.UDPConn, error) {
					network, hostPort := restrictnetwork.Restrict("udp", addr)
					laddr, resolveErr := net.ResolveUDPAddr(network, hostPort)
					if resolveErr != nil {
						return nil, resolveErr
					}
					return net.ListenUDP(network, laddr)
				},
			)
			if err != nil {
				return fmt.Errorf("%w: %w", defs.ErrGB28181Conflict, err)
			}
			if s.pm.udpWriteBufferSize != 0 {
				_ = conn.SetWriteBuffer(int(s.pm.udpWriteBufferSize))
			}
		}
		local := conn.LocalAddr().(*net.UDPAddr)
		s.udpConn = conn
		s.udpRemote = remote
		s.localAddr = local.String()
		s.localPort = uint16(local.Port)
		s.remoteAddr = remote.String()
		s.state = defs.APIGB28181SendStateStreaming
		return nil

	case "tcp-active":
		dialTimeout := time.Duration(s.pm.readTimeout)
		if dialTimeout <= 0 {
			dialTimeout = 10 * time.Second
		}
		conn, err := bindSenderPort(ctx, first, last, s.req.LocalIP, s.req.LocalPort, func(addr string) (net.Conn, error) {
			network, hostPort := restrictnetwork.Restrict("tcp", addr)
			laddr, resolveErr := net.ResolveTCPAddr(network, hostPort)
			if resolveErr != nil {
				return nil, resolveErr
			}
			dialCtx, cancel := context.WithTimeout(ctx, dialTimeout)
			defer cancel()
			return (&net.Dialer{LocalAddr: laddr}).DialContext(dialCtx, network, s.req.RemoteAddr)
		})
		if err != nil {
			return fmt.Errorf("%w: %w", defs.ErrGB28181Conflict, err)
		}
		local := conn.LocalAddr().(*net.TCPAddr)
		s.tcpConn = conn
		s.localAddr = local.String()
		s.localPort = uint16(local.Port)
		s.remoteAddr = conn.RemoteAddr().String()
		s.state = defs.APIGB28181SendStateStreaming
		return nil

	case "tcp-passive":
		l, err := bindSenderPort(ctx, first, last, s.req.LocalIP, s.req.LocalPort, func(addr string) (net.Listener, error) {
			return net.Listen(restrictnetwork.Restrict("tcp", addr))
		})
		if err != nil {
			return fmt.Errorf("%w: %w", defs.ErrGB28181Conflict, err)
		}
		local := l.Addr().(*net.TCPAddr)
		s.tcpListener = l
		s.localAddr = local.String()
		s.localPort = uint16(local.Port)
		s.state = defs.APIGB28181SendStateWaiting
		return nil

	default:
		return fmt.Errorf("unsupported transport %q", s.req.Transport)
	}
}

func (pm *pathManager) removeGBSender(id string) {
	pm.gbSendersMu.Lock()
	delete(pm.gbSenders, id)
	pm.gbSendersMu.Unlock()
}

func (pm *pathManager) closeAllGBSenders() {
	pm.gbSendersMu.Lock()
	senders := make([]*gbSender, 0, len(pm.gbSenders))
	for _, s := range pm.gbSenders {
		senders = append(senders, s)
	}
	pm.gbSendersMu.Unlock()

	for _, s := range senders {
		s.Close()
	}
	for _, s := range senders {
		<-s.done
	}
}

// GB28181SendOpen starts a temporary PS/RTP sender reading from an active path.
func (pm *pathManager) GB28181SendOpen(
	ctx context.Context,
	req defs.APIGB28181SendOpen,
) (*defs.APIGB28181SendSession, error) {
	ssrcVal, err := normalizeGBSend(&req)
	if err != nil {
		return nil, err
	}

	maxPayload := gb28181.DefaultMaxPayloadSize
	if pm.udpMaxPayloadSize > 12 && pm.udpMaxPayloadSize-12 < maxPayload {
		maxPayload = pm.udpMaxPayloadSize - 12
	}

	sCtx, cancel := context.WithCancel(pm.ctx)
	s := &gbSender{
		pm:           pm,
		id:           uuid.NewString(),
		created:      time.Now(),
		req:          req,
		ssrc:         ssrcVal,
		writeTimeout: time.Duration(pm.writeTimeout),
		maxPayload:   maxPayload,
		ctx:          sCtx,
		cancel:       cancel,
		done:         make(chan struct{}),
	}

	res, err := pm.AddReader(defs.PathAddReaderReq{
		Author: s,
		AccessRequest: defs.PathAccessRequest{
			Name:     req.Stream,
			SkipAuth: true,
		},
	})
	if err != nil {
		cancel()
		var noStream *defs.PathNoStreamAvailableError
		if errors.As(err, &noStream) || strings.Contains(err.Error(), "is not configured") {
			return nil, fmt.Errorf("%w: %s", defs.ErrGB28181SessionNotFound, err.Error())
		}
		return nil, err
	}

	sel, err := s.selectTracks(res.Stream.OrigDesc)
	if err != nil {
		cancel()
		res.Path.RemoveReader(defs.PathRemoveReaderReq{Author: s})
		return nil, err
	}

	s.path = res.Path
	s.mu.Lock()
	if s.stream == nil {
		s.stream, s.tracks = res.Stream, sel
	}
	s.mu.Unlock()

	var first, last int
	if pm.receiverConfig != nil {
		if c := pm.receiverConfig(); c != nil {
			first, last, _ = c.GB28181Ports()
		}
	}

	if err = s.openTransport(ctx, first, last); err != nil {
		cancel()
		res.Path.RemoveReader(defs.PathRemoveReaderReq{Author: s})
		return nil, err
	}

	pm.gbSendersMu.Lock()
	if pm.ctx.Err() != nil {
		pm.gbSendersMu.Unlock()
		cancel()
		s.closeTransport()
		res.Path.RemoveReader(defs.PathRemoveReaderReq{Author: s})
		return nil, context.Canceled
	}
	pm.gbSenders[s.id] = s
	pm.gbSendersMu.Unlock()

	snap := s.snapshot()
	go s.run()
	return &snap, nil
}

// GB28181SendClose stops one or more temporary PS/RTP sender sessions.
func (pm *pathManager) GB28181SendClose(_ context.Context, req defs.APIGB28181SendClose) error {
	if req.ID == "" && req.Stream == "" {
		return fmt.Errorf("id or stream is required")
	}
	if req.Stream != "" {
		if err := validateReceiverStream(req.Stream); err != nil {
			return err
		}
	}
	if req.SSRC != "" {
		val, err := strconv.ParseUint(req.SSRC, 10, 32)
		if err != nil || val == 0 || len(req.SSRC) > 10 {
			return fmt.Errorf("ssrc must be a nonzero decimal uint32 of at most ten digits")
		}
		req.SSRC = fmt.Sprintf("%010d", val)
	}

	pm.gbSendersMu.Lock()
	var targets []*gbSender
	if req.ID != "" {
		s := pm.gbSenders[req.ID]
		if s == nil {
			pm.gbSendersMu.Unlock()
			return defs.ErrGB28181SessionNotFound
		}
		if req.Stream != "" && s.req.Stream != req.Stream {
			pm.gbSendersMu.Unlock()
			return fmt.Errorf("%w: stream does not match session ID", defs.ErrGB28181Conflict)
		}
		if req.SSRC != "" && s.req.SSRC != req.SSRC {
			pm.gbSendersMu.Unlock()
			return fmt.Errorf("%w: ssrc does not match session ID", defs.ErrGB28181Conflict)
		}
		targets = []*gbSender{s}
	} else {
		for _, s := range pm.gbSenders {
			if s.req.Stream == req.Stream && (req.SSRC == "" || s.req.SSRC == req.SSRC) {
				targets = append(targets, s)
			}
		}
		if len(targets) == 0 {
			pm.gbSendersMu.Unlock()
			return defs.ErrGB28181SessionNotFound
		}
	}
	pm.gbSendersMu.Unlock()

	for _, s := range targets {
		s.Close()
	}
	for _, s := range targets {
		<-s.done
	}
	return nil
}

// GB28181SendList snapshots active temporary sender sessions, optionally filtered by stream.
func (pm *pathManager) GB28181SendList(_ context.Context, streamName string) ([]defs.APIGB28181SendSession, error) {
	pm.gbSendersMu.Lock()
	items := make([]defs.APIGB28181SendSession, 0, len(pm.gbSenders))
	for _, s := range pm.gbSenders {
		if streamName != "" && s.req.Stream != streamName {
			continue
		}
		items = append(items, s.snapshot())
	}
	pm.gbSendersMu.Unlock()

	sort.Slice(items, func(i, j int) bool {
		if !items[i].Created.Equal(items[j].Created) {
			return items[i].Created.Before(items[j].Created)
		}
		return items[i].ID < items[j].ID
	})
	return items, nil
}

// GB28181SendGet snapshots one active temporary sender session by ID.
func (pm *pathManager) GB28181SendGet(_ context.Context, id string) (*defs.APIGB28181SendSession, error) {
	pm.gbSendersMu.Lock()
	s := pm.gbSenders[id]
	pm.gbSendersMu.Unlock()
	if s == nil {
		return nil, defs.ErrGB28181SessionNotFound
	}
	snap := s.snapshot()
	return &snap, nil
}

func (s *gbSender) selectTracks(desc *description.Session) (*gbSenderTrackSelection, error) {
	sel, err := selectGBSenderTracks(desc, s.req.OnlyVideo, s.req.OnlyAudio)
	if err == nil && s.req.AudioRTP != "" && (sel.audioG711 == nil || sel.audioG711.MULaw != (s.req.AudioRTP == "PCMU")) {
		return nil, fmt.Errorf("path does not contain matching %s/8000 mono audio", s.req.AudioRTP)
	}
	return sel, err
}

// sendReport runs under the RTP writer lock. Count payload octets only.
func (s *gbSender) sendReport(pkt *rtp.Packet) {
	s.rtcpOctets += uint32(len(pkt.Payload))
	now := time.Now()
	if now.Before(s.nextReport) {
		return
	}
	s.nextReport = now.Add(time.Second)
	ntp := uint64(now.Unix()+2208988800)<<32 | (uint64(now.Nanosecond())<<32)/1_000_000_000
	sr := rtcp.SenderReport{
		SSRC: s.ssrc, NTPTime: ntp, RTPTime: pkt.Timestamp,
		PacketCount: uint32(s.outboundPackets.Load()), OctetCount: s.rtcpOctets,
	}
	raw, err := sr.Marshal()
	if err != nil {
		return
	}
	s.rtcpMu.Lock()
	defer s.rtcpMu.Unlock()
	if _, err = s.udpConn.WriteToUDP(raw, s.udpRemote); err == nil {
		s.senderReports++
		s.lastReport, s.lastLSR = now, uint32(ntp>>16)
	}
}

func (s *gbSender) receiveReport(block rtcp.ReceptionReport) {
	s.rtcpMu.Lock()
	defer s.rtcpMu.Unlock()
	s.receiverReports++
	s.fractionLost = new(float64(block.FractionLost) / 256)
	rate := 90.0
	if s.req.AudioRTP != "" {
		rate = 8
	}
	s.jitterMS = new(float64(block.Jitter) / rate)
	s.roundTripMS = nil
	if block.LastSenderReport != 0 && block.LastSenderReport == s.lastLSR {
		if rtt := time.Since(s.lastReport).Seconds() - float64(block.Delay)/65536; rtt >= 0 {
			s.roundTripMS = new(rtt * 1000)
		}
	}
}

// Explicit RTP/RTCP mux only. Unrelated datagrams never extend the deadline.
func (s *gbSender) watchReports() {
	timeout := time.Duration(s.req.RTCPTimeout) * time.Second
	var deadline time.Time
	if timeout > 0 {
		deadline = time.Now().Add(timeout)
	}
	buf := make([]byte, 4096)
	for s.ctx.Err() == nil {
		_ = s.udpConn.SetReadDeadline(deadline)
		n, peer, err := s.udpConn.ReadFromUDPAddrPort(buf)
		if err != nil || (timeout > 0 && !time.Now().Before(deadline)) {
			if s.ctx.Err() == nil {
				s.Log(logger.Warn, "RTCP feedback unavailable")
				s.cancel()
			}
			return
		}
		if peer.Addr().Unmap() != s.udpRemote.AddrPort().Addr().Unmap() || int(peer.Port()) != s.udpRemote.Port {
			continue
		}
		packets, err := rtcp.Unmarshal(buf[:n])
		if err != nil {
			continue
		}
		for _, packet := range packets {
			if report, ok := packet.(*rtcp.ReceiverReport); ok {
				for _, block := range report.Reports {
					if block.SSRC == s.ssrc {
						s.receiveReport(block)
						if timeout > 0 {
							deadline = time.Now().Add(timeout)
						}
					}
				}
			}
		}
	}
}
