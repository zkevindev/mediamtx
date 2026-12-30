package jt1078

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/protocols/jt1078"
	"github.com/bluenviron/mediamtx/internal/protocols/udp"
)

func TestQueueRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := &listener{routes: make(map[jt1078.Route]*Receiver)}
		makeRoute := func(ch byte) *Receiver {
			route := jt1078.Route{SIM: "000000000001", Channel: ch}
			r := &Receiver{route: route, l: l, packets: make(chan *jt1078.Packet, 3)}
			l.routes[route] = r
			return r
		}
		busy, healthy := makeRoute(1), makeRoute(2)
		send := func(r *Receiver, n uint16) {
			t.Helper()
			_, ok := l.dispatch(&jt1078.Packet{Route: r.route, Sequence: n}, "127.0.0.1:1234", nil, nil)
			require.True(t, ok)
		}
		for n := range uint16(5) {
			send(busy, n)
			send(healthy, n)
			require.Equal(t, n, (<-healthy.packets).Sequence)
		}
		require.Equal(t, uint64(3), busy.Status().QueueDrops)
		require.Equal(t, uint64(3), healthy.Status().Listener.QueueDrops)
		require.Zero(t, healthy.Status().QueueDrops)

		var s packetStream
		s.reset()
		defer s.stop()
		for n := range uint16(2) {
			ordered, counts := s.push(nil, <-busy.packets, true)
			require.Zero(t, counts)
			require.Len(t, ordered, 1)
			require.Equal(t, n, ordered[0].Sequence)
		}
		send(busy, 5)
		ready, counts := s.push(nil, <-busy.packets, true)
		require.Empty(t, ready)
		require.Zero(t, counts)
		<-s.gap
		ready, counts = s.push(nil, nil, true)
		require.Equal(t, udp.ReorderCounts{Missing: 3}, counts)
		require.Len(t, ready, 1)
		require.Equal(t, uint16(5), ready[0].Sequence)
		send(busy, 6)
		ready, counts = s.push(nil, <-busy.packets, true)
		require.Zero(t, counts)
		require.Len(t, ready, 1)
		require.Equal(t, uint16(6), ready[0].Sequence)
	})
}

func TestSeparateGapTimers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var video, audio packetStream
		for _, s := range []*packetStream{&video, &audio} {
			s.reset()
			defer s.stop()
			s.push(nil, &jt1078.Packet{Sequence: 1}, true)
			s.push(nil, &jt1078.Packet{Sequence: 3}, true)
			time.Sleep(10 * time.Millisecond)
		}
		<-video.gap
		_, counts := video.push(nil, nil, true)
		require.Equal(t, udp.ReorderCounts{Missing: 1}, counts)
		ready, counts := audio.push(nil, &jt1078.Packet{Sequence: 2}, true)
		require.Len(t, ready, 2)
		require.Equal(t, udp.ReorderCounts{Reordered: 1}, counts)
		video.push(nil, &jt1078.Packet{Sequence: 5}, true)
		video.reset()
		time.Sleep(time.Second)
		select {
		case <-video.gap:
			t.Fatal("timer fired after reset")
		default:
		}
	})
}
