// Package counterdumper contains a counter that that periodically invokes a callback if the counter is not zero.
package counterdumper

import (
	"sync"
	"time"
)

const (
	callbackPeriod = 1 * time.Second
)

// Dumper is a counter that periodically invokes a callback if the counter is not zero.
type Dumper struct {
	OnReport func(v uint64)

	mutex      sync.Mutex
	counter    uint64
	absCounter uint64

	started bool
	timer   *time.Timer
	reports sync.WaitGroup
}

// Start enables reporting. Idle counters do not need a ticker or goroutine.
func (c *Dumper) Start() {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	c.started = true
	c.arm()
}

// Stop cancels pending reports and waits for a running callback.
func (c *Dumper) Stop() {
	c.mutex.Lock()
	c.started = false
	if c.timer != nil && c.timer.Stop() {
		c.reports.Done()
		c.timer = nil
	}
	c.mutex.Unlock()
	c.reports.Wait()
}

// Increase increases the counter value by 1.
func (c *Dumper) Increase() {
	c.Add(1)
}

// Add adds value to the counter.
func (c *Dumper) Add(v uint64) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	c.counter += v
	c.absCounter += v
	c.arm()
}

// Get returns the counter value.
func (c *Dumper) Get() uint64 {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	return c.absCounter
}

// Caller holds mutex. Leave the timer set until the callback returns so
// reports never overlap, even when OnReport itself records another event.
func (c *Dumper) arm() {
	if !c.started || c.timer != nil || c.counter == 0 {
		return
	}
	c.reports.Add(1)
	c.timer = time.AfterFunc(callbackPeriod, c.report)
}

func (c *Dumper) report() {
	defer c.reports.Done()
	c.mutex.Lock()
	v := c.counter
	c.counter = 0
	c.mutex.Unlock()

	c.OnReport(v)

	c.mutex.Lock()
	c.timer = nil
	c.arm()
	c.mutex.Unlock()
}
