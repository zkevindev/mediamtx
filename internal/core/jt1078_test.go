package core

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/defs"
	"github.com/bluenviron/mediamtx/internal/protocols/jt1078"
)

func TestJT1078TCPContinuity(t *testing.T) {
	p, ok := newInstance(t, gbTestConf+"paths: {}\n")
	require.True(t, ok)
	defer p.Close()
	pm := p.pathManager
	req := defs.APIJT1078Open{Stream: "jt/test", SIM: "123456789012345", Channel: 2, Transport: "tcp"}
	opened, err := pm.JT1078Open(t.Context(), req)
	require.NoError(t, err)
	route, err := jt1078.NewRoute(req.SIM, req.Channel)
	require.NoError(t, err)
	packet := func(seq uint16, ts uint64, frag byte) []byte {
		t.Helper()
		buf, e := route.MarshalAudio(seq, ts, jt1078.PCMA, []byte{1, 2, 3, 4})
		require.NoError(t, e)
		buf[9+len(route.SIM)/2] |= frag
		return buf
	}
	verify := func(online bool, received, duplicates, missing, decodeErrors uint64) {
		t.Helper()
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			sessions, e := pm.JT1078List(t.Context(), req.Stream)
			require.NoError(c, e)
			require.Len(c, sessions, 1)
			require.Equal(c, opened.ID, sessions[0].ID)
			require.Equal(c, online, sessions[0].Online)
			s := sessions[0].Source
			require.Equal(c, received, s.InboundPackets)
			require.Equal(c, duplicates, s.LatePackets)
			require.Equal(c, missing, s.MissingPackets)
			require.Equal(c, decodeErrors, s.DecodeErrors)
			require.Zero(c, s.ReorderedPackets)
			require.Zero(c, s.QueueDrops)
		}, 2*time.Second, 10*time.Millisecond)
	}
	// A delayed copy of the head must not replace a partially assembled
	// frame. Both connections intentionally reuse sequence numbers and times.
	parts := [][]byte{
		packet(65535, 0, 1), packet(0, 0, 3), packet(65535, 0, 1),
		packet(1, 0, 2), packet(1, 0, 2),
	}
	for round := range uint64(2) {
		conn, dialErr := net.DialTimeout("tcp", opened.Source.LocalAddr, time.Second)
		require.NoError(t, dialErr)
		t.Cleanup(func() { conn.Close() })
		_, err = conn.Write(bytes.Join(parts, nil))
		require.NoError(t, err)
		verify(true, round*8+5, (round+1)*2, round*2, round*2)
		// Two missing sequence numbers cause a single discontinuity.
		_, err = conn.Write(append(packet(4, 60, 0), packet(5, 80, 0)...))
		require.NoError(t, err)
		verify(true, round*8+7, (round+1)*2, (round+1)*2, round*2+1)
		// Reusing a sequence with different high timestamp bits is a
		// discontinuity, even if the low 32 bits and fragment flags match.
		_, err = conn.Write(packet(5, 1<<32+80, 0))
		require.NoError(t, err)
		verify(true, (round+1)*8, (round+1)*2, (round+1)*2, (round+1)*2)
		require.NoError(t, conn.Close())
		verify(false, (round+1)*8, (round+1)*2, (round+1)*2, (round+1)*2)
	}
}

func TestJT1078Sessions(t *testing.T) {
	p, ok := newInstance(t, gbTestConf+"paths:\n  fixed:\n  all_others:\n")
	require.True(t, ok)
	defer p.Close()
	pm := p.pathManager
	ctx := t.Context()
	for _, network := range []string{"tcp", "udp"} {
		t.Run(network, func(t *testing.T) {
			// Use the same port on both routes. A duplicate cannot steal either.
			l, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			port := uint16(l.Addr().(*net.TCPAddr).Port)
			l.Close()
			req := defs.APIJT1078Open{Stream: "jt/one", SIM: "13800000001", Channel: 1, Port: port, Transport: network}
			first, err := pm.JT1078Open(ctx, req)
			require.NoError(t, err)
			req.Stream = "jt/two"
			_, err = pm.JT1078Open(ctx, req)
			require.ErrorIs(t, err, defs.ErrJT1078Conflict)
			req.Channel = 2
			second, err := pm.JT1078Open(ctx, req)
			require.NoError(t, err)
			require.Equal(t, first.Port, second.Port)
			stale := defs.APIJT1078Target{Stream: first.Stream, ID: second.ID}
			require.ErrorIs(t, pm.JT1078Close(ctx, stale), defs.ErrJT1078Conflict)
			send := func(channel uint8) net.Conn {
				t.Helper()
				c, e := net.Dial(network, first.Source.LocalAddr)
				require.NoError(t, e)
				route, e := jt1078.NewRoute(req.SIM, channel)
				require.NoError(t, e)
				data, e := route.MarshalAudio(1, 100, jt1078.PCMA, make([]byte, 320))
				require.NoError(t, e)
				_, e = c.Write(data)
				require.NoError(t, e)
				return c
			}
			bad := send(3)
			bad.Close()
			a, b := send(1), send(2)
			defer a.Close()
			defer b.Close()
			require.Eventually(t, func() bool {
				items, e := pm.JT1078List(ctx, "")
				return e == nil && len(items) == 2 && items[0].Online && items[1].Online &&
					items[0].Source.InboundPackets == 1 && items[1].Source.InboundPackets == 1
			}, 3*time.Second, 10*time.Millisecond)
			// A competing sender and a truncated packet must be visible at the
			// listener without changing either route's accepted packet count.
			extra := send(1)
			extra.Close()
			broken, err := net.Dial(network, first.Source.LocalAddr)
			require.NoError(t, err)
			_, err = broken.Write([]byte{0x30, 0x31, 0x63, 0x64})
			require.NoError(t, err)
			broken.Close()
			expected := defs.APIJT1078Listener{
				Routes: 2, Packets: 4, Bytes: 4 * (26 + 320),
				UnknownRoutes: 1, FilteredPackets: 1, InvalidPackets: 1,
			}
			require.Eventually(t, func() bool {
				items, e := pm.JT1078List(ctx, "")
				return e == nil && len(items) == 2 &&
					items[0].Source.Listener == expected && items[1].Source.Listener == expected &&
					items[0].Source.InboundPackets == 1 && items[1].Source.InboundPackets == 1
			}, 3*time.Second, 10*time.Millisecond)
			target := defs.APIJT1078Target{ID: first.ID, Stream: first.Stream}
			require.ErrorIs(t, pm.JT1078Audio(ctx, stale, jt1078.PCMA, []byte{2}), defs.ErrJT1078Conflict)
			for i, pt := range []byte{jt1078.PCMA, jt1078.PCMU} {
				require.NoError(t, pm.JT1078Audio(ctx, target, pt, []byte{2, 4}))
				require.NoError(t, a.SetReadDeadline(time.Now().Add(time.Second)))
				var raw [28]byte
				if network == "udp" {
					n, e := a.Read(raw[:])
					require.NoError(t, e)
					require.Equal(t, len(raw), n)
				} else {
					_, e := io.ReadFull(a, raw[:])
					require.NoError(t, e)
				}
				packet, e := jt1078.ReadPacket(bytes.NewReader(raw[:]), 6)
				require.NoError(t, e)
				require.Equal(t, pt, packet.PT)
				require.Equal(t, uint16(i), packet.Sequence)
				require.Equal(t, byte(1), packet.Channel)
				require.Equal(t, []byte{2, 4}, packet.Body)
				items, e := pm.JT1078List(ctx, first.Stream)
				require.NoError(t, e)
				require.Equal(t, uint64(28*(i+1)), items[0].Source.OutboundBytes)
			}
			require.NoError(t, pm.JT1078Close(ctx, target))
			items, err := pm.JT1078List(ctx, "")
			require.NoError(t, err)
			require.Len(t, items, 1)
			require.True(t, items[0].Online)
			require.Equal(t, 1, items[0].Source.Listener.Routes)
			require.NoError(t, pm.JT1078Close(ctx, defs.APIJT1078Target{ID: second.ID, Stream: second.Stream}))
		})
	}
	req := defs.APIJT1078Open{Stream: "fixed", SIM: "123", Channel: 1, Timeout: 1}
	_, err := pm.JT1078Open(ctx, req)
	require.ErrorIs(t, err, defs.ErrJT1078Conflict)
	req.Stream = "jt/timeout"
	s, err := pm.JT1078Open(ctx, req)
	require.NoError(t, err)
	require.NotZero(t, s.Port)
	require.NoError(t, pm.JT1078KeepAlive(ctx, defs.APIJT1078Target{ID: s.ID, Stream: s.Stream}))
	require.Eventually(t, func() bool {
		items, e := pm.JT1078List(ctx, "")
		return e == nil && len(items) == 0
	}, 3*time.Second, 25*time.Millisecond)
	l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", s.Port))
	require.NoError(t, err)
	l.Close()
}

func TestJT1078UDPRebind(t *testing.T) {
	p, ok := newInstance(t, gbTestConf+"readTimeout: 1s\npaths: {}\n")
	require.True(t, ok)
	defer p.Close()
	pm := p.pathManager
	req := defs.APIJT1078Open{Stream: "jt/rebind", SIM: "13800000001", Channel: 1, Transport: "udp"}
	first, err := pm.JT1078Open(t.Context(), req)
	require.NoError(t, err)
	target := defs.APIJT1078Target{ID: first.ID, Stream: req.Stream}
	route, err := jt1078.NewRoute(req.SIM, req.Channel)
	require.NoError(t, err)
	packet, err := route.MarshalAudio(8000, 100, jt1078.PCMA, make([]byte, 160))
	require.NoError(t, err)
	var old net.Conn
	for i := range 2 {
		peer, e := net.Dial("udp", first.Source.LocalAddr)
		require.NoError(t, e)
		t.Cleanup(func() { peer.Close() })
		if old != nil {
			_, err = peer.Write(packet)
			require.NoError(t, err)
			require.Eventually(t, func() bool {
				item, getErr := pm.JT1078List(t.Context(), req.Stream)
				return getErr == nil && item[0].Source.Listener.FilteredPackets == 1 &&
					item[0].Source.RemoteAddr == old.LocalAddr().String()
			}, time.Second, 10*time.Millisecond)
			require.Eventually(t, func() bool {
				item, getErr := pm.JT1078List(t.Context(), req.Stream)
				return getErr == nil && !item[0].Online && item[0].Source.RemoteAddr == ""
			}, 3*time.Second, 10*time.Millisecond)
			require.ErrorIs(t, pm.JT1078Audio(t.Context(), target, jt1078.PCMA, []byte{1}), defs.ErrJT1078Conflict)
		}
		_, err = peer.Write(packet)
		require.NoError(t, err)
		require.Eventually(t, func() bool {
			item, getErr := pm.JT1078List(t.Context(), req.Stream)
			return getErr == nil && item[0].Online && item[0].ID == first.ID && item[0].Port == first.Port &&
				item[0].Source.RemoteAddr == peer.LocalAddr().String() && item[0].Source.InboundPackets == uint64(i+1) &&
				item[0].Source.LatePackets == 0 && item[0].Source.DecodeErrors == 0
		}, 2*time.Second, 10*time.Millisecond)
		require.NoError(t, pm.JT1078Audio(t.Context(), target, jt1078.PCMA, []byte{byte(i)}))
		require.NoError(t, peer.SetReadDeadline(time.Now().Add(time.Second)))
		var buf [512]byte
		n, e := peer.Read(buf[:])
		require.NoError(t, e)
		reply, e := jt1078.ReadPacket(bytes.NewReader(buf[:n]), 6)
		require.NoError(t, e)
		require.Equal(t, []byte{byte(i)}, reply.Body)
		old = peer
	}
}

func TestJT1078StaticSource(t *testing.T) {
	p, ok := newInstance(t, gbTestConf+"readTimeout: 1s\npaths:\n  cam:\n"+
		"    source: tcp+jt1078://127.0.0.1:0?sim=13800000001&channel=1\n")
	require.True(t, ok)
	defer p.Close()

	var address string
	require.Eventually(t, func() bool {
		item, err := p.pathManager.APIStaticSourcesGet("cam")
		if err != nil || item.TypeSpecific == nil {
			return false
		}
		address = item.TypeSpecific.(*defs.APIJT1078Source).LocalAddr
		return address != ""
	}, 3*time.Second, 10*time.Millisecond)
	route, err := jt1078.NewRoute("13800000001", 1)
	require.NoError(t, err)
	data, err := route.MarshalAudio(1, 100, jt1078.PCMA, make([]byte, 320))
	require.NoError(t, err)
	for i := range 2 {
		c, dialErr := net.DialTimeout("tcp", address, time.Second)
		require.NoError(t, dialErr)
		_, err = c.Write(data)
		require.NoError(t, err)
		require.Eventually(t, func() bool {
			item, e := p.pathManager.APIPathsGet("cam")
			return e == nil && item.Online && item.Source.JT1078.InboundPackets == uint64(i+1) &&
				item.Source.JT1078.DecodeErrors == 0 && item.InboundBytes > 0
		}, 3*time.Second, 10*time.Millisecond)
		c.Close()
		require.Eventually(t, func() bool {
			item, e := p.pathManager.APIPathsGet("cam")
			return e == nil && !item.Online && item.Source.JT1078.RemoteAddr == ""
		}, 3*time.Second, 10*time.Millisecond)
	}
}

func TestJT1078SessionAPI(t *testing.T) {
	p, ok := newInstance(t, gbTestConf+"api: true\napiAddress: 127.0.0.1:19979\npaths: {}\n")
	require.True(t, ok)
	defer p.Close()
	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	const base = "http://127.0.0.1:19979/v3/jt1078/"
	var opened, current struct {
		Code int
		Data defs.APIJT1078Session
	}
	req := defs.APIJT1078Open{Stream: "jt/cam", SIM: "13800000001", Channel: 2}
	httpRequest(t, client, http.MethodPost, base+"open", req, &opened)
	require.Zero(t, opened.Code)
	require.NotEmpty(t, opened.Data.ID)
	require.Positive(t, opened.Data.Port)
	require.False(t, opened.Data.Online)
	require.Equal(t, "013800000001", opened.Data.Source.SIM)
	httpRequest(t, client, http.MethodGet, base+"get/"+req.Stream, nil, &current)
	require.Equal(t, opened, current)
	target := defs.APIJT1078Target{ID: opened.Data.ID, Stream: req.Stream}
	httpRequest(t, client, http.MethodPost, base+"keepalive", target, nil)
	httpRequest(t, client, http.MethodPost, base+"close", target, nil)
	var list struct{ Data []defs.APIJT1078Session }
	httpRequest(t, client, http.MethodGet, base+"list", nil, &list)
	require.Empty(t, list.Data)
}
