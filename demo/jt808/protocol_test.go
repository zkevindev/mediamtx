package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"net"
	"reflect"
	"testing"
	"time"
)

func TestWire(t *testing.T) {
	for _, sim := range []string{"013800000001", "00000000013800000001"} {
		m := message{id: 0x1205, sim: sim, serial: 0x7d7e, total: 3, index: 1, body: []byte{1, 0x7e, 0x7d}}
		raw := m.encode()
		bad := bytes.Clone(raw)
		bad[1] ^= 1
		rd := bufio.NewReader(bytes.NewReader(append(bad, raw...)))
		if _, err := readMessage(rd); !errors.Is(err, errFrame) {
			t.Fatal("accepted bad checksum")
		}
		got, err := readMessage(rd)
		if err != nil || !reflect.DeepEqual(got, m) {
			t.Fatalf("framing: %v %v", got, err)
		}
	}
}

func TestRecordingFragments(t *testing.T) {
	var parts assembly
	m := message{id: 0x1205, serial: 65535, total: 2, index: 1, body: []byte{1, 2}}
	if _, ok := parts.add(m); ok {
		t.Fatal("accepted incomplete list")
	}
	m.serial, m.index, m.body = 0, 2, []byte{3}
	full, ok := parts.add(m)
	if !ok || !bytes.Equal(full.body, []byte{1, 2, 3}) {
		t.Fatal("bad reassembly across serial wrap")
	}
	if _, ok = parts.add(m); ok {
		t.Fatal("accepted orphan fragment")
	}
}

func TestLoginAndCommands(t *testing.T) {
	for _, sim := range []string{"013800000001", "00000000013800000001"} {
		server, client := net.Pipe()
		p := &platform{devices: map[string]*terminal{}}
		term := &terminal{p: p, conn: server, done: make(chan struct{})}
		go term.serve()
		client.SetDeadline(time.Now().Add(3 * time.Second))
		rd := bufio.NewReader(client)
		send := func(id uint16, body []byte) {
			t.Helper()
			if _, err := client.Write(message{id: id, serial: 1, sim: sim, body: body}.encode()); err != nil {
				t.Fatal(err)
			}
		}
		read := func(id uint16) message {
			t.Helper()
			m, err := readMessage(rd)
			if err != nil || m.id != id || m.sim != sim {
				t.Fatalf("0x%04x: %v %v", id, m, err)
			}
			return m
		}
		send(0x0102, nil)
		if read(0x8001).body[4] == 0 {
			t.Fatal("accepted empty auth")
		}
		length := 37
		if len(sim) == 20 {
			length = 76
		}
		send(0x0100, make([]byte, length))
		code := read(0x8100).body[3:]
		if len(sim) == 20 {
			code = append(append([]byte{byte(len(code))}, code...), make([]byte, 35)...)
		}
		send(0x0102, code)
		if read(0x8001).body[4] != 0 {
			t.Fatal("auth failed")
		}
		result := make(chan error, 1)
		go func() {
			_, err := term.command(context.Background(), 0x9102, []byte{1, 0, 0, 0})
			result <- err
		}()
		req := read(0x9102)
		send(1, append(be.AppendUint16(nil, req.serial-1), 0x91, 2, 1))
		send(1, append(be.AppendUint16(nil, req.serial), 0x91, 2, 0))
		if err := <-result; err != nil {
			t.Fatal(err)
		}
		client.Close()
		select {
		case <-term.done:
		case <-time.After(time.Second):
			t.Fatal("terminal leaked")
		}
	}
}
