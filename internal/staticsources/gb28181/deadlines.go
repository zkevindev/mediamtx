package gb28181

import (
	"sync"
	"time"
)

// A UDP socket or multiplexed route has one read timer. Keepalive can
// extend the idle timeout concurrently, but must never defer a gap flush.
type udpDeadlines struct {
	mu        sync.Mutex
	idle, gap time.Time
	apply     func(time.Time) error
}

func (d *udpDeadlines) setIdle(at time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.idle = at
	return d.update()
}

func (d *udpDeadlines) setGap(at time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.gap = at
	return d.update()
}

func (d *udpDeadlines) update() error {
	if !d.gap.IsZero() && (d.idle.IsZero() || d.gap.Before(d.idle)) {
		return d.apply(d.gap)
	}
	return d.apply(d.idle)
}
