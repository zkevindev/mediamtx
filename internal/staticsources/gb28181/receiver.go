package gb28181

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/bluenviron/mediamtx/internal/defs"
	"github.com/bluenviron/mediamtx/internal/protocols/gb28181"
	"github.com/bluenviron/mediamtx/internal/protocols/udp"
)

// Receiver is only attached to API-created sources. Ready closes after the first
// successful bind/dial or an error. A failed session must never silently rebind.
type Receiver struct {
	RTCPMux      bool
	ReorderDelay time.Duration
	First, Last  int
	Ready        chan struct{}
	Err          error
	once         sync.Once
	source       *Source
	start        time.Time
	lastActivity atomic.Int64
	mu           sync.Mutex
	started      bool
	refresh      func(time.Time) error
}

func (s *Source) signal(err error) {
	if r := s.Receiver; r != nil {
		r.once.Do(func() {
			r.source = s
			r.Err = err
			r.start = time.Now()
			close(r.Ready)
		})
	}
}

func (s *Source) bound(u *gb28181.URL, info *defs.APIStaticSourceTypeSpecificGB28181) {
	info.SSRC = u.SSRC
	info.PayloadType = u.PayloadType
	info.Passthrough = u.Passthrough
	s.info.Store(info)
	s.signal(nil)
}

// Status returns the current socket after a successful open.
func (r *Receiver) Status() *defs.APIStaticSourceTypeSpecificGB28181 {
	return r.source.snapshot()
}

// Expired checks the socket and receiver activity without locking the shared listener.
func (r *Receiver) Expired(timeout time.Duration) bool {
	return r.source.info.Load() == nil ||
		(timeout > 0 && time.Since(r.start)-time.Duration(r.lastActivity.Load()) >= timeout)
}

func (r *Receiver) setRefresh(fn func(time.Time) error) {
	r.mu.Lock()
	r.refresh = fn
	r.mu.Unlock()
}

// KeepAlive extends existing deadlines without creating a peer or counting RTP.
func (r *Receiver) KeepAlive() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.source.info.Load() == nil {
		return errors.New("receiver closed")
	}
	if r.refresh != nil && r.source.peer.Load() != nil {
		if err := r.refresh(time.Now().Add(time.Duration(r.source.ReadTimeout))); err != nil {
			return err
		}
	}
	r.lastActivity.Store(int64(time.Since(r.start)))
	return nil
}

// Bind the actual socket, without a probe-and-close race. Spread concurrent
// requests across the range and only retry ports that are already occupied.
func bind[T any](ctx context.Context, r *Receiver, address string, listen func(string) (T, error)) (T, error) {
	host, port, _ := net.SplitHostPort(address)
	if r == nil || r.First == 0 || port != "0" {
		return listen(address)
	}
	var zero T
	count := r.Last - r.First + 1
	offset := rand.IntN(count)
	for i := range count {
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		n := r.First + (offset+i)%count
		result, err := listen(net.JoinHostPort(host, strconv.Itoa(n)))
		if !errors.Is(err, syscall.EADDRINUSE) {
			return result, err
		}
	}
	return zero, fmt.Errorf("GB28181 port range %d-%d exhausted", r.First, r.Last)
}

func (s *Source) listenUDP(ctx context.Context, address string, source net.IP) (*udp.Listener, error) {
	return bind(ctx, s.Receiver, address, func(addr string) (*udp.Listener, error) {
		l := s.udpListener(addr)
		if source != nil {
			l.Source = source.String()
		}
		if err := l.Initialize(); err != nil {
			return nil, err
		}
		return l, nil
	})
}

// acceptFirst serializes initial peer selection with SDP-time route correction.
// Subsequent packets use the session-local SSRC without locking.
func (r *Receiver) acceptFirst(ssrc uint32) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	info := r.source.info.Load()
	if info == nil || *info.SSRC != ssrc {
		return false
	}
	r.started = true
	return true
}

// UpdateSSRC moves a pending receiver without closing its listening socket.
func (r *Receiver) UpdateSSRC(value uint32) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.source
	old := s.info.Load()
	if old == nil {
		return errors.New("receiver closed")
	}
	if *old.SSRC == value {
		return nil
	}
	if r.started {
		return errors.New("receiver already accepted RTP")
	}
	next := *old
	next.SSRC = new(value)
	if old.Multiplex {
		l := s.shared.Load()
		if l == nil {
			return errors.New("listener closed")
		}
		l.mu.Lock()
		defer l.mu.Unlock()
		route := l.routes[*old.SSRC]
		if route == nil || route.source != s {
			return errors.New("route closed")
		}
		if l.routes[value] != nil {
			return errors.New("SSRC already in use")
		}
		delete(l.routes, route.key)
		route.key = value
		route.owner = nil
		l.routes[value] = route
	}
	if !s.info.CompareAndSwap(old, &next) {
		return errors.New("receiver closed")
	}
	return nil
}
