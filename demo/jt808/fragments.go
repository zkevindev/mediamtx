package main

import (
	"bytes"
	"sync"
	"time"
)

// Terminals either reuse one serial or increment it for every fragment.
// Keep both possibilities until a second distinct fragment disambiguates them.
type assembly struct {
	anchor              message
	fixed, incrementing bool
	parts               [][]byte
	count               int
}

func (a *assembly) add(m message) (message, bool) {
	if m.total == 0 {
		return m, true
	}
	same := a.anchor.id == m.id && a.anchor.sim == m.sim && a.anchor.total == m.total
	fixed := same && a.fixed && m.serial == a.anchor.serial
	incrementing := same && a.incrementing && m.serial-m.index == a.anchor.serial-a.anchor.index
	if !fixed && !incrementing {
		if a.count != 0 && m.index != 1 {
			return message{}, false
		}
		*a = assembly{anchor: m, parts: make([][]byte, m.total)}
		fixed, incrementing = true, true
	}
	if old := a.parts[m.index-1]; old != nil {
		if !bytes.Equal(old, m.body) {
			*a = assembly{}
		}
		return message{}, false
	}
	a.fixed, a.incrementing = fixed, incrementing
	if m.index == 1 {
		a.anchor = m
	}
	a.parts[m.index-1] = m.body
	a.count++
	if a.count < len(a.parts) {
		return message{}, false
	}
	out := a.anchor
	out.body = bytes.Join(a.parts, nil)
	out.index, out.total = 0, 0
	*a = assembly{}
	return out, true
}

func (a *assembly) request(retry int) []byte {
	serial := a.anchor.serial
	if a.incrementing && (!a.fixed || retry == 0) {
		serial -= a.anchor.index - 1
	}
	b := be.AppendUint16(nil, serial)
	n := len(a.parts) - a.count
	if len(a.anchor.sim) == 20 {
		b = be.AppendUint16(b, uint16(n))
	} else {
		b = append(b, byte(n))
	}
	for i, data := range a.parts {
		if data == nil {
			b = be.AppendUint16(b, uint16(i+1))
		}
	}
	return b
}

// One bounded transfer per message type and connection. An independent
// deadline also catches a missing final fragment while readMessage blocks.
type transfer struct {
	mu sync.Mutex
	assembly
	timer *time.Timer
}

func (x *transfer) stop() {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.cancel()
}

func (x *transfer) cancel() {
	if x.timer != nil {
		x.timer.Stop()
		x.timer = nil
	}
	x.assembly = assembly{}
}

func (x *transfer) receive(t *terminal, m message) (message, bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	previous := x.count
	out, ok := x.add(m)
	if x.count == 0 {
		x.cancel()
	} else if x.timer == nil || x.count != previous {
		if x.timer != nil {
			x.timer.Stop()
		}
		retries := 0
		var timer *time.Timer
		timer = time.AfterFunc(500*time.Millisecond, func() {
			x.mu.Lock()
			defer x.mu.Unlock()
			if x.timer != timer {
				return
			}
			if retries == 2 || t.send(0x8003, x.request(retries), nil) != nil {
				x.cancel()
				return
			}
			retries++
			timer.Reset(time.Second)
		})
		x.timer = timer
	}
	return out, ok
}
