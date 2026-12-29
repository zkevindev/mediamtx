package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"golang.org/x/text/encoding/simplifiedchinese"
)

type device struct {
	SIM        string `json:"sim"`
	Version    int    `json:"version"`
	Plate      string `json:"plate"`
	Heartbeats uint64 `json:"heartbeats"`
	Reports    uint64 `json:"reports"`
	Backfilled uint64 `json:"backfilled"`
	location
}

type pending struct {
	id, serial uint16
	reply      chan message
}

type terminal struct {
	p    *platform
	conn net.Conn
	done chan struct{}
	wire string
	auth registration
	info device // guarded by p.mu after login

	writeMu sync.Mutex
	serial  uint16
	wait    *pending
	upload  uploadStatus // guarded by writeMu

	control sync.Mutex // one outstanding terminal command
	mediaMu sync.Mutex // keepalive runs independently of a slow snapshot or query
	media   map[string]*session
}

func (t *terminal) send(id uint16, body []byte, wait *pending) error {
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	t.serial++
	if id == 0x9206 {
		t.upload = uploadStatus{Serial: t.serial, State: "pending"}
	}
	if wait != nil {
		wait.id, wait.serial = id, t.serial
		t.wait = wait
	}
	m := message{id: id, sim: t.wire, serial: t.serial, body: body}
	t.conn.SetWriteDeadline(time.Now().Add(3 * time.Second))
	_, err := t.conn.Write(m.encode())
	if err != nil {
		t.conn.Close()
	}
	return err
}

func (t *terminal) ack(m message, result byte) error {
	body := be.AppendUint16(nil, m.serial)
	body = be.AppendUint16(body, m.id)
	return t.send(0x8001, append(body, result), nil)
}

// Responses must match both the command and its serial. 0x1003 lacks a
// reply serial, so the controller only allows one query at a time.
func (t *terminal) deliver(m message) {
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	q := t.wait
	if q == nil {
		return
	}
	switch m.id {
	case 0x0001:
		if len(m.body) != 5 || be.Uint16(m.body) != q.serial || be.Uint16(m.body[2:]) != q.id {
			return
		}
		if q.id == 0x9206 && m.body[4] != 0 {
			t.upload.State = "rejected"
		}
		if (q.id == 0x9003 || q.id == 0x9205 || q.id == 0x8201 || q.id == 0x8801) && m.body[4] == 0 {
			return
		}
	case 0x0201:
		if q.id != 0x8201 || len(m.body) < 2 || be.Uint16(m.body) != q.serial {
			return
		}
	case 0x0805:
		if q.id != 0x8801 || len(m.body) < 3 || be.Uint16(m.body) != q.serial {
			return
		}
	case 0x0800, 0x0801:
		if q.id != 0x8801 {
			return
		}
	case 0x1003:
		if q.id != 0x9003 || len(m.body) != 10 {
			return
		}
	case 0x1205:
		if q.id != 0x9205 || len(m.body) < 6 || be.Uint16(m.body) != q.serial {
			return
		}
	default:
		return
	}
	if q.id != 0x8801 {
		t.wait = nil
	}
	// A photo spans a reply and up to 256 fragments. A stalled HTTP client
	// must not block receipt of heartbeats or position reports.
	select {
	case q.reply <- m:
	default:
	}
}

func (t *terminal) finish(q *pending) {
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	if t.wait == q {
		t.wait = nil
	}
}

func (t *terminal) command(ctx context.Context, id uint16, body []byte) ([]byte, error) {
	q := &pending{reply: make(chan message, 1)}
	defer t.finish(q)
	if err := t.send(id, body, q); err != nil {
		return nil, err
	}
	select {
	case m := <-q.reply:
		if m.id == 1 && m.body[4] != 0 {
			return nil, fmt.Errorf("terminal rejected 0x%04x (result %d)", id, m.body[4])
		}
		return m.body, nil
	case <-t.done:
		return nil, errors.New("terminal disconnected")
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(5 * time.Second):
		return nil, fmt.Errorf("0x%04x timed out", id)
	}
}

func (t *terminal) register(m message) (string, error) {
	offset := 37
	t.info.Version = 2013
	if len(m.sim) == 20 {
		offset, t.info.Version = 76, 2019
	} else if len(m.body) < 37 {
		offset, t.info.Version = 25, 2011
	}
	if len(m.body) < offset {
		return "", errFrame
	}
	plate, err := simplifiedchinese.GBK.NewDecoder().Bytes(m.body[offset:])
	if err != nil {
		return "", err
	}
	t.info.Plate = strings.TrimRight(string(plate), "\x00")
	code := rand.Text()
	body := append(be.AppendUint16(nil, m.serial), 0)
	return code, t.send(0x8100, append(body, code...), nil)
}

func (t *terminal) serve() {
	online, logout := false, false
	failures := 0
	defer t.conn.Close()
	defer func() {
		close(t.done)
		if online {
			t.offline(logout)
		}
	}()
	rd := bufio.NewReader(t.conn)
	var code string
	var records, locations transfer
	defer records.stop()
	defer locations.stop()
	t.conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	for {
		m, err := readMessage(rd)
		if errors.Is(err, errFrame) {
			continue
		}
		if err != nil {
			return
		}
		if t.wire == "" {
			t.wire = m.sim
			t.info.SIM = strings.TrimLeft(m.sim, "0")
		}
		if m.sim != t.wire {
			return
		}
		if online {
			t.conn.SetReadDeadline(time.Now().Add(90 * time.Second))
		}
		if m.total != 0 {
			if !online {
				continue
			}
			var ok bool
			switch m.id {
			case 0x1205:
				m, ok = records.receive(t, m)
			case 0x0704:
				m, ok = locations.receive(t, m)
			case 0x0801:
				// Photographs allow out-of-order retransmissions.
				ok = true
			}
			if !ok {
				continue
			}
		}
		if !online {
			switch m.id {
			case 0x0100:
				code, err = t.register(m)
				if err != nil {
					return
				}
			case 0x0102:
				if !t.login(m, code) {
					t.ack(m, 1)
					failures++
					if failures >= 3 {
						return
					}
					continue
				}
				code = ""
				online = true
				t.conn.SetReadDeadline(time.Now().Add(90 * time.Second))
				t.ack(m, 0)
			default:
				t.ack(m, 1)
			}
			continue
		}
		switch m.id {
		case 0x0001, 0x0201, 0x0805, 0x0801, 0x1003, 0x1205:
			t.deliver(m)
		case 0x1206:
			t.ack(m, t.uploadComplete(m))
		case 0x0800:
			if len(m.body) != 8 {
				t.ack(m, 2)
				continue
			}
			t.deliver(m)
			t.ack(m, 0)
		case 0x0002:
			t.p.mu.Lock()
			t.info.Heartbeats++
			t.p.mu.Unlock()
			t.ack(m, 0)
		case 0x0003:
			logout = true
			t.ack(m, 0)
			return
		case 0x0004:
			t.send(0x8004, bcdTime(time.Now().UTC()), nil)
		case 0x0200, 0x0704:
			if t.report(m) != nil {
				t.ack(m, 2)
				continue
			}
			t.ack(m, 0)
		default:
			t.ack(m, 3)
		}
	}
}

func (t *terminal) offline(logout bool) {
	// done is already closed, so commands cannot hold this lock waiting for a reply.
	t.p.mu.Lock()
	if t.p.devices[t.info.SIM] == t {
		delete(t.p.devices, t.info.SIM)
		if !logout {
			t.p.remember(t.info.SIM, t.auth)
		}
	}
	t.p.mu.Unlock()
	t.mediaMu.Lock()
	defer t.mediaMu.Unlock()
	for _, s := range t.media {
		t.p.release(s)
	}
}
