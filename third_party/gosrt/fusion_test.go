package srt

import (
	"bytes"
	"context"
	"io"
	"net"
	"testing"
	"time"

	"github.com/datarhei/gosrt/packet"
	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

func TestFusionWriteOwnership(t *testing.T) {
	c := &srtConn{ctx: context.Background(), start: time.Now(), writePayloadSize: 4, writeQueue: make(chan packet.Packet, 3)}
	input := []byte("abcdefghi")
	if n, err := c.Write(input); err != nil || n != len(input) {
		t.Fatalf("write %d %v", n, err)
	}
	clear(input)
	if n, err := c.Write([]byte("rejected")); n != 0 || err != io.EOF {
		t.Fatalf("queue full %d %v", n, err)
	}
	if len(c.writeQueue) != 3 {
		t.Fatal("wrong packet count")
	}
	for _, want := range []string{"abcd", "efgh", "i"} {
		p := <-c.writeQueue
		if !bytes.Equal(p.Data(), []byte(want)) {
			t.Fatalf("got %q, want %q", p.Data(), want)
		}
		p.Decommission()
	}
	if n, err := c.Write([]byte("next")); n != 4 || err != nil {
		t.Fatalf("after full %d %v", n, err)
	}
	p := <-c.writeQueue
	defer p.Decommission()
	if string(p.Data()) != "next" || len(c.writeQueue) != 0 {
		t.Fatal("stale data after a failed write")
	}
}

func TestFusionBoundUDP(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "::1"} {
		t.Run(host, func(t *testing.T) {
			addr := &net.UDPAddr{IP: net.ParseIP(host)}
			s, err := net.ListenUDP("udp", addr)
			if err != nil {
				if host == "::1" {
					t.Skip(err)
				}
				t.Fatal(err)
			}
			defer s.Close()
			pc := newPacketConn(s)
			if pc.pc4 != nil || pc.pc6 != nil {
				t.Fatal("unnecessary control messages")
			}
			peer, err := net.ListenUDP("udp", addr)
			if err != nil {
				t.Fatal(err)
			}
			defer peer.Close()
			if err = peer.SetDeadline(time.Now().Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			if err = s.SetDeadline(time.Now().Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			if _, err = peer.WriteTo([]byte("ok"), pc.LocalAddr()); err != nil {
				t.Fatal(err)
			}
			b := make([]byte, 8)
			n, remote, _, err := pc.readFromTo(b)
			if err != nil {
				t.Fatal(err)
			}
			if err = pc.writeToFrom(b[:n], remote, s.LocalAddr()); err != nil {
				t.Fatal(err)
			}
			n, src, err := peer.ReadFrom(b)
			if err != nil || src.String() != s.LocalAddr().String() || string(b[:n]) != "ok" {
				t.Fatalf("echo %d from %v: %v", n, src, err)
			}
		})
	}
}

func TestFusionSourceControl(t *testing.T) {
	c := &packetConn{pc4: &ipv4.PacketConn{}, pc6: &ipv6.PacketConn{}}
	for _, host := range []string{"127.0.0.1", "127.0.0.2", "::1", "::ffff:127.0.0.1"} {
		ip := net.ParseIP(host)
		var want []byte
		if v4 := ip.To4(); v4 != nil {
			want = (&ipv4.ControlMessage{Src: v4}).Marshal()
		} else {
			want = (&ipv6.ControlMessage{Src: ip}).Marshal()
		}
		got := c.sourceControl(ip)
		clear(ip)
		if !bytes.Equal(got, want) {
			t.Fatalf("stale control message for %s", host)
		}
		again := c.sourceControl(net.ParseIP(host))
		if len(got) > 0 && (len(again) != len(got) || &got[0] != &again[0]) {
			t.Fatal("did not reuse control message")
		}
	}
	if c.sourceControl(net.IPv6unspecified) != nil {
		t.Fatal("reused source on wildcard")
	}
}
