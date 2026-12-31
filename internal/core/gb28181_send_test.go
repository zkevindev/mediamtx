package core

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/mpeg4audio"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/defs"
	"github.com/bluenviron/mediamtx/internal/protocols/gb28181"
	"github.com/bluenviron/mediamtx/internal/protocolstats"
	"github.com/bluenviron/mediamtx/internal/stream"
	"github.com/bluenviron/mediamtx/internal/test"
	"github.com/bluenviron/mediamtx/internal/unit"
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

				var waiting protocolstats.Snapshot
				httpRequest(t, client, http.MethodGet, apiBase+"stats", nil, &waiting)
				require.Len(t, waiting.Connections, 1)
				require.Equal(t, "gb28181Source", waiting.Connections[0].Type)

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

func TestGB28181SendDiscardedAcrossStreamChange(t *testing.T) {
	makeStream := func() *stream.Stream {
		st := &stream.Stream{
			OrigDesc:       &description.Session{Medias: []*description.Media{test.UniqueMediaH264()}},
			WriteQueueSize: 2, UDPMaxPayloadSize: 1462, Parent: test.NilLogger,
		}
		require.NoError(t, st.Initialize())
		t.Cleanup(st.Close)
		return st
	}
	st := makeStream()
	sub := &stream.SubStream{Stream: st}
	require.NoError(t, sub.Initialize())

	// Block the first reader until its queue overflows, then replace it as on a PSM change.
	r := &stream.Reader{Parent: test.NilLogger}
	block := make(chan struct{})
	m := st.OrigDesc.Medias[0]
	r.OnData(m, m.Formats[0], func(*unit.Unit) error {
		<-block
		return nil
	})
	st.AddReader(r)
	sender := &gbSender{reader: r, stream: st}
	for i := range 16 {
		sub.WriteUnit(m, m.Formats[0], &unit.Unit{PTS: int64(i) * 3600, Payload: unit.PayloadH264{{5, 2}}})
	}
	close(block)
	before := sender.snapshot()
	next := makeStream()
	sender.replaceStream(next)
	defer next.RemoveReader(sender.reader)
	require.Positive(t, before.OutboundFramesDiscarded)
	require.Equal(t, before.OutboundFramesDiscarded, sender.snapshot().OutboundFramesDiscarded)
	require.Equal(t, []string{"H264"}, sender.snapshot().Codecs)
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
		`{"stream":"cam","ssrc":"1","localIP":"127.0.0.1","remoteAddr":"[::1]:30000"}`,
		`{"stream":"cam","ssrc":"1","localIP":"::1","remoteAddr":"127.0.0.1:30000"}`,
		`{"stream":"cam","ssrc":"1","remoteAddr":"[::ffff:0.0.0.0]:30000"}`,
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

	var stats protocolstats.Snapshot
	httpRequest(t, client, http.MethodGet, "http://127.0.0.1:19975/v3/stats", nil, &stats)
	sent := make(map[string][]string)
	for _, c := range stats.Connections {
		if c.State == "forward" {
			sent[c.ID] = c.Codecs
		}
	}
	require.Equal(t, map[string][]string{sVideo.ID: {"H264"}, sAudio.ID: {"G711"}}, sent)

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
	_, err = io.ReadFull(conn, hdr[:])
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

	// Open two upstream receivers on a shared UDP port.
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
	_, err = io.ReadFull(conn, hdr[:])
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

	od, err = pm.APIPathsGet("ondemand")
	require.NoError(t, err)
	stats := p.protocolServers().Snapshot([]defs.APIPath{*od})
	for _, c := range stats.Connections {
		if c.Type == "rtspSource" && c.Path == "ondemand" {
			require.Equal(t, "publish", c.State)
			require.Equal(t, "127.0.0.1:18579", c.RemoteAddr)
			require.Positive(t, c.InboundBytes)
			require.False(t, c.Kickable)
			return
		}
	}
	t.Fatal("missing on-demand RTSP source")
}

func newGBSendSource(t *testing.T, medias ...*description.Media) (*pathManager, *defs.PathAddPublisherRes) {
	t.Helper()
	p, ok := newInstance(t, gbTestConf+"paths:\n  cam:\n")
	require.True(t, ok)
	t.Cleanup(p.Close)
	pub, err := p.pathManager.AddPublisher(defs.PathAddPublisherReq{
		Author:        &dummyPublisher{},
		AccessRequest: defs.PathAccessRequest{Name: "cam", Publish: true, SkipAuth: true},
		Desc:          &description.Session{Medias: medias},
	})
	require.NoError(t, err)
	return p.pathManager, pub
}

func TestGB28181SendConcurrentFixedPort(t *testing.T) {
	pm, pub := newGBSendSource(t, test.UniqueMediaH264())
	dst, err := net.ListenPacket("udp4", "127.0.0.1:0")
	require.NoError(t, err)
	defer dst.Close()

	probe, err := net.ListenPacket("udp4", "127.0.0.1:0")
	require.NoError(t, err)
	port := uint16(probe.LocalAddr().(*net.UDPAddr).Port)
	require.NoError(t, probe.Close())

	req := defs.APIGB28181SendOpen{
		Stream: "cam", LocalIP: "127.0.0.1", LocalPort: port, Multiplex: true, RemoteAddr: dst.LocalAddr().String(),
	}
	// Race the first bind. Different SSRCs must share the socket.
	var sessions [32]*defs.APIGB28181SendSession
	var errs [len(sessions)]error
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range sessions {
		wg.Go(func() {
			r := req
			r.SSRC = strconv.Itoa(i + 1)
			<-start
			sessions[i], errs[i] = pm.GB28181SendOpen(t.Context(), r)
		})
	}
	close(start)
	wg.Wait()
	for i, openErr := range errs {
		require.NoError(t, openErr)
		require.Equal(t, port, sessions[i].LocalPort)
		require.Equal(t, []string{"H264"}, sessions[i].Codecs)
	}

	// A mapped IPv4 address must not bypass duplicate route detection.
	dup := req
	dup.RemoteAddr = "[::ffff:127.0.0.1]:" + strconv.Itoa(dst.LocalAddr().(*net.UDPAddr).Port)
	dup.SSRC = "0000000001"
	_, err = pm.GB28181SendOpen(t.Context(), dup)
	require.ErrorIs(t, err, defs.ErrGB28181Conflict)

	// Keep one route alive while all other senders shut down.
	for i := 1; i < len(sessions); i++ {
		wg.Go(func() {
			errs[i] = pm.GB28181SendClose(t.Context(), defs.APIGB28181SendClose{ID: sessions[i].ID})
		})
	}
	wg.Wait()
	for _, closeErr := range errs {
		require.NoError(t, closeErr)
	}
	media := pub.SubStream.Stream.OrigDesc.Medias[0]
	require.Eventually(t, func() bool {
		pub.SubStream.WriteUnit(media, media.Formats[0], &unit.Unit{Payload: unit.PayloadH264{{0x65, 0x88, 0x84}}})
		s, getErr := pm.GB28181SendGet(t.Context(), sessions[0].ID)
		return getErr == nil && s.OutboundRTPPackets > 0
	}, 2*time.Second, 10*time.Millisecond)
	require.NoError(t, dst.SetReadDeadline(time.Now().Add(time.Second)))
	buf := make([]byte, 1500)
	n, src, err := dst.ReadFrom(buf)
	require.NoError(t, err)
	require.Equal(t, sessions[0].LocalAddr, src.String())
	var pkt rtp.Packet
	require.NoError(t, pkt.Unmarshal(buf[:n]))
	require.Equal(t, uint32(1), pkt.SSRC)

	require.NoError(t, pm.GB28181SendClose(t.Context(), defs.APIGB28181SendClose{Stream: "cam"}))
	rebound, err := net.ListenPacket("udp4", sessions[0].LocalAddr)
	require.NoError(t, err)
	require.NoError(t, rebound.Close())
}

func TestGB28181SendIdleTCPDisconnect(t *testing.T) {
	for _, mode := range []string{"tcp-active", "tcp-passive"} {
		t.Run(mode, func(t *testing.T) {
			pm, _ := newGBSendSource(t, test.UniqueMediaH264())
			req := defs.APIGB28181SendOpen{Stream: "cam", Transport: mode, LocalIP: "127.0.0.1", SSRC: "1"}
			var listener *net.TCPListener
			if mode == "tcp-active" {
				l, err := net.Listen("tcp4", "127.0.0.1:0")
				require.NoError(t, err)
				defer l.Close()
				listener = l.(*net.TCPListener)
				req.RemoteAddr = l.Addr().String()
			}
			s, err := pm.GB28181SendOpen(t.Context(), req)
			require.NoError(t, err)
			var conn net.Conn
			if listener != nil {
				require.NoError(t, listener.SetDeadline(time.Now().Add(time.Second)))
				conn, err = listener.Accept()
			} else {
				conn, err = net.DialTimeout("tcp4", s.LocalAddr, time.Second)
			}
			require.NoError(t, err)
			defer conn.Close()
			require.Eventually(t, func() bool {
				v, getErr := pm.GB28181SendGet(t.Context(), s.ID)
				return getErr == nil && v.State == defs.APIGB28181SendStateStreaming && v.OutboundRTPPackets == 0
			}, time.Second, 10*time.Millisecond)
			require.NoError(t, conn.Close())
			require.Eventually(t, func() bool {
				_, getErr := pm.GB28181SendGet(t.Context(), s.ID)
				return errors.Is(getErr, defs.ErrGB28181SessionNotFound)
			}, 2*time.Second, 10*time.Millisecond)
		})
	}
}

func TestGB28181SendCodecs(t *testing.T) {
	for _, video := range []string{"H264", "H265"} {
		for _, audio := range []string{"AAC", "PCMA", "PCMU"} {
			t.Run(video+"/"+audio, func(t *testing.T) {
				testGB28181SendCodecs(t, video, audio)
			})
		}
	}
}

func testGB28181SendCodecs(t *testing.T, video, audio string) {
	t.Helper()

	v := test.UniqueMediaH264()
	videoType := byte(gb28181.H264)
	var inter unit.Payload = unit.PayloadH264{{0x41, 1, 2}}
	var key unit.Payload = unit.PayloadH264{{0x65, 1, 2}}
	expected := h264.AnnexB{test.FormatH264.SPS, test.FormatH264.PPS, {0x65, 1, 2}}
	if video == "H265" {
		f := test.FormatH265
		v = &description.Media{Type: description.MediaTypeVideo, Formats: []format.Format{f}}
		videoType = gb28181.H265
		inter = unit.PayloadH265{{0x02, 1, 2}}
		key = unit.PayloadH265{{0x26, 1, 2}}
		expected = h264.AnnexB{f.VPS, f.SPS, f.PPS, {0x26, 1, 2}}
	}

	a := test.UniqueMediaMPEG4Audio()
	audioType := byte(gb28181.AAC)
	aus := unit.PayloadMPEG4Audio{{1, 2, 3}, {4, 5, 6}}
	var payload unit.Payload = aus
	if audio != "AAC" {
		f := &format.G711{PayloadTyp: 8, SampleRate: 8000, ChannelCount: 1}
		audioType = gb28181.PCMA
		if audio == "PCMU" {
			f.PayloadTyp, f.MULaw = 0, true
			audioType = gb28181.PCMU
		}
		a = &description.Media{Type: description.MediaTypeAudio, Formats: []format.Format{f}}
		payload = unit.PayloadG711{0x55, 0xd5, 0x7f, 0xff}
	}

	pm, pub := newGBSendSource(t, v, a)
	dst, err := net.ListenPacket("udp4", "127.0.0.1:0")
	require.NoError(t, err)
	defer dst.Close()
	s, err := pm.GB28181SendOpen(t.Context(), defs.APIGB28181SendOpen{
		Stream: "cam", RemoteAddr: dst.LocalAddr().String(), SSRC: "4294967295", PayloadType: 127,
	})
	require.NoError(t, err)
	defer pm.GB28181SendClose(t.Context(), defs.APIGB28181SendClose{ID: s.ID}) //nolint:errcheck
	pub.SubStream.Stream.WaitForReaders()

	// Ignore audio and non-random-access video until the first IDR.
	pub.SubStream.WriteUnit(a, a.Formats[0], &unit.Unit{Payload: payload})
	pub.SubStream.WriteUnit(v, v.Formats[0], &unit.Unit{Payload: inter})
	pub.SubStream.WriteUnit(v, v.Formats[0], &unit.Unit{PTS: 90000, Payload: key})
	pub.SubStream.WriteUnit(a, a.Formats[0], &unit.Unit{PTS: int64(a.Formats[0].ClockRate()), Payload: payload})

	var dec gb28181.Decoder
	require.NoError(t, dst.SetReadDeadline(time.Now().Add(2*time.Second)))
	readPack := func() gb28181.Pack {
		t.Helper()
		buf := make([]byte, 1500)
		n, _, readErr := dst.ReadFrom(buf)
		require.NoError(t, readErr)
		var pkt rtp.Packet
		require.NoError(t, pkt.Unmarshal(buf[:n]))
		require.Equal(t, uint32(4294967295), pkt.SSRC)
		require.Equal(t, uint8(127), pkt.PayloadType)
		packs, decErr := dec.Decode(&pkt)
		require.NoError(t, decErr)
		require.Len(t, packs, 1)
		return packs[0]
	}
	first := readPack()
	require.Equal(t, videoType, first.VideoType)
	require.Equal(t, audioType, first.AudioType)
	require.Equal(t, int64(90000), first.Video.PTS)
	var annexB h264.AnnexB
	require.NoError(t, annexB.Unmarshal(first.Video.Data))
	require.Equal(t, expected, annexB)
	if audio != "AAC" {
		pack := readPack()
		require.Equal(t, []gb28181.Frame{{PTS: 90000, Data: payload.(unit.PayloadG711)}}, pack.Audio)
		return
	}
	for i, au := range aus {
		pack := readPack()
		require.Len(t, pack.Audio, 1)
		require.Equal(t, int64(44100+i*1024)*90000/44100, pack.Audio[0].PTS)
		var adts mpeg4audio.ADTSPackets
		require.NoError(t, adts.Unmarshal(pack.Audio[0].Data))
		require.Len(t, adts, 1)
		require.Equal(t, 44100, adts[0].SampleRate)
		require.Equal(t, au, adts[0].AU)
	}
}

func TestGB28181SendFailureCleanup(t *testing.T) {
	pm, _ := newGBSendSource(t, test.UniqueMediaH264())
	req := defs.APIGB28181SendOpen{Stream: "cam", LocalIP: "127.0.0.1", Transport: "tcp-passive", SSRC: "7"}
	req.OnlyAudio = true
	_, err := pm.GB28181SendOpen(t.Context(), req)
	require.ErrorContains(t, err, "no GB28181-compatible tracks")
	req.OnlyAudio = false
	s, err := pm.GB28181SendOpen(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, uint32(30), s.Timeout)
	require.Equal(t, "0000000007", s.SSRC)
	require.ErrorIs(t, pm.GB28181SendClose(t.Context(), defs.APIGB28181SendClose{ID: s.ID, SSRC: "8"}),
		defs.ErrGB28181Conflict)
	req.LocalPort = s.LocalPort
	_, err = pm.GB28181SendOpen(t.Context(), req)
	require.ErrorIs(t, err, defs.ErrGB28181Conflict)
	path, err := pm.APIPathsGet("cam")
	require.NoError(t, err)
	require.Len(t, path.Readers, 1)
	require.NoError(t, pm.GB28181SendClose(t.Context(), defs.APIGB28181SendClose{Stream: "cam", SSRC: "7"}))

	// Dial the now-closed listener and check that neither a reader nor a session remains.
	req.Transport = "tcp"
	req.RemoteAddr = s.LocalAddr
	req.LocalPort = 0
	_, err = pm.GB28181SendOpen(t.Context(), req)
	require.ErrorIs(t, err, defs.ErrGB28181Conflict)
	path, err = pm.APIPathsGet("cam")
	require.NoError(t, err)
	require.Empty(t, path.Readers)
	list, err := pm.GB28181SendList(t.Context(), "cam")
	require.NoError(t, err)
	require.Empty(t, list)
}

func TestGB28181SendLongRunningPTS(t *testing.T) {
	t.Parallel()
	const seconds int64 = 1 << 34
	for _, rate := range []int64{8000, 44100, 48000} {
		require.Equal(t, seconds*90000+45000, scalePTS90k(seconds*rate+rate/2, rate))
		require.Equal(t, int64(-45000), scalePTS90k(-rate/2, rate))
	}
}

func TestGB28181SendRawAudio(t *testing.T) {
	for _, codec := range []string{"PCMA", "PCMU"} {
		t.Run(codec, func(t *testing.T) {
			pt := uint8(8)
			if codec == "PCMU" {
				pt = 0
			}
			f := &format.G711{PayloadTyp: pt, MULaw: pt == 0, SampleRate: 8000, ChannelCount: 1}
			a := &description.Media{Type: description.MediaTypeAudio, Formats: []format.Format{f}}
			pm, pub := newGBSendSource(t, a)
			dst, err := net.ListenPacket("udp4", "127.0.0.1:0")
			require.NoError(t, err)
			defer dst.Close()
			s, err := pm.GB28181SendOpen(t.Context(), defs.APIGB28181SendOpen{
				Stream: "cam", RemoteAddr: dst.LocalAddr().String(), SSRC: "42", AudioRTP: codec, RTCPTimeout: 1,
			})
			require.NoError(t, err)
			pub.SubStream.Stream.WaitForReaders()
			pub.SubStream.WriteUnit(a, f, &unit.Unit{PTS: 8000, Payload: make(unit.PayloadG711, 320)})
			require.NoError(t, dst.SetReadDeadline(time.Now().Add(time.Second)))
			buf := make([]byte, 1500)
			var peer net.Addr
			for i := range 2 {
				n, addr, e := dst.ReadFrom(buf)
				require.NoError(t, e)
				peer = addr
				var pkt rtp.Packet
				require.NoError(t, pkt.Unmarshal(buf[:n]))
				require.Len(t, pkt.Payload, 160)
				require.Equal(t, uint32(8000+i*160), pkt.Timestamp)
				require.Equal(t, pt, pkt.PayloadType)
				require.Equal(t, uint32(42), pkt.SSRC)
			}
			rr, err := (&rtcp.ReceiverReport{SSRC: 1, Reports: []rtcp.ReceptionReport{{SSRC: 42}}}).Marshal()
			require.NoError(t, err)
			for range 3 {
				time.Sleep(400 * time.Millisecond)
				_, err = dst.WriteTo(rr, peer)
				require.NoError(t, err)
			}
			_, err = pm.GB28181SendGet(t.Context(), s.ID)
			require.NoError(t, err)
			require.Eventually(t, func() bool {
				_, e := pm.GB28181SendGet(t.Context(), s.ID)
				return e != nil
			}, 2*time.Second, 50*time.Millisecond)
		})
	}
}

func TestGB28181FeedbackOptions(t *testing.T) {
	for _, req := range []defs.APIGB28181Open{
		{Stream: "cam", RTCPMux: true, Multiplex: true},
		{Stream: "cam", RTCPMux: true, Transport: "tcp-passive"},
		{Stream: "cam", ReorderDelayMS: 1001},
		{Stream: "cam", ReorderDelayMS: 200, Transport: "tcp-active", RemoteAddr: "127.0.0.1:10000"},
	} {
		require.Error(t, normalizeGB(&req))
	}
	for _, req := range []defs.APIGB28181SendOpen{
		{Stream: "cam", SSRC: "1", RTCPMux: true, Multiplex: true, RemoteAddr: "127.0.0.1:10000"},
		{Stream: "cam", SSRC: "1", RTCPMux: true, Transport: "tcp-passive"},
	} {
		_, err := normalizeGBSend(&req)
		require.ErrorContains(t, err, "rtcpMux")
	}
}
