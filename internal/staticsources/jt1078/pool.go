// Package jt1078 receives JT/T 1078 streams from vehicle terminals.
package jt1078

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bluenviron/mediamtx/internal/defs"
	"github.com/bluenviron/mediamtx/internal/protocols/jt1078"
	"github.com/bluenviron/mediamtx/internal/restrictnetwork"
)

// Pool shares fixed ports between routes within a single path manager.
type Pool struct {
	mu        sync.Mutex
	listeners map[string]*listener
}

type listener struct {
	ctx        context.Context
	cancel     context.CancelFunc
	wg         sync.WaitGroup
	socket     io.Closer
	udpWriteMu sync.Mutex // serializes write deadlines across routes sharing a socket
	addr       netip.AddrPort
	simBytes   int
	timeout    time.Duration
	mu         sync.Mutex
	routes     map[jt1078.Route]*Receiver
	done       chan struct{}
	err        error

	packets         atomic.Uint64
	inboundBytes    atomic.Uint64
	unknownRoutes   atomic.Uint64
	filteredPackets atomic.Uint64
	invalidPackets  atomic.Uint64
	queueDrops      atomic.Uint64
}

// Receiver owns one route. TCP carries one stream per connection, and UDP
// locks onto one sender until the route times out.
type Receiver struct {
	pool     *Pool
	key      string
	l        *listener
	packets  chan *jt1078.Packet
	route    jt1078.Route
	mu       sync.Mutex
	info     defs.APIJT1078Source
	conn     net.Conn
	activity time.Time
	closed   bool
	renew    chan struct{}
	writeMu  sync.Mutex
	seq      uint16
	online   atomic.Bool
}

// Subscribe binds the actual socket before returning its address to the controller.
func (p *Pool) Subscribe(u *jt1078.URL, timeout time.Duration, udpBuffer uint) (*Receiver, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.listeners == nil {
		p.listeners = make(map[string]*listener)
	}
	key := u.Network + ":" + u.Address.String()
	l := p.listeners[key]
	if l == nil {
		l = &listener{
			simBytes: len(u.SIM) / 2, timeout: timeout,
			routes: make(map[jt1078.Route]*Receiver), done: make(chan struct{}),
		}
		var run func() error
		network, addr := restrictnetwork.Restrict(u.Network, u.Address.String())
		if u.Network == "tcp" {
			ln, err := net.Listen(network, addr)
			if err != nil {
				return nil, err
			}
			l.socket, l.addr = ln, ln.Addr().(*net.TCPAddr).AddrPort()
			run = func() error { return l.serveTCP(ln) }
		} else {
			pc, err := net.ListenPacket(network, addr)
			if err != nil {
				return nil, err
			}
			if udpBuffer != 0 {
				if err = pc.(*net.UDPConn).SetReadBuffer(int(udpBuffer)); err != nil {
					pc.Close()
					return nil, err
				}
			}
			l.socket, l.addr = pc, pc.LocalAddr().(*net.UDPAddr).AddrPort()
			run = func() error { return l.serveUDP(pc) }
		}
		l.ctx, l.cancel = context.WithCancel(context.Background())
		if u.Address.Port() != 0 {
			p.listeners[key] = l
		}
		l.wg.Go(func() {
			l.err = run()
			close(l.done)
		})
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.simBytes != len(u.SIM)/2 || l.routes[u.Route] != nil {
		return nil, fmt.Errorf("duplicate JT1078 route or incompatible SIM width on %s", l.addr)
	}
	r := &Receiver{
		pool: p, key: key, l: l, route: u.Route, activity: time.Now(),
		packets: make(chan *jt1078.Packet, 513), renew: make(chan struct{}, 1),
		info: defs.APIJT1078Source{
			LocalAddr: l.addr.String(), Transport: u.Network, SIM: u.SIM, Channel: u.Channel, SequenceMode: u.SequenceMode,
		},
	}
	l.routes[u.Route] = r
	return r, nil
}

// Close detaches only this receiver, releasing the last listener synchronously.
func (r *Receiver) Close() {
	r.pool.mu.Lock()
	defer r.pool.mu.Unlock()
	l := r.l
	l.mu.Lock()
	if l.routes[r.route] != r {
		l.mu.Unlock()
		return
	}
	delete(l.routes, r.route)
	last := len(l.routes) == 0
	l.mu.Unlock()
	r.mu.Lock()
	r.closed = true
	r.online.Store(false)
	if r.conn != nil {
		r.conn.Close()
	}
	r.mu.Unlock()
	if last {
		delete(r.pool.listeners, r.key)
		l.cancel()
		l.socket.Close()
		l.wg.Wait()
	}
}

// Port is the bound port, including when the requested port was zero.
func (r *Receiver) Port() uint16 { return r.l.addr.Port() }

// Status snapshots one receiver.
func (r *Receiver) Status() *defs.APIJT1078Source {
	r.mu.Lock()
	item := r.info
	r.mu.Unlock()
	l := r.l
	l.mu.Lock()
	item.Listener.Routes = len(l.routes)
	l.mu.Unlock()
	item.Listener.Packets = l.packets.Load()
	item.Listener.Bytes = l.inboundBytes.Load()
	item.Listener.UnknownRoutes = l.unknownRoutes.Load()
	item.Listener.FilteredPackets = l.filteredPackets.Load()
	item.Listener.InvalidPackets = l.invalidPackets.Load()
	item.Listener.QueueDrops = l.queueDrops.Load()
	return &item
}

// Online reports whether this route has published tracks.
func (r *Receiver) Online() bool { return r.online.Load() }

// Expired reports a dead listener or an idle receiver.
func (r *Receiver) Expired(timeout time.Duration) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closed || (timeout > 0 && time.Since(r.activity) >= timeout)
}

// KeepAlive preserves a paused media connection without counting incoming data.
func (r *Receiver) KeepAlive() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return errors.New("receiver closed")
	}
	r.activity = time.Now()
	if r.conn != nil {
		return r.conn.SetReadDeadline(r.activity.Add(r.l.timeout))
	}
	if r.info.RemoteAddr != "" {
		select {
		case r.renew <- struct{}{}:
		default:
		}
	}
	return nil
}

// SendAudio sends a G.711 block only to the peer pinned by the receive path.
func (r *Receiver) SendAudio(pt byte, data []byte, timeout time.Duration) error {
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	buf, err := r.route.MarshalAudio(r.seq, uint64(time.Now().UnixMilli()), pt, data)
	if err != nil {
		return err
	}
	r.mu.Lock()
	conn := r.conn
	if r.closed || r.info.RemoteAddr == "" {
		r.mu.Unlock()
		return errors.New("no JT1078 media peer")
	}
	if conn != nil {
		r.mu.Unlock()
		if err = conn.SetWriteDeadline(time.Now().Add(timeout)); err != nil {
			return err
		}
		if _, err = conn.Write(buf); err != nil {
			conn.Close()
			return err
		}
	} else {
		peer, parseErr := netip.ParseAddrPort(r.info.RemoteAddr)
		r.mu.Unlock()
		if parseErr != nil {
			return parseErr
		}
		if err = r.writeUDP(peer, buf, timeout); err != nil {
			return err
		}
	}
	r.seq++
	r.mu.Lock()
	r.info.OutboundPackets++
	r.info.OutboundBytes += uint64(len(buf))
	r.mu.Unlock()
	return nil
}

func (r *Receiver) writeUDP(peer netip.AddrPort, buf []byte, timeout time.Duration) error {
	r.l.udpWriteMu.Lock()
	defer r.l.udpWriteMu.Unlock()
	pc := r.l.socket.(*net.UDPConn)
	if err := pc.SetWriteDeadline(time.Now().Add(timeout)); err != nil {
		return err
	}
	r.mu.Lock()
	valid := !r.closed && r.info.RemoteAddr == peer.String() && time.Since(r.activity) < r.l.timeout
	r.mu.Unlock()
	if !valid {
		return errors.New("JT1078 UDP peer expired")
	}
	_, err := pc.WriteToUDPAddrPort(buf, peer)
	return err
}

// Dispatch also accounts for packets that never reach a receiver. A TCP
// connection stays on its first route. UDP does a lookup for every packet.
func (l *listener) dispatch(p *jt1078.Packet, addr string, conn net.Conn, r *Receiver) (*Receiver, bool) {
	size := p.WireSize()
	l.packets.Add(1)
	l.inboundBytes.Add(uint64(size))
	if p.Type == jt1078.Transparent {
		l.filteredPackets.Add(1)
		// Never let transparent data select a route or keep a peer alive.
		// Only the current sender can fill a number in an "all" stream.
		if conn == nil {
			l.mu.Lock()
			r = l.routes[p.Route]
			l.mu.Unlock()
		}
		if r != nil && r.route == p.Route {
			r.push(p, addr, conn, size)
		}
		return r, true
	}
	if r == nil {
		l.mu.Lock()
		r = l.routes[p.Route]
		l.mu.Unlock()
		if r == nil {
			l.unknownRoutes.Add(1)
			return nil, false
		}
	}
	if r.route != p.Route || !r.push(p, addr, conn, size) {
		l.filteredPackets.Add(1)
		return r, false
	}
	return r, true
}

func (r *Receiver) push(p *jt1078.Packet, addr string, conn net.Conn, size int) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || (conn != nil && r.conn == nil && len(r.packets) >= cap(r.packets)-1) ||
		(r.info.RemoteAddr != "" && (r.info.RemoteAddr != addr || r.conn != conn)) {
		return false
	}
	if p.Type == jt1078.Transparent {
		if r.info.SequenceMode != jt1078.SequenceAll || r.info.RemoteAddr == "" || time.Since(r.activity) >= r.l.timeout {
			return false
		}
		p.Body = nil
	} else {
		r.info.RemoteAddr, r.conn, r.activity = addr, conn, time.Now()
		r.info.InboundPackets++
		r.info.InboundBytes += uint64(size)
	}
	// Reserve the last slot for the TCP disconnect boundary.
	if len(r.packets) < cap(r.packets)-1 {
		r.packets <- p
	} else {
		r.info.QueueDrops++
		r.l.queueDrops.Add(1)
	}
	return true
}

func (l *listener) serveUDP(pc net.PacketConn) error {
	buf := make([]byte, 65535)
	for {
		n, addr, err := pc.ReadFrom(buf)
		if err != nil {
			return err
		}
		rd := bytes.NewReader(buf[:n])
		p, err := jt1078.ReadPacket(rd, l.simBytes)
		if err != nil || rd.Len() != 0 {
			l.invalidPackets.Add(1)
			continue
		}
		l.dispatch(p, addr.String(), nil, nil)
	}
}

func (l *listener) serveTCP(ln net.Listener) error {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return err
		}
		l.wg.Go(func() { l.readTCP(conn) })
	}
}

func (l *listener) readTCP(conn net.Conn) {
	defer conn.Close()
	stop := context.AfterFunc(l.ctx, func() { conn.Close() })
	defer stop()
	addr := conn.RemoteAddr().String()
	var r *Receiver
	defer func() {
		if r == nil {
			return
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.conn == conn {
			r.conn, r.info.RemoteAddr = nil, ""
			r.packets <- nil
		}
	}()
	conn.SetReadDeadline(time.Now().Add(l.timeout))
	for {
		p, err := jt1078.ReadPacket(conn, l.simBytes)
		if err != nil {
			var netErr net.Error
			if !errors.Is(err, io.EOF) && !errors.As(err, &netErr) {
				l.invalidPackets.Add(1)
			}
			return
		}
		var ok bool
		r, ok = l.dispatch(p, addr, conn, r)
		if !ok {
			return
		}
		if p.Type != jt1078.Transparent {
			conn.SetReadDeadline(time.Now().Add(l.timeout))
		}
	}
}
