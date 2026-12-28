package core

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/defs"
	"github.com/bluenviron/mediamtx/internal/protocolstats"
)

func gbValidKeyPack() []byte {
	// Valid SPS + PPS + IDR (Annex B) + G.711 PCMU audio in a single PS pack.
	sps := []byte{
		0x67, 0x42, 0xc0, 0x1e, 0xd9, 0x00, 0xa0, 0x47,
		0xfe, 0xc8,
	}
	pps := []byte{0x68, 0xce, 0x3c, 0x80}
	idr := []byte{0x65, 0x88, 0x84, 0x00, 0x10}

	var video []byte
	for _, nalu := range [][]byte{sps, pps, idr} {
		video = append(video, 0, 0, 0, 1)
		video = append(video, nalu...)
	}
	audio := []byte{1, 2, 3, 4, 5, 6, 7, 8}

	pack := make([]byte, 0, 47+len(video)+9+len(audio))
	pack = append(pack, 0, 0, 1, 0xba, 0x44, 0, 4, 0, 4, 1, 0, 0, 3, 0xf8)
	pack = append(pack, 0, 0, 1, 0xbc, 0, 18, 0xe0, 0xff, 0, 0, 0, 8,
		0x1b, 0xe0, 0, 0, 0x91, 0xc0, 0, 0, 0, 0, 0, 0)

	vPesLen := uint16(3 + len(video))
	pack = append(pack, 0, 0, 1, 0xe0, byte(vPesLen>>8), byte(vPesLen), 0x80, 0, 0)
	pack = append(pack, video...)

	aPesLen := uint16(3 + len(audio))
	pack = append(pack, 0, 0, 1, 0xc0, byte(aPesLen>>8), byte(aPesLen), 0x80, 0, 0)
	pack = append(pack, audio...)
	return pack
}

func startTestGBFeeder(t *testing.T, addr string, ssrc uint32) context.CancelFunc {
	t.Helper()
	conn, err := net.Dial("udp", addr)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	payload := gbValidKeyPack()
	go func() {
		defer close(done)
		defer conn.Close()
		var seq uint16
		var ts uint32
		ticker := time.NewTicker(40 * time.Millisecond)
		defer ticker.Stop()
		for {
			pkt, marshalErr := (&rtp.Packet{
				Version:        2,
				PayloadType:    96,
				SSRC:           ssrc,
				SequenceNumber: seq,
				Timestamp:      ts,
				Marker:         true,
				Payload:        payload,
			}).Marshal()
			if marshalErr == nil {
				_, _ = conn.Write(pkt)
			}
			seq++
			ts += 3600
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return func() {
		cancel()
		<-done
	}
}

func TestGB28181SendCascadeModes(t *testing.T) {
	for _, mode := range []string{"udp", "tcp-active", "tcp-passive"} {
		t.Run(mode, func(t *testing.T) {
			p, ok := newInstance(t, gbTestConf+"api: true\napiAddress: 127.0.0.1:19974\npaths: {}\n")
			require.True(t, ok)
			defer p.Close()

			client := &http.Client{Timeout: 5 * time.Second}
			defer client.CloseIdleConnections()
			const apiBase = "http://127.0.0.1:19974/v3/"

			// Open downstream GB28181 receiver and feed H.264 + G.711 media into it.
			var downRes struct{ Data defs.APIGB28181Session }
			httpRequest(t, client, http.MethodPost, apiBase+"gb28181/open", defs.APIGB28181Open{
				Stream: "gb/down",
				IP:     "127.0.0.1",
				SSRC:   "0100000001",
			}, &downRes)
			stopFeed := startTestGBFeeder(t, downRes.Data.LocalAddr, 100000001)
			defer stopFeed()

			require.Eventually(t, func() bool {
				item, err := p.pathManager.APIPathsGet("gb/down")
				return err == nil && item.Online && len(item.Tracks2) == 2
			}, 3*time.Second, 25*time.Millisecond)

			const cascadeSSRC = "0200000009"
			var sendSess defs.APIGB28181SendSession

			switch mode {
			case "udp", "tcp-active":
				upTransport := "udp"
				if mode == "tcp-active" {
					upTransport = "tcp-passive"
				}
				var upRes struct{ Data defs.APIGB28181Session }
				httpRequest(t, client, http.MethodPost, apiBase+"gb28181/open", defs.APIGB28181Open{
					Stream:    "gb/up",
					IP:        "127.0.0.1",
					Transport: upTransport,
					SSRC:      cascadeSSRC,
				}, &upRes)

				httpRequest(t, client, http.MethodPost, apiBase+"gb28181/send/open", defs.APIGB28181SendOpen{
					Stream:     "gb/down",
					Transport:  mode,
					LocalIP:    "127.0.0.1",
					RemoteAddr: upRes.Data.LocalAddr,
					SSRC:       cascadeSSRC,
				}, &sendSess)
				require.Equal(t, defs.APIGB28181SendStateStreaming, sendSess.State)
				require.Positive(t, sendSess.LocalPort)
				require.Equal(t, upRes.Data.LocalAddr, sendSess.RemoteAddr)

			case "tcp-passive":
				httpRequest(t, client, http.MethodPost, apiBase+"gb28181/send/open", defs.APIGB28181SendOpen{
					Stream:    "gb/down",
					Transport: "tcp-passive",
					LocalIP:   "127.0.0.1",
					SSRC:      cascadeSSRC,
					Timeout:   10,
				}, &sendSess)
				require.Equal(t, defs.APIGB28181SendStateWaiting, sendSess.State)
				require.Positive(t, sendSess.LocalPort)

				// Upstream connects actively to the passive sender's bound port.
				var upRes struct{ Data defs.APIGB28181Session }
				httpRequest(t, client, http.MethodPost, apiBase+"gb28181/open", defs.APIGB28181Open{
					Stream:     "gb/up",
					Transport:  "tcp-active",
					RemoteAddr: sendSess.LocalAddr,
					SSRC:       cascadeSSRC,
				}, &upRes)
			}

			// Upstream path receives the cascaded H.264 + G.711 stream.
			require.Eventually(t, func() bool {
				item, err := p.pathManager.APIPathsGet("gb/up")
				return err == nil && item.Online && len(item.Tracks2) == 2 &&
					string(item.Tracks2[0].Codec) == "H264" &&
					string(item.Tracks2[1].Codec) == "G711"
			}, 4*time.Second, 25*time.Millisecond)

			// Verify sender stats, list, get and /v3/stats integration.
			var got defs.APIGB28181SendSession
			require.Eventually(t, func() bool {
				httpRequest(t, client, http.MethodGet, apiBase+"gb28181/send/get/"+sendSess.ID, nil, &got)
				return got.State == defs.APIGB28181SendStateStreaming &&
					got.OutboundBytes > 0 && got.OutboundRTPPackets > 0
			}, 3*time.Second, 25*time.Millisecond)

			var list defs.APIGB28181SendSessionList
			httpRequest(t, client, http.MethodGet, apiBase+"gb28181/send/list?stream=gb/down", nil, &list)
			require.Equal(t, 1, list.ItemCount)
			require.Equal(t, sendSess.ID, list.Items[0].ID)

			var stats protocolstats.Snapshot
			httpRequest(t, client, http.MethodGet, apiBase+"stats", nil, &stats)
			foundConn := false
			for _, c := range stats.Connections {
				if c.ID == sendSess.ID && c.Type == string(defs.APIPathReaderTypeGB28181Sender) {
					foundConn = true
					require.Equal(t, "forward", c.State)
					require.True(t, c.Kickable)
					require.Positive(t, c.OutboundBytes)
				}
			}
			require.True(t, foundConn)

			// Kick via unified stats endpoint closes the sender cleanly.
			httpRequest(t, client, http.MethodPost,
				apiBase+"stats/kick/"+string(defs.APIPathReaderTypeGB28181Sender)+"/"+sendSess.ID, nil, nil)

			require.Eventually(t, func() bool {
				var after defs.APIGB28181SendSessionList
				httpRequest(t, client, http.MethodGet, apiBase+"gb28181/send/list", nil, &after)
				return after.ItemCount == 0
			}, 2*time.Second, 25*time.Millisecond)
		})
	}
}

func TestGB28181SendConcurrentFiltersAndValidation(t *testing.T) {
	p, ok := newInstance(t, gbTestConf+"api: true\napiAddress: 127.0.0.1:19975\npaths: {}\n")
	require.True(t, ok)
	defer p.Close()

	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	const apiBase = "http://127.0.0.1:19975/v3/gb28181/"

	checkStatus := func(method, path, body string, code int) {
		t.Helper()
		req, err := http.NewRequest(method, apiBase+path, strings.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		res, err := client.Do(req)
		require.NoError(t, err)
		defer res.Body.Close()
		require.Equal(t, code, res.StatusCode)
	}

	// Validation errors.
	for _, body := range []string{
		`{}`,
		`{"stream":"all_others","ssrc":"1","remoteAddr":"127.0.0.1:30000"}`,
		`{"stream":"cam","remoteAddr":"127.0.0.1:30000"}`,
		`{"stream":"cam","ssrc":"0","remoteAddr":"127.0.0.1:30000"}`,
		`{"stream":"cam","ssrc":"1","onlyVideo":true,"onlyAudio":true,"remoteAddr":"127.0.0.1:30000"}`,
		`{"stream":"cam","ssrc":"1","payloadType":95,"remoteAddr":"127.0.0.1:30000"}`,
		`{"stream":"cam","ssrc":"1","transport":"tcp-passive","remoteAddr":"127.0.0.1:30000"}`,
		`{"stream":"cam","ssrc":"1","transport":"udp"}`,
		`{"stream":"cam","ssrc":"1","localIP":"invalid","remoteAddr":"127.0.0.1:30000"}`,
		`{"stream":"cam","ssrc":"1","unknown":true}`,
	} {
		checkStatus(http.MethodPost, "send/open", body, http.StatusBadRequest)
	}
	// Missing stream -> 404.
	checkStatus(http.MethodPost, "send/open",
		`{"stream":"missing","ssrc":"1","remoteAddr":"127.0.0.1:30000"}`, http.StatusNotFound)
	checkStatus(http.MethodGet, "send/get/nonexistent", "", http.StatusNotFound)
	checkStatus(http.MethodPost, "send/close", `{}`, http.StatusBadRequest)
	checkStatus(http.MethodPost, "send/close", `{"id":"nonexistent"}`, http.StatusNotFound)

	// Start source stream.
	var downRes struct{ Data defs.APIGB28181Session }
	httpRequest(t, client, http.MethodPost, apiBase+"open", defs.APIGB28181Open{
		Stream: "gb/multi",
		IP:     "127.0.0.1",
		SSRC:   "0100000010",
	}, &downRes)
	stopFeed := startTestGBFeeder(t, downRes.Data.LocalAddr, 100000010)
	defer stopFeed()

	require.Eventually(t, func() bool {
		item, err := p.pathManager.APIPathsGet("gb/multi")
		return err == nil && item.Online && len(item.Tracks2) == 2
	}, 3*time.Second, 25*time.Millisecond)

	// Open two upstream receivers: one for video-only, one for audio-only.
	var upVideo, upAudio struct{ Data defs.APIGB28181Session }
	httpRequest(t, client, http.MethodPost, apiBase+"open", defs.APIGB28181Open{
		Stream: "gb/up-video",
		IP:     "127.0.0.1",
		SSRC:   "0200000011",
	}, &upVideo)
	httpRequest(t, client, http.MethodPost, apiBase+"open", defs.APIGB28181Open{
		Stream: "gb/up-audio",
		IP:     "127.0.0.1",
		SSRC:   "0200000012",
	}, &upAudio)

	var sVideo, sAudio defs.APIGB28181SendSession
	httpRequest(t, client, http.MethodPost, apiBase+"send/open", defs.APIGB28181SendOpen{
		Stream:     "gb/multi",
		LocalIP:    "127.0.0.1",
		RemoteAddr: upVideo.Data.LocalAddr,
		SSRC:       "0200000011",
		OnlyVideo:  true,
	}, &sVideo)
	httpRequest(t, client, http.MethodPost, apiBase+"send/open", defs.APIGB28181SendOpen{
		Stream:     "gb/multi",
		LocalIP:    "127.0.0.1",
		RemoteAddr: upAudio.Data.LocalAddr,
		SSRC:       "0200000012",
		OnlyAudio:  true,
	}, &sAudio)

	require.Eventually(t, func() bool {
		v, err1 := p.pathManager.APIPathsGet("gb/up-video")
		a, err2 := p.pathManager.APIPathsGet("gb/up-audio")
		return err1 == nil && err2 == nil && v.Online && a.Online &&
			len(v.Tracks2) == 1 && string(v.Tracks2[0].Codec) == "H264" &&
			len(a.Tracks2) == 1 && string(a.Tracks2[0].Codec) == "G711"
	}, 4*time.Second, 25*time.Millisecond)

	// Paginated list check.
	var page1 defs.APIGB28181SendSessionList
	httpRequest(t, client, http.MethodGet, apiBase+"send/list?itemsPerPage=1&page=0", nil, &page1)
	require.Equal(t, 2, page1.ItemCount)
	require.Equal(t, 2, page1.PageCount)
	require.Len(t, page1.Items, 1)

	// Mismatched stream+id close returns 409.
	checkStatus(http.MethodPost, "send/close",
		fmt.Sprintf(`{"id":%q,"stream":"gb/other"}`, sVideo.ID), http.StatusConflict)

	// Close video sender by stream + ssrc; audio sender stays alive.
	var okResp defs.APIOK
	httpRequest(t, client, http.MethodPost, apiBase+"send/close", defs.APIGB28181SendClose{
		Stream: "gb/multi",
		SSRC:   "0200000011",
	}, &okResp)
	require.Equal(t, defs.APIOKStatusOK, okResp.Status)

	var remaining defs.APIGB28181SendSessionList
	httpRequest(t, client, http.MethodGet, apiBase+"send/list", nil, &remaining)
	require.Equal(t, 1, remaining.ItemCount)
	require.Equal(t, sAudio.ID, remaining.Items[0].ID)

	// Close remaining by ID.
	httpRequest(t, client, http.MethodPost, apiBase+"send/close", defs.APIGB28181SendClose{
		ID: sAudio.ID,
	}, &okResp)
	require.Equal(t, defs.APIOKStatusOK, okResp.Status)
}

func TestGB28181SendPortRangeAndPassiveTimeout(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer occupied.Close()
	port := occupied.Addr().(*net.TCPAddr).Port

	p, ok := newInstance(t, gbTestConf+fmt.Sprintf("gb28181PortRange: '%d-%d'\npaths: {}\n", port, port))
	require.True(t, ok)
	defer p.Close()

	pm := p.pathManager
	// Open receiver on explicit non-range port 0 -> bypass range by using fixed port on a free UDP socket first.
	probe, err := net.ListenPacket("udp", "127.0.0.1:0")
	require.NoError(t, err)
	recvPort := uint16(probe.LocalAddr().(*net.UDPAddr).Port)
	require.NoError(t, probe.Close())

	down, err := pm.GB28181Open(t.Context(), defs.APIGB28181Open{
		Stream: "gb/src",
		IP:     "127.0.0.1",
		Port:   recvPort,
		SSRC:   "0100000020",
	})
	require.NoError(t, err)
	stopFeed := startTestGBFeeder(t, down.LocalAddr, 100000020)
	defer stopFeed()

	require.Eventually(t, func() bool {
		item, getErr := pm.APIPathsGet("gb/src")
		return getErr == nil && item.Online
	}, 3*time.Second, 25*time.Millisecond)

	// Port range is exhausted while occupied holds the single TCP port.
	_, err = pm.GB28181SendOpen(t.Context(), defs.APIGB28181SendOpen{
		Stream:    "gb/src",
		Transport: "tcp-passive",
		LocalIP:   "127.0.0.1",
		SSRC:      "0200000020",
		Timeout:   1,
	})
	require.ErrorIs(t, err, defs.ErrGB28181Conflict)

	// Release port and verify tcp-passive binds the configured range port and auto-expires on timeout.
	require.NoError(t, occupied.Close())
	sess, err := pm.GB28181SendOpen(t.Context(), defs.APIGB28181SendOpen{
		Stream:    "gb/src",
		Transport: "tcp-passive",
		LocalIP:   "127.0.0.1",
		SSRC:      "0200000020",
		Timeout:   1,
	})
	require.NoError(t, err)
	require.Equal(t, uint16(port), sess.LocalPort)

	require.Eventually(t, func() bool {
		list, listErr := pm.GB28181SendList(t.Context(), "")
		return listErr == nil && len(list) == 0
	}, 3*time.Second, 25*time.Millisecond)

	// Verify local port was released after passive timeout.
	recheck, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	require.NoError(t, err)
	require.NoError(t, recheck.Close())

	// Also verify raw TCP RFC 4571 framing on tcp-active against a direct listener.
	rawListener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer rawListener.Close()

	accepted := make(chan net.Conn, 1)
	go func() {
		c, acceptErr := rawListener.Accept()
		if acceptErr == nil {
			accepted <- c
		}
	}()

	activeSess, err := pm.GB28181SendOpen(t.Context(), defs.APIGB28181SendOpen{
		Stream:     "gb/src",
		Transport:  "tcp-active",
		LocalIP:    "127.0.0.1",
		RemoteAddr: rawListener.Addr().String(),
		SSRC:       "0200000021",
	})
	require.NoError(t, err)
	require.Equal(t, uint16(port), activeSess.LocalPort)

	conn := <-accepted
	defer conn.Close()
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(3*time.Second)))
	var hdr [2]byte
	_, err = conn.Read(hdr[:])
	require.NoError(t, err)
	pktLen := binary.BigEndian.Uint16(hdr[:])
	require.Positive(t, pktLen)
	buf := make([]byte, pktLen)
	n := 0
	for n < len(buf) {
		readN, readErr := conn.Read(buf[n:])
		require.NoError(t, readErr)
		n += readN
	}
	var pkt rtp.Packet
	require.NoError(t, pkt.Unmarshal(buf))
	require.Equal(t, uint32(200000021), pkt.SSRC)
	require.Equal(t, uint8(96), pkt.PayloadType)

	require.NoError(t, pm.GB28181SendClose(t.Context(), defs.APIGB28181SendClose{ID: activeSess.ID}))
}

func TestGB28181SendUDPMultiplexAndCleanup(t *testing.T) {
	p, ok := newInstance(t, gbTestConf+"api: true\napiAddress: 127.0.0.1:19976\npaths: {}\n")
	require.True(t, ok)
	defer p.Close()

	pm := p.pathManager
	down, err := pm.GB28181Open(t.Context(), defs.APIGB28181Open{
		Stream: "gb/src",
		IP:     "127.0.0.1",
		SSRC:   "0100000030",
	})
	require.NoError(t, err)
	stopFeed := startTestGBFeeder(t, down.LocalAddr, 100000030)
	defer stopFeed()

	require.Eventually(t, func() bool {
		item, getErr := pm.APIPathsGet("gb/src")
		return getErr == nil && item.Online
	}, 3*time.Second, 25*time.Millisecond)

	// Multiplex is rejected for TCP.
	_, err = pm.GB28181SendOpen(t.Context(), defs.APIGB28181SendOpen{
		Stream:     "gb/src",
		Transport:  "tcp-active",
		LocalIP:    "127.0.0.1",
		RemoteAddr: "127.0.0.1:30000",
		SSRC:       "0200000031",
		Multiplex:  true,
	})
	require.Error(t, err)

	// Open two upstream receivers (with custom payload type 98 on a shared UDP receiver).
	up1, err := pm.GB28181Open(t.Context(), defs.APIGB28181Open{
		Stream: "gb/up1", IP: "127.0.0.1", Multiplex: true, SSRC: "0200000031",
	})
	require.NoError(t, err)
	up2, err := pm.GB28181Open(t.Context(), defs.APIGB28181Open{
		Stream: "gb/up2", IP: "127.0.0.1", Multiplex: true, SSRC: "0200000032",
	})
	require.NoError(t, err)

	// Open two multiplexed UDP senders sharing one localPort (requested 0).
	s1, err := pm.GB28181SendOpen(t.Context(), defs.APIGB28181SendOpen{
		Stream: "gb/src", LocalIP: "127.0.0.1", RemoteAddr: up1.LocalAddr, SSRC: "0200000031", Multiplex: true,
	})
	require.NoError(t, err)
	require.True(t, s1.Multiplex)

	s2, err := pm.GB28181SendOpen(t.Context(), defs.APIGB28181SendOpen{
		Stream: "gb/src", LocalIP: "127.0.0.1", RemoteAddr: up2.LocalAddr, SSRC: "0200000032", Multiplex: true,
	})
	require.NoError(t, err)
	require.Equal(t, s1.LocalPort, s2.LocalPort)

	// Duplicate (remoteAddr, ssrc) on the same shared UDP sender is rejected with 409 Conflict.
	_, err = pm.GB28181SendOpen(t.Context(), defs.APIGB28181SendOpen{
		Stream: "gb/src", LocalIP: "127.0.0.1", RemoteAddr: up1.LocalAddr, SSRC: "0200000031", Multiplex: true,
	})
	require.ErrorIs(t, err, defs.ErrGB28181Conflict)

	require.Eventually(t, func() bool {
		p1, e1 := pm.APIPathsGet("gb/up1")
		p2, e2 := pm.APIPathsGet("gb/up2")
		return e1 == nil && e2 == nil && p1.Online && p2.Online
	}, 3*time.Second, 25*time.Millisecond)

	// Closing s1 leaves s2 running on the shared socket.
	require.NoError(t, pm.GB28181SendClose(t.Context(), defs.APIGB28181SendClose{ID: s1.ID}))
	before, err := pm.GB28181SendGet(t.Context(), s2.ID)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		after, getErr := pm.GB28181SendGet(t.Context(), s2.ID)
		return getErr == nil && after.OutboundRTPPackets > before.OutboundRTPPackets
	}, 2*time.Second, 25*time.Millisecond)

	// Closing the source stream tears down s2 and releases the shared UDP port.
	require.NoError(t, pm.GB28181Close(t.Context(), defs.APIGB28181Close{Stream: "gb/src"}))
	require.Eventually(t, func() bool {
		list, listErr := pm.GB28181SendList(t.Context(), "")
		return listErr == nil && len(list) == 0
	}, 3*time.Second, 25*time.Millisecond)

	pc, err := net.ListenPacket("udp", s1.LocalAddr)
	require.NoError(t, err)
	require.NoError(t, pc.Close())
}

func TestGB28181SendTCPPeerDisconnectCustomPTAndAuth(t *testing.T) {
	p, ok := newInstance(t, gbTestConf+`api: true
apiAddress: 127.0.0.1:19977
authInternalUsers:
  - user: operator
    pass: secret
    permissions: [{action: api}]
paths: {}
`)
	require.True(t, ok)
	defer p.Close()

	// Verify /v3/gb28181/send/* requires API auth.
	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	unauthReq, err := http.NewRequest(http.MethodGet, "http://127.0.0.1:19977/v3/gb28181/send/list", nil)
	require.NoError(t, err)
	unauthRes, err := client.Do(unauthReq)
	require.NoError(t, err)
	require.Equal(t, http.StatusUnauthorized, unauthRes.StatusCode)
	unauthRes.Body.Close()

	pm := p.pathManager
	down, err := pm.GB28181Open(t.Context(), defs.APIGB28181Open{
		Stream: "gb/src", IP: "127.0.0.1", SSRC: "0100000040",
	})
	require.NoError(t, err)
	stopFeed := startTestGBFeeder(t, down.LocalAddr, 100000040)
	defer stopFeed()
	require.Eventually(t, func() bool {
		item, getErr := pm.APIPathsGet("gb/src")
		return getErr == nil && item.Online
	}, 3*time.Second, 25*time.Millisecond)

	// Start raw TCP peer, verify custom PT=98, then abruptly close peer connection.
	rawListener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer rawListener.Close()

	accepted := make(chan net.Conn, 1)
	go func() {
		if c, acceptErr := rawListener.Accept(); acceptErr == nil {
			accepted <- c
		}
	}()

	sess, err := pm.GB28181SendOpen(t.Context(), defs.APIGB28181SendOpen{
		Stream:      "gb/src",
		Transport:   "tcp-active",
		LocalIP:     "127.0.0.1",
		RemoteAddr:  rawListener.Addr().String(),
		SSRC:        "0200000040",
		PayloadType: 98,
	})
	require.NoError(t, err)
	require.Equal(t, uint8(98), sess.PayloadType)

	conn := <-accepted
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(3*time.Second)))
	var hdr [2]byte
	_, err = conn.Read(hdr[:])
	require.NoError(t, err)
	buf := make([]byte, binary.BigEndian.Uint16(hdr[:]))
	n := 0
	for n < len(buf) {
		readN, readErr := conn.Read(buf[n:])
		require.NoError(t, readErr)
		n += readN
	}
	var pkt rtp.Packet
	require.NoError(t, pkt.Unmarshal(buf))
	require.Equal(t, uint8(98), pkt.PayloadType)

	// Abruptly close TCP peer; sender must notice write failure and clean up automatically.
	require.NoError(t, conn.Close())
	require.Eventually(t, func() bool {
		list, listErr := pm.GB28181SendList(t.Context(), "")
		return listErr == nil && len(list) == 0
	}, 3*time.Second, 25*time.Millisecond)
}

func TestGB28181SendTriggersOnDemandSource(t *testing.T) {
	p, ok := newInstance(t, `rtsp: true
rtspTransports: [tcp]
rtspAddress: 127.0.0.1:18579
rtmp: false
hls: false
webrtc: false
srt: false
moq: false
paths:
  ondemand:
    source: rtsp://127.0.0.1:18579/gb/origin
    sourceOnDemand: true
`)
	require.True(t, ok)
	defer p.Close()

	pm := p.pathManager
	origin, err := pm.GB28181Open(t.Context(), defs.APIGB28181Open{
		Stream: "gb/origin", IP: "127.0.0.1", SSRC: "0100000050",
	})
	require.NoError(t, err)
	stopFeed := startTestGBFeeder(t, origin.LocalAddr, 100000050)
	defer stopFeed()
	require.Eventually(t, func() bool {
		item, getErr := pm.APIPathsGet("gb/origin")
		return getErr == nil && item.Online
	}, 3*time.Second, 25*time.Millisecond)

	// On-demand path is offline before cascade starts.
	od, err := pm.APIPathsGet("ondemand")
	require.NoError(t, err)
	require.False(t, od.Online)

	up, err := pm.GB28181Open(t.Context(), defs.APIGB28181Open{
		Stream: "gb/up-od", IP: "127.0.0.1", SSRC: "0200000050",
	})
	require.NoError(t, err)

	// Starting GB28181 sender on the on-demand path wakes up its static RTSP source automatically.
	sess, err := pm.GB28181SendOpen(t.Context(), defs.APIGB28181SendOpen{
		Stream: "ondemand", LocalIP: "127.0.0.1", RemoteAddr: up.LocalAddr, SSRC: "0200000050",
	})
	require.NoError(t, err)
	defer pm.GB28181SendClose(t.Context(), defs.APIGB28181SendClose{ID: sess.ID}) //nolint:errcheck

	require.Eventually(t, func() bool {
		item, getErr := pm.APIPathsGet("gb/up-od")
		return getErr == nil && item.Online && len(item.Tracks2) >= 1
	}, 4*time.Second, 25*time.Millisecond)
}
