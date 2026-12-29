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
	First, Last     int
	Ready           chan struct{}
	Err             error
	once            sync.Once
	source          *Source
	start           time.Time
	lastActivity    atomic.Int64
	waitingKeyFrame atomic.Bool
	mu              sync.Mutex
	refresh         func(time.Time) error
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

// WaitingKeyFrame reports whether the current video tracks still need a random access point.
func (r *Receiver) WaitingKeyFrame() bool {
	return r.waitingKeyFrame.Load()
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
