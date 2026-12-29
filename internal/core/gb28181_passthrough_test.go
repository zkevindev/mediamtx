package core

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/defs"
)

func TestGB28181Passthrough(t *testing.T) {
	for _, transport := range []string{"udp", "tcp-passive", "tcp-active"} {
		t.Run(transport, func(t *testing.T) {
			testGB28181Passthrough(t, transport)
		})
	}
}

func testGB28181Passthrough(t *testing.T, transport string) {
	t.Helper()

	config := strings.Replace(gbTestConf, "rtsp: false", "rtspAddress: 127.0.0.1:18584\nrtspTransports: [tcp]", 1)
	p, ok := newInstance(t, config+"paths: {}\n")
	require.True(t, ok)
	defer p.Close()
	pm := p.pathManager

	req := defs.APIGB28181Open{
		Stream: "gb/ps", Transport: transport, SSRC: "1234", PayloadType: 103, Passthrough: true,
	}
	var device *net.TCPListener
	var err error
	if transport == "tcp-active" {
		device, err = net.ListenTCP("tcp", &net.TCPAddr{IP: net.ParseIP("127.0.0.1")})
		require.NoError(t, err)
		defer func() { _ = device.Close() }()
		req.RemoteAddr = device.Addr().String()
	} else {
		req.IP, req.Multiplex = "127.0.0.1", true
	}
	recv, err := pm.GB28181Open(t.Context(), req)
	require.NoError(t, err)
	require.True(t, recv.Passthrough)
	require.Equal(t, req.PayloadType, recv.PayloadType)

	var in net.Conn
	if device != nil {
		require.NoError(t, device.SetDeadline(time.Now().Add(3*time.Second)))
		in, err = device.Accept()
	} else {
		in, err = net.DialTimeout(strings.Split(transport, "-")[0], recv.LocalAddr, time.Second)
	}
	require.NoError(t, err)
	defer in.Close()
	send := func(pkt *rtp.Packet) {
		t.Helper()
		buf, marshalErr := pkt.Marshal()
		require.NoError(t, marshalErr)
		if transport != "udp" {
			buf = append(binary.BigEndian.AppendUint16(nil, uint16(len(buf))), buf...)
		}
		_, writeErr := in.Write(buf)
		require.NoError(t, writeErr)
	}

	// The first matching packet starts in the middle of a PES, without a PSM or a keyframe.
	first := &rtp.Packet{
		Version: 2, PayloadType: 96, SSRC: 1234, SequenceNumber: 65533,
		Timestamp: 0xffffe000, Payload: []byte{0x92, 0xed, 0x10},
	}
	send(first)
	first.PayloadType, first.SSRC = 103, 5678
	send(first)
	first.SSRC = 1234
	send(first)
	require.Eventually(t, func() bool {
		path, getErr := pm.APIPathsGet(req.Stream)
		return getErr == nil && path.Online && path.InboundBytes > 0
	}, 3*time.Second, 10*time.Millisecond)
	path, err := pm.APIPathsGet(req.Stream)
	require.NoError(t, err)
	require.Len(t, path.Tracks2, 1)
	require.Equal(t, "MPEG-PS", string(path.Tracks2[0].Codec))
	require.True(t, path.Source.GB28181.Passthrough)
	require.Equal(t, uint64(1), path.Source.GB28181.InboundRTPPackets)

	udp, err := net.ListenPacket("udp", "127.0.0.1:0")
	require.NoError(t, err)
	defer udp.Close()
	udpReq := defs.APIGB28181SendOpen{
		Stream: req.Stream, RemoteAddr: udp.LocalAddr().String(),
		SSRC: "4567", PayloadType: 110, Multiplex: true,
	}
	for _, onlyVideo := range []bool{false, true} {
		bad := udpReq
		bad.OnlyVideo, bad.OnlyAudio = onlyVideo, !onlyVideo
		_, err = pm.GB28181SendOpen(t.Context(), bad)
		require.ErrorContains(t, err, "passthrough")
	}
	udpSender, err := pm.GB28181SendOpen(t.Context(), udpReq)
	require.NoError(t, err)
	require.True(t, udpSender.Passthrough)

	tcpReq := defs.APIGB28181SendOpen{
		Stream: req.Stream, Transport: "tcp-passive", LocalIP: "127.0.0.1",
		SSRC: "7890", PayloadType: 119,
	}
	if device != nil {
		tcpReq.Transport, tcpReq.RemoteAddr = "tcp-active", device.Addr().String()
	}
	tcpSender, err := pm.GB28181SendOpen(t.Context(), tcpReq)
	require.NoError(t, err)
	require.True(t, tcpSender.Passthrough)
	var tcp net.Conn
	if device != nil {
		tcp, err = device.Accept()
	} else {
		tcp, err = net.DialTimeout("tcp", tcpSender.LocalAddr, time.Second)
	}
	require.NoError(t, err)
	defer tcp.Close()

	u, err := base.ParseURL("rtsp://127.0.0.1:18584/" + req.Stream)
	require.NoError(t, err)
	c := &gortsplib.Client{Scheme: u.Scheme, Host: u.Host, Protocol: new(gortsplib.ProtocolTCP)}
	require.NoError(t, c.Start())
	defer c.Close()
	desc, _, err := c.Describe(u)
	require.NoError(t, err)
	require.Len(t, desc.Medias, 1)
	forma := desc.Medias[0].Formats[0]
	require.Equal(t, "PS/90000", forma.RTPMap())
	require.Equal(t, req.PayloadType, forma.PayloadType())
	require.NoError(t, c.SetupAll(desc.BaseURL, desc.Medias))
	rtsp := make(chan *rtp.Packet, 16)
	c.OnPacketRTPAny(func(_ *description.Media, _ format.Format, pkt *rtp.Packet) { rtsp <- pkt.Clone() })
	_, err = c.Play(nil)
	require.NoError(t, err)

	// Open can return before the asynchronous reader is attached, especially for passive TCP.
	require.Eventually(t, func() bool {
		pm.gbSendersMu.Lock()
		defer pm.gbSendersMu.Unlock()
		for _, sender := range pm.gbSenders {
			sender.mu.RLock()
			ready := sender.reader != nil
			sender.mu.RUnlock()
			if !ready {
				return false
			}
		}
		return len(pm.gbSenders) == 2
	}, 3*time.Second, 10*time.Millisecond)

	// Synthetic PS with SVAC stream_type, opaque video bytes and a separate audio PES.
	ps := gbPack()
	ps[26] = 0x80
	copy(ps[50:], []byte{0xcb, 0xae, 0xd2})
	// Put an oversized video PES across the sequence wrap. The RTP header
	// with the CSRC and extension occupies 24 bytes, then 16 on continuations.
	large := append(bytes.Clone(ps[:53]), bytes.Repeat([]byte{0x5a}, 3000)...)
	large = append(large, ps[53:]...)
	binary.BigEndian.PutUint16(large[42:], 3009)
	fragments := [][]byte{large[:3], large[3:3053], large[3053:], ps}
	packets := make([]*rtp.Packet, len(fragments))
	for i, fragment := range fragments {
		pkt := &rtp.Packet{
			Version: 2, PayloadType: 103, SSRC: 1234, SequenceNumber: 65534 + uint16(i),
			Timestamp: 0xfffff800, Marker: i >= 2, Payload: fragment, CSRC: []uint32{57},
		}
		if i == 3 {
			pkt.Timestamp += 3600
			pkt.Padding, pkt.Header.PaddingSize = true, 4
		}
		require.NoError(t, pkt.SetExtension(1, []byte{byte(i), 23}))
		packets[i] = pkt
	}
	order := []int{0, 1, 2, 3}
	if transport == "udp" {
		order[1], order[2] = 2, 1
	}
	for _, i := range order {
		send(packets[i])
	}

	require.NoError(t, udp.SetReadDeadline(time.Now().Add(3*time.Second)))
	require.NoError(t, tcp.SetReadDeadline(time.Now().Add(3*time.Second)))
	buf := make([]byte, 4096)
	checkTCP := func(pkt *rtp.Packet) {
		t.Helper()
		_, readErr := io.ReadFull(tcp, buf[:2])
		require.NoError(t, readErr)
		n := int(binary.BigEndian.Uint16(buf[:2]))
		require.LessOrEqual(t, n, len(buf))
		_, readErr = io.ReadFull(tcp, buf[:n])
		require.NoError(t, readErr)
		checkGBPacket(t, pkt, buf[:n], 7890, 119)
	}
	for _, pkt := range packets {
		checkTCP(pkt)
	}

	want := make([]*rtp.Packet, 1, len(packets)+2)
	want[0] = packets[0]
	oversized := packets[1]
	for i, payload := range [][]byte{oversized.Payload[:1428], oversized.Payload[1428:2864], oversized.Payload[2864:]} {
		part := oversized.Clone()
		part.Payload = payload
		part.SequenceNumber += uint16(i)
		if i != 0 {
			part.ClearExtensions()
		}
		want = append(want, part)
	}
	for _, pkt := range packets[2:] {
		shifted := pkt.Clone()
		shifted.SequenceNumber += 2
		want = append(want, shifted)
	}
	checkLimited := func(pkt *rtp.Packet) {
		t.Helper()
		n, _, readErr := udp.ReadFrom(buf)
		require.NoError(t, readErr)
		checkGBPacket(t, pkt, buf[:n], 4567, 110)
		select {
		case out := <-rtsp:
			raw, marshalErr := out.Marshal()
			require.NoError(t, marshalErr)
			checkGBPacket(t, pkt, raw, out.SSRC, req.PayloadType)
		case <-time.After(3 * time.Second):
			t.Fatal("missing PS packet over RTSP")
		}
	}
	for _, pkt := range want {
		checkLimited(pkt)
	}
	path, err = pm.APIPathsGet(req.Stream)
	require.NoError(t, err)
	require.Zero(t, path.InboundFramesInError)
	require.Zero(t, path.Source.GB28181.DecodeErrors)
	require.Zero(t, path.Source.GB28181.InboundRTPPacketsLost)
	require.Equal(t, uint64(len(packets)+1), path.Source.GB28181.InboundRTPPackets)
	require.Equal(t, uint64(2), path.InboundVideoFrames)
	require.Equal(t, path.Source.GB28181.InboundBytes, path.InboundBytes)
	for id, extra := range map[string]uint64{udpSender.ID: 2, tcpSender.ID: 0} {
		require.Eventually(t, func() bool {
			sender, getErr := pm.GB28181SendGet(t.Context(), id)
			return getErr == nil && sender.OutboundRTPPackets == uint64(len(packets))+extra &&
				sender.ExtraRTPPackets == extra && sender.OversizedRTPPacketsDropped == 0 &&
				sender.OutboundFramesDiscarded == 0
		}, time.Second, 10*time.Millisecond)
	}

	if transport != "udp" {
		// TCP passthrough preserves copies even when the demuxer would skip them.
		send(packets[3])
		checkTCP(packets[3])
		checkLimited(want[len(want)-1])
	}

	// An indivisible RTP header fills the entire UDP budget. TCP must
	// continue to receive it and the other outputs must recover on their own.
	bad := &rtp.Packet{
		Version: 2, PayloadType: 103, SSRC: 1234, SequenceNumber: 2, Timestamp: 8108,
		Extension: true, ExtensionProfile: 0xabac, Payload: ps,
	}
	require.NoError(t, bad.SetExtension(0, make([]byte, 1436)))
	next := &rtp.Packet{
		Version: 2, PayloadType: 103, SSRC: 1234, SequenceNumber: 3, Timestamp: 11708,
		Marker: true, Payload: ps,
	}
	send(bad)
	send(next)
	checkTCP(bad)
	checkTCP(next)
	shifted := next.Clone()
	shifted.SequenceNumber += 2
	checkLimited(shifted)
	path, err = pm.APIPathsGet(req.Stream)
	require.NoError(t, err)
	require.Equal(t, uint64(1), path.InboundFramesInError)
	for id, drops := range map[string]uint64{udpSender.ID: 1, tcpSender.ID: 0} {
		sender, getErr := pm.GB28181SendGet(t.Context(), id)
		require.NoError(t, getErr)
		require.Equal(t, drops, sender.OversizedRTPPacketsDropped)
	}
}

func checkGBPacket(t *testing.T, pkt *rtp.Packet, raw []byte, ssrc uint32, pt uint8) {
	t.Helper()
	expected := *pkt
	expected.SSRC, expected.PayloadType = ssrc, pt
	b, err := expected.Marshal()
	require.NoError(t, err)
	require.Equal(t, b, raw)
}

func TestGB28181PassthroughFormat(t *testing.T) {
	for _, rtpMap := range []string{"ps/90000", "SVAC/90000", "PS/8000", "other/90000"} {
		f := &format.Generic{PayloadTyp: 96, RTPMa: rtpMap}
		require.NoError(t, f.Init())
		media := &description.Media{Type: description.MediaTypeVideo, Formats: []format.Format{f}}
		desc := &description.Session{Medias: []*description.Media{media}}
		sel, err := selectGBSenderTracks(desc, false, false)
		if rtpMap == "ps/90000" {
			require.NoError(t, err)
			require.Same(t, f, sel.ps)
			desc.Medias = append(desc.Medias, media)
			_, err = selectGBSenderTracks(desc, false, false)
		}
		require.ErrorContains(t, err, "no GB28181-compatible tracks")
	}
}
