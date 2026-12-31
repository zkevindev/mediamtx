// Package gb28181 contains the GB/T 28181 media source.
package gb28181

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/rtp"

	"github.com/bluenviron/mediamtx/internal/conf"
	"github.com/bluenviron/mediamtx/internal/defs"
	"github.com/bluenviron/mediamtx/internal/errordumper"
	"github.com/bluenviron/mediamtx/internal/logger"
	"github.com/bluenviron/mediamtx/internal/packetdumper"
	"github.com/bluenviron/mediamtx/internal/protocols/gb28181"
	"github.com/bluenviron/mediamtx/internal/protocols/tcp"
	"github.com/bluenviron/mediamtx/internal/protocols/udp"
	"github.com/bluenviron/mediamtx/internal/restrictnetwork"
)

type parent interface {
	logger.Writer
	SetReady(defs.PathSourceStaticSetReadyReq) defs.PathSourceStaticSetReadyRes
	SetNotReady()
}

// Source receives one PS-over-RTP stream per path.
type Source struct {
	Receiver          *Receiver
	Pool              *Pool
	DumpPackets       bool
	ReadTimeout       conf.Duration
	UDPReadBufferSize uint
	Parent            parent

	info                                               atomic.Pointer[defs.APIStaticSourceTypeSpecificGB28181]
	peer                                               atomic.Pointer[peer]
	shared                                             atomic.Pointer[listener]
	packets, lost, bytes, invalid, decodeErrors, drops atomic.Uint64
	reordered, late                                    atomic.Uint64
	video                                              videoState
	reports                                            atomic.Uint64
	repairs                                            atomic.Uint64
	timing                                             atomic.Pointer[rtpTiming]
}

type peer struct {
	addr string
	ssrc uint32
	udp  netip.AddrPort
}

// Log implements logger.Writer.
func (s *Source) Log(level logger.Level, format string, args ...any) {
	s.Parent.Log(level, "[GB28181 source] "+format, args...)
}

// Info returns runtime information.
func (s *Source) Info() defs.StaticSourceInfo {
	if info := s.snapshot(); info != nil {
		return defs.StaticSourceInfo{TypeSpecific: info}
	}
	return defs.StaticSourceInfo{}
}

func (s *Source) snapshot() *defs.APIStaticSourceTypeSpecificGB28181 {
	base := s.info.Load()
	if base == nil {
		return nil
	}
	item := *base
	if p := s.peer.Load(); p != nil {
		item.RemoteAddr = p.addr
		item.SSRC = new(p.ssrc)
	}
	item.InboundBytes = s.bytes.Load()
	item.InboundRTPPackets = s.packets.Load()
	item.InboundRTPPacketsLost = s.lost.Load()
	item.InboundRTPPacketsReordered = s.reordered.Load()
	item.InboundRTPPacketsLate = s.late.Load()
	item.InboundRTPPacketsInError = s.invalid.Load()
	item.DecodeErrors = s.decodeErrors.Load()
	item.WaitingKeyFrame = s.video.waiting.Load()
	item.SkippedVideoFrames = s.video.skipped.Load()
	item.QueueDrops = s.drops.Load()
	item.RTCPReceiverReports = s.reports.Load()
	item.TimestampRepairs = s.repairs.Load()
	if timing := s.timing.Load(); timing != nil {
		if v := timing.jitter.Load(); v >= 0 {
			item.JitterMS = new(float64(v) / (16 * 90))
		}
	}
	if ticks := s.video.gopTicks.Load(); ticks > 0 {
		item.GOPDuration = new(float64(ticks) / 90000)
	}
	if s.video.hasOffset.Load() {
		item.AudioVideoOffsetMS = new(float64(s.video.offsetTicks.Load()) / 90)
	}
	if l := s.shared.Load(); l != nil {
		l.mu.Lock()
		v := l.stats
		v.Routes = len(l.routes)
		l.mu.Unlock()
		item.Listener = &v
	}
	return &item
}

// APISourceDescribe implements StaticSource.
func (s *Source) APISourceDescribe() *defs.APIPathSource {
	return &defs.APIPathSource{Type: defs.APIPathSourceTypeGB28181Source, GB28181: s.snapshot()}
}

// Run implements StaticSource.
func (s *Source) Run(params defs.StaticSourceRunParams) (result error) {
	defer func() { s.signal(result) }()
	u, err := gb28181.ParseURL(params.ResolvedSource)
	if err != nil {
		return err
	}

	done := make(chan error)
	go func() {
		switch {
		case params.Conf != nil && params.Conf.GB28181Multiplex:
			done <- s.runShared(params.Context, u)
		case u.TCP:
			done <- s.runTCP(params.Context, u)
		default:
			done <- s.runUDP(params.Context, u)
		}
	}()

	for {
		select {
		case err = <-done:
			return err
		case <-params.ReloadConf:
		}
	}
}

func (s *Source) udpListener(address string) *udp.Listener {
	l := &udp.Listener{Address: address, UDPReadBufferSize: int(s.UDPReadBufferSize)}
	if s.DumpPackets {
		l.ListenPacket = func(network, address string) (net.PacketConn, error) {
			pc, err := net.ListenPacket(network, address)
			if err != nil {
				return nil, err
			}
			d := &packetdumper.PacketConn{Wrapped: pc, Prefix: "gb28181_source_udp"}
			if err = d.Initialize(); err != nil {
				pc.Close()
				return nil, err
			}
			return d, nil
		}
	}
	return l
}

func (s *Source) tcpListener(address string) (net.Listener, error) {
	l, err := net.Listen(restrictnetwork.Restrict("tcp", address))
	if err != nil {
		return nil, err
	}
	if s.DumpPackets {
		l = &packetdumper.Listener{Wrapped: l, Prefix: "gb28181_source_tcp"}
	}
	return l, nil
}

func (s *Source) runUDP(ctx context.Context, u *gb28181.URL) error {
	l, err := s.listenUDP(ctx, u.Address, u.Source)
	if err != nil {
		return err
	}
	closeListener := sync.OnceFunc(func() { _ = l.Close() })
	defer closeListener()
	stop := context.AfterFunc(ctx, closeListener)
	defer stop()
	addr := l.LocalAddr().String()
	s.bound(u, &defs.APIStaticSourceTypeSpecificGB28181{LocalAddr: addr, Transport: "udp"})
	defer s.info.Store(nil)
	s.Log(logger.Info, "listening on %s (UDP)", addr)

	for {
		err = s.readConn(ctx, u, l)
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			return err
		}
		// Keep the port bound while waiting for a new session.
		if err = l.SetReadDeadline(time.Time{}); err != nil {
			return err
		}
	}
}

func (s *Source) runTCP(ctx context.Context, u *gb28181.URL) error {
	if u.Active {
		dialCtx, cancel := context.WithTimeout(ctx, time.Duration(s.ReadTimeout))
		dial := (&net.Dialer{}).DialContext
		if s.DumpPackets {
			dial = (&packetdumper.DialContext{Prefix: "gb28181_source_tcp"}).Do
		}
		conn, err := dial(dialCtx, "tcp", u.Address)
		cancel()
		if err != nil {
			return err
		}
		s.bound(u, &defs.APIStaticSourceTypeSpecificGB28181{
			LocalAddr: conn.LocalAddr().String(), RemoteAddr: conn.RemoteAddr().String(), Transport: "tcp-active",
		})
		defer s.info.Store(nil)
		return s.readTCP(ctx, u, conn)
	}

	l, err := bind(ctx, s.Receiver, u.Address, s.tcpListener)
	if err != nil {
		return err
	}
	defer l.Close()
	stop := context.AfterFunc(ctx, func() { l.Close() })
	defer stop()
	addr := l.Addr().String()
	s.bound(u, &defs.APIStaticSourceTypeSpecificGB28181{LocalAddr: addr, Transport: "tcp-passive"})
	defer s.info.Store(nil)
	s.Log(logger.Info, "listening on %s (TCP)", addr)

	for {
		conn, acceptErr := l.Accept()
		if acceptErr != nil {
			return acceptErr
		}
		if u.Source != nil && !conn.RemoteAddr().(*net.TCPAddr).IP.Equal(u.Source) {
			conn.Close()
			continue
		}
		err = s.readTCP(ctx, u, conn)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		s.Log(logger.Info, "connection closed: %v", err)
	}
}

func (s *Source) readTCP(ctx context.Context, u *gb28181.URL, conn net.Conn) error {
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	conn.SetReadDeadline(time.Now().Add(time.Duration(s.ReadTimeout)))
	return s.readConn(ctx, u, conn)
}

// RFC 4571 frames often arrive in bursts. Buffer the length prefixes
// and payloads together without waiting for a complete burst.
type tcpPacketReader struct {
	reader *bufio.Reader
	buf    []byte
}

func newTCPPacketReader(r io.Reader) *tcpPacketReader {
	return &tcpPacketReader{reader: bufio.NewReaderSize(r, 16*1024), buf: make([]byte, 2048)}
}

// The returned packet is valid until the next read.
func (r *tcpPacketReader) read() ([]byte, error) {
	for {
		if _, err := io.ReadFull(r.reader, r.buf[:2]); err != nil {
			return nil, err
		}
		size := int(binary.BigEndian.Uint16(r.buf))
		if size == 0 {
			continue // null frame (keepalive)
		}
		if size > len(r.buf) {
			r.buf = make([]byte, size)
		}
		if _, err := io.ReadFull(r.reader, r.buf[:size]); err != nil {
			return nil, err
		}
		return r.buf[:size], nil
	}
}

func (s *Source) readConn(ctx context.Context, u *gb28181.URL, conn net.Conn) error {
	if u.TCP && s.Receiver != nil {
		s.Receiver.setRefresh(conn.SetReadDeadline)
		defer s.Receiver.setRefresh(nil)
	}
	if u.TCP {
		r := newTCPPacketReader(conn)
		return s.readSession(ctx, u, func() ([]byte, net.Addr, error) {
			buf, err := r.read()
			return buf, conn.RemoteAddr(), err
		}, conn.SetReadDeadline, nil)
	}
	buf := make([]byte, 65535)
	return s.readSession(ctx, u, func() ([]byte, net.Addr, error) {
		n, addr, err := conn.(*udp.Listener).ReadFrom(buf)
		return buf[:n], addr, err
	}, conn.SetReadDeadline, conn.(*udp.Listener))
}

func (s *Source) readSession(ctx context.Context, u *gb28181.URL,
	read func() ([]byte, net.Addr, error), setDeadline func(time.Time) error, socket *udp.Listener,
) error {
	decodeErrors := &errordumper.Dumper{OnReport: func(count uint64, last error) {
		s.Log(logger.Warn, "%d decode errors, last was: %v", count, last)
	}}
	decodeErrors.Start()
	defer decodeErrors.Stop()

	onDecodeError := func(err error) { s.decodeErrors.Add(1); decodeErrors.Add(err) }
	ss := &session{setReady: s.Parent.SetReady, onError: onDecodeError, state: &s.video}
	defer s.video.waiting.Store(false)
	defer s.peer.Store(nil)
	defer func() {
		if ss.stream != nil && ctx.Err() == nil && !u.Active {
			s.Parent.SetNotReady()
		}
	}()

	reorder := udp.Reorderer[rtp.Packet]{IsStart: gb28181.IsPackStart}
	if s.Receiver != nil {
		reorder.MaxDelay = s.Receiver.ReorderDelay
	}
	deadlines := udpDeadlines{apply: setDeadline}
	if !u.TCP {
		setDeadline = deadlines.setIdle
		if s.Receiver != nil {
			s.Receiver.setRefresh(setDeadline)
			defer s.Receiver.setRefresh(nil)
		}
	}

	ssrc := u.SSRC
	var decoder gb28181.Decoder

	timing := &rtpTiming{baseLoss: s.lost.Load()}
	timing.jitter.Store(-1)
	s.timing.Store(timing)
	defer s.timing.Store(nil)
	defer s.video.gopTicks.Store(0)
	defer s.video.hasOffset.Store(false)
	var sequence tcp.Sequence[uint32]
	var sender *peer
	deliver := func(pkts []*rtp.Packet) error {
		for _, p := range pkts {
			if u.Passthrough {
				// UDP already owns a copy for reordering. TCP can reuse its
				// read buffer before asynchronous readers consume this unit.
				if u.TCP {
					p = p.Clone()
				}
				if err := ss.writeRTP(p); err != nil {
					return err
				}
				if err := setDeadline(time.Now().Add(time.Duration(s.ReadTimeout))); err != nil {
					return err
				}
				continue
			}
			before := decoder.TimestampRepairs()
			packs, decodeErr := decoder.Decode(p)
			if repaired := decoder.TimestampRepairs() - before; repaired != 0 {
				s.repairs.Add(repaired)
			}
			if decodeErr != nil {
				onDecodeError(decodeErr)
			}
			for _, pack := range packs {
				if err := ss.write(pack); err != nil {
					s.decodeErrors.Add(1)
					return err
				}
				if err := setDeadline(time.Now().Add(time.Duration(s.ReadTimeout))); err != nil {
					return err
				}
			}
			if decodeErr != nil && decoder.Discontinuity() {
				ss.discardVideo()
			}
		}
		return nil
	}
	ready := make([]*rtp.Packet, 0, 1)
	push := func(seq uint16, pkt *rtp.Packet) error {
		prevDeadline := reorder.Deadline
		var counts udp.ReorderCounts
		ready, counts = reorder.Push(ready[:0], seq, pkt)
		if counts.Missing != 0 {
			s.lost.Add(counts.Missing)
		}
		if counts.Late != 0 {
			s.late.Add(counts.Late)
		}
		if counts.Reordered != 0 {
			s.reordered.Add(counts.Reordered)
		}
		if prevDeadline != reorder.Deadline {
			if err := deadlines.setGap(reorder.Deadline); err != nil {
				return err
			}
		}
		err := deliver(ready)
		clear(ready)
		return err
	}
	var pkt rtp.Packet
	for {
		buf, addr, err := read()
		if errors.Is(err, os.ErrDeadlineExceeded) && !reorder.Deadline.IsZero() && !time.Now().Before(reorder.Deadline) {
			if err = push(0, nil); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if len(buf) == 0 {
			continue
		}
		if socket != nil && s.Receiver != nil && s.Receiver.RTCPMux && len(buf) >= 2 && buf[1] == 200 {
			if sender != nil && sender.udp == addr.(*net.UDPAddr).AddrPort() &&
				timing.reply(socket, addr, buf, sender.ssrc, s.lost.Load()) {
				s.reports.Add(1)
			}
			continue
		}
		pkt = rtp.Packet{}
		if err = pkt.Unmarshal(buf); err != nil {
			s.invalid.Add(1)
			decodeErrors.Add(err)
			continue
		}
		if pkt.Version != 2 || pkt.PayloadType != u.PayloadType || len(pkt.Payload) == 0 ||
			(sender == nil && s.Receiver != nil && !s.Receiver.acceptFirst(pkt.SSRC)) ||
			((sender != nil || s.Receiver == nil) && ssrc != nil && pkt.SSRC != *ssrc) {
			continue
		}
		// Bind only after validating RTP. On shared ports, several datagrams
		// may already be queued before dispatch can see the first sender.
		if !u.TCP && sender != nil && sender.udp != addr.(*net.UDPAddr).AddrPort() {
			if l := s.shared.Load(); l != nil {
				l.mu.Lock()
				l.stats.FilteredPackets++
				l.mu.Unlock()
			}
			continue
		}
		if r := s.Receiver; r != nil {
			r.lastActivity.Store(int64(time.Since(r.start)))
		}
		timing.observe(pkt.SequenceNumber, pkt.Timestamp, time.Now())
		s.packets.Add(1)
		s.bytes.Add(uint64(len(buf)))
		if sender == nil {
			sender = &peer{addr: addr.String(), ssrc: pkt.SSRC}
			if !u.TCP {
				sender.udp = addr.(*net.UDPAddr).AddrPort()
			}
			s.peer.Store(sender)
			ssrc = new(pkt.SSRC)
			if err = setDeadline(time.Now().Add(time.Duration(s.ReadTimeout))); err != nil {
				return err
			}
		}

		switch {
		case u.TCP:
			lost, duplicate := sequence.Observe(pkt.SequenceNumber, pkt.Timestamp)
			if lost != 0 {
				s.lost.Add(uint64(lost))
			}
			if duplicate && !u.Passthrough {
				s.late.Add(1)
				continue
			}
			err = deliver([]*rtp.Packet{&pkt})
		case !u.Passthrough && reorder.CanBorrow(pkt.SequenceNumber):
			// The PS decoder consumes this packet before the next read.
			err = push(pkt.SequenceNumber, &pkt)
		default:
			// Queued packets and asynchronous RTP readers need their own copy.
			err = push(pkt.SequenceNumber, pkt.Clone())
		}
		if err != nil {
			return err
		}
	}
}
