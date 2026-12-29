package main

import (
	"bufio"
	"bytes"
	"context"
	"net"
	"testing"
	"testing/synctest"
	"time"
)

type testTerminal struct {
	*testing.T
	t *terminal
	net.Conn
	rd      *bufio.Reader
	sim     string
	stopped chan struct{}
}

func connect(t *testing.T, p *platform, sim string) *testTerminal {
	server, client := net.Pipe()
	term := &terminal{p: p, conn: server, done: make(chan struct{})}
	device := &testTerminal{t, term, client, bufio.NewReader(client), sim, make(chan struct{})}
	client.SetDeadline(time.Now().Add(10 * time.Second))
	go func() {
		defer close(device.stopped)
		term.serve()
	}()
	t.Cleanup(device.disconnect)
	return device
}

func (c *testTerminal) disconnect() {
	c.Close()
	<-c.stopped
}

func (c *testTerminal) send(m message) {
	c.Helper()
	m.sim = c.sim
	if _, err := c.Write(m.encode()); err != nil {
		c.Fatal(err)
	}
}

func (c *testTerminal) read(id uint16) message {
	c.Helper()
	m, err := readMessage(c.rd)
	if err != nil || m.id != id || m.sim != c.sim {
		c.Fatalf("wanted 0x%04x, received 0x%04x: %v", id, m.id, err)
	}
	return m
}

func (c *testTerminal) register() []byte {
	length := 37
	if len(c.sim) == 20 {
		length = 76
	}
	c.send(message{id: 0x0100, body: append(make([]byte, length), "test"...)})
	code := c.read(0x8100).body[3:]
	if len(c.sim) == 20 {
		return append(append([]byte{byte(len(code))}, code...), make([]byte, 35)...)
	}
	return code
}

func (c *testTerminal) auth(code []byte, want byte) {
	c.Helper()
	c.send(message{id: 0x0102, body: code})
	if got := c.read(0x8001).body[4]; got != want {
		c.Fatalf("auth result %d, expected %d", got, want)
	}
}

func TestReconnect(t *testing.T) {
	for _, sim := range []string{"013800000001", "00000000013800000001"} {
		p := &platform{devices: map[string]*terminal{}}
		first := connect(t, p, sim)
		code := first.register()
		first.auth(code, 0)
		other := connect(t, p, sim)
		other.auth(code, 1)
		other.disconnect()
		result := make(chan error, 1)
		go func() {
			_, err := first.t.command(context.Background(), 0x9003, nil)
			result <- err
		}()
		first.read(0x9003)
		first.disconnect()
		if err := <-result; err == nil || err.Error() != "terminal disconnected" {
			t.Fatalf("pending command returned %v", err)
		}
		next := connect(t, p, sim)
		next.auth([]byte("wrong"), 1)
		next.auth(code, 0)
		if next.t.info.Plate != "test" || next.t.info.Version != first.t.info.Version {
			t.Fatal("missing registration metadata")
		}
		next.disconnect()
		replacement := connect(t, p, sim)
		fresh := replacement.register()
		replacement.auth(fresh, 0)
		replacement.disconnect()
		last := connect(t, p, sim)
		last.auth(code, 1)
		last.auth(fresh, 0)
		last.send(message{id: 3})
		last.read(0x8001)
		last.disconnect()
		after := connect(t, p, sim)
		after.auth(fresh, 1)
		after.disconnect()
	}
}

func TestResumeExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &platform{devices: map[string]*terminal{}}
		const sim = "013800000001"
		c := connect(t, p, sim)
		code := c.register()
		c.auth(code, 0)
		c.disconnect()
		time.Sleep(resumeTTL)
		c = connect(t, p, sim)
		c.auth(code, 1)
		c.disconnect()
	})
}

func TestRetransmit(t *testing.T) {
	for _, sim := range []string{"013800000001", "00000000013800000001"} {
		synctest.Test(t, func(t *testing.T) {
			c := connect(t, &platform{devices: map[string]*terminal{}}, sim)
			defer c.disconnect()
			c.auth(c.register(), 0)
			data := append([]byte{0, 1, 1, 0, 28}, make([]byte, 22)...)
			data = append(data, 0x26, 1, 1, 0, 0, 0)
			for _, i := range []uint16{3, 1, 3} {
				c.send(message{id: 0x0704, total: 3, index: i, serial: i - 2, body: data[(i-1)*11 : i*11]})
			}
			c.send(message{id: 2})
			c.read(0x8001)
			want := []byte{255, 255, 1, 0, 2}
			if len(sim) == 20 {
				want = []byte{255, 255, 0, 1, 0, 2}
			}
			if got := c.read(0x8003); !bytes.Equal(got.body, want) {
				t.Fatalf("missing packet request %x", got.body)
			}
			c.send(message{id: 0x0704, total: 3, index: 2, serial: 0, body: data[11:22]})
			if got := c.read(0x8001); !bytes.Equal(got.body, []byte{255, 255, 7, 4, 0}) {
				t.Fatalf("bad batch ack %x", got.body)
			}
			// A new list lacks its tail. Retries must stop after two requests.
			c.send(message{id: 0x1205, total: 2, index: 1, serial: 5, body: []byte{0, 0}})
			for range 2 {
				if got := c.read(0x8003); be.Uint16(got.body) != 5 || be.Uint16(got.body[len(got.body)-2:]) != 2 {
					t.Fatal("wrong retry")
				}
			}
			time.Sleep(2 * time.Second)
			c.send(message{id: 2})
			c.read(0x8001)
		})
	}
}
