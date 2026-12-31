package core

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/conf"
	"github.com/bluenviron/mediamtx/internal/defs"
)

const gbTestConf = `rtsp: false
rtmp: false
hls: false
webrtc: false
srt: false
moq: false
`

func TestGB28181SessionAPI(t *testing.T) {
	p, ok := newInstance(t, gbTestConf+"api: true\napiAddress: 127.0.0.1:19973\npaths:\n  fixed:\n  all_others:\n")
	require.True(t, ok)
	defer p.Close()
	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	const base = "http://127.0.0.1:19973/v3/gb28181/"
	checkStatus := func(path, body string, code int) {
		t.Helper()
		method := http.MethodPost
		if body == "" {
			method = http.MethodGet
		}
		req, err := http.NewRequest(method, base+path, strings.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		res, err := client.Do(req)
		require.NoError(t, err)
		defer res.Body.Close()
		require.Equal(t, code, res.StatusCode)
	}
	for _, body := range []string{
		`{}`, `{"stream":"all_others"}`, `{"stream":"~.*"}`, `{"stream":"../a"}`,
		`{"stream":"cam","ssrc":"4294967296"}`, `{"stream":"cam","port":65536}`,
		`{"stream":"cam","transport":"tcp-active","multiplex":true,"remoteAddr":"127.0.0.1:30000"}`,
		`{"stream":"cam","passthrough":true,"record":true}`,
		`{"stream":"cam","payloadType":95}`, `{"stream":"cam","payloadType":128}`,
		`{"stream":"cam","ip":"invalid"}`, `{"stream":"cam","typo":true}`,
	} {
		checkStatus("open", body, http.StatusBadRequest)
	}
	checkStatus("open", `{"stream":"fixed"}`, http.StatusConflict)
	checkStatus("close", `{"stream":"fixed"}`, http.StatusNotFound)
	checkStatus("get/gb/cam", "", http.StatusNotFound)
	var first, second struct {
		Code int
		Data defs.APIGB28181Session
	}
	req := defs.APIGB28181Open{Stream: "gb/cam", IP: "127.0.0.1", Multiplex: true, SSRC: "0100000001"}
	httpRequest(t, client, http.MethodPost, base+"open", req, &first)
	require.Zero(t, first.Code)
	require.NotEmpty(t, first.Data.ID)
	require.Equal(t, req.SSRC, first.Data.SSRC)
	require.Positive(t, first.Data.Port)
	require.True(t, first.Data.Listening)
	require.False(t, first.Data.Online)
	require.False(t, first.Data.Record)
	require.False(t, first.Data.Passthrough)
	require.Equal(t, uint8(96), first.Data.PayloadType)
	checkStatus("open", `{"stream":"gb/cam","ip":"127.0.0.1","multiplex":true,"ssrc":"0100000001","passthrough":true}`,
		http.StatusConflict)
	checkStatus("open", `{"stream":"gb/cam","ip":"127.0.0.1","multiplex":true,"ssrc":"0100000001","payloadType":97}`,
		http.StatusConflict)
	checkStatus("open", `{"stream":"gb/cam","ip":"127.0.0.1","multiplex":true,"ssrc":"0100000001","record":true}`,
		http.StatusConflict)
	checkStatus("keepalive", `{"stream":"gb/cam"}`, http.StatusBadRequest)
	checkStatus("keepalive", `{"stream":"fixed","id":"test"}`, http.StatusNotFound)
	checkStatus("keepalive", `{"stream":"gb/cam","id":"stale"}`, http.StatusConflict)
	checkStatus("keepalive", `{"stream":"gb/cam","id":"`+first.Data.ID+`"}`, http.StatusOK)
	require.NotContains(t, p.apiConfigSnapshot().Paths, req.Stream)
	req.PayloadType = 96 // Explicit and implicit defaults are the same request.
	httpRequest(t, client, http.MethodPost, base+"open", req, &second)
	require.Equal(t, first.Data.ID, second.Data.ID)
	checkStatus("open", `{"stream":"gb/cam","ssrc":"2"}`, http.StatusConflict)
	checkStatus("open", `{"stream":"gb/other","ip":"127.0.0.1","ssrc":"100000001","multiplex":true}`, http.StatusConflict)
	checkStatus("get/gb/other", "", http.StatusNotFound)
	var list struct{ Data []defs.APIGB28181Session }
	httpRequest(t, client, http.MethodGet, base+"list", nil, &list)
	require.Equal(t, []defs.APIGB28181Session{first.Data}, list.Data)
	req.Stream = "gb/other"
	req.Record = true
	req.SSRC = ""
	httpRequest(t, client, http.MethodPost, base+"open", req, &second)
	require.Equal(t, first.Data.Port, second.Data.Port)
	require.True(t, second.Data.Record)
	require.False(t, p.apiConfigSnapshot().PathDefaults.Record)
	require.Regexp(t, `^0[0-9]{9}$`, second.Data.SSRC)
	require.NotEqual(t, first.Data.SSRC, second.Data.SSRC)
	update := func(id, ssrc string, status int) {
		checkStatus("update", fmt.Sprintf(`{"stream":"gb/cam","id":"%s","ssrc":"%s"}`, id, ssrc), status)
	}
	update("stale", "42", 409)
	update(first.Data.ID, "0", 400)
	update(first.Data.ID, second.Data.SSRC, 409)
	update(first.Data.ID, "42", 200)
	conn, err := net.Dial("udp", first.Data.LocalAddr)
	require.NoError(t, err)
	defer conn.Close()
	for _, value := range []uint32{100000001, 42} {
		pkt := rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 96, SSRC: value}, Payload: []byte{1}}
		raw, e := pkt.Marshal()
		require.NoError(t, e)
		_, e = conn.Write(raw)
		require.NoError(t, e)
	}
	require.Eventually(t, func() bool {
		var res struct{ Data defs.APIGB28181Session }
		httpRequest(t, client, http.MethodGet, base+"get/gb/cam", nil, &res)
		return res.Data.SSRC == "0000000042" && res.Data.ID == first.Data.ID &&
			res.Data.Port == first.Data.Port && res.Data.InboundRTPPackets == 1
	}, time.Second, 10*time.Millisecond)
	update(first.Data.ID, "42", 200)
	update(first.Data.ID, "43", 409)
	checkStatus("close", `{"stream":"gb/cam","id":"stale"}`, http.StatusConflict)
	checkStatus("close", `{"stream":"gb/cam"}`, http.StatusOK)
	checkStatus("get/gb/cam", "", http.StatusNotFound)
	var other struct{ Data defs.APIGB28181Session }
	httpRequest(t, client, http.MethodGet, base+"get/gb/other", nil, &other)
	require.Equal(t, second.Data.ID, other.Data.ID)
	closeReq := defs.APIGB28181Close{Stream: req.Stream, ID: second.Data.ID}
	httpRequest(t, client, http.MethodPost, base+"close", closeReq, nil)
	socket, err := net.ListenPacket("udp", second.Data.LocalAddr)
	require.NoError(t, err)
	socket.Close()
}

func TestGB28181KeepAlive(t *testing.T) {
	p, ok := newInstance(t, gbTestConf+"readTimeout: 1s\npaths: {}\n")
	require.True(t, ok)
	defer p.Close()
	pm := p.pathManager

	for _, tc := range []struct {
		network string
		shared  bool
	}{
		{"tcp", false}, {"tcp", true}, {"udp", false}, {"udp", true}, {"tcp-active", false},
	} {
		t.Run(fmt.Sprintf("%s/multiplex=%t", tc.network, tc.shared), func(t *testing.T) {
			req := defs.APIGB28181Open{
				Stream: "cam", IP: "127.0.0.1", SSRC: "1", Transport: tc.network, Timeout: 1, Multiplex: tc.shared,
			}
			var device net.Listener
			if tc.network == "tcp-active" {
				ln, e := net.Listen("tcp", "127.0.0.1:0")
				require.NoError(t, e)
				defer ln.Close()
				device = ln
				req.IP, req.RemoteAddr = "", ln.Addr().String()
			}
			item, err := pm.GB28181Open(t.Context(), req)
			require.NoError(t, err)
			var conn net.Conn
			if device != nil {
				conn, err = device.Accept()
			} else {
				conn, err = net.Dial(tc.network, item.LocalAddr)
			}
			require.NoError(t, err)
			defer conn.Close()
			send := func(ssrc uint32, seq uint16) {
				t.Helper()
				data, e := (&rtp.Packet{
					Version: 2, PayloadType: 96, SSRC: ssrc, Marker: true, SequenceNumber: seq,
					Payload: gbPack(),
				}).Marshal()
				require.NoError(t, e)
				if tc.network != "udp" {
					data = append(binary.BigEndian.AppendUint16(nil, uint16(len(data))), data...)
				}
				_, e = conn.Write(data)
				require.NoError(t, e)
			}
			if tc.shared {
				req.Stream, req.SSRC = "other", "2"
				other, e := pm.GB28181Open(t.Context(), req)
				require.NoError(t, e)
				require.Equal(t, item.Port, other.Port)
				send(2, 1)
			}
			send(1, 1)
			received := func() uint64 {
				info, e := pm.APIStaticSourcesGet("cam")
				if e != nil || info.TypeSpecific == nil {
					return 0
				}
				return info.TypeSpecific.(*defs.APIStaticSourceTypeSpecificGB28181).InboundRTPPackets
			}
			require.Eventually(t, func() bool { return received() == 1 }, time.Second, 10*time.Millisecond)
			for range 4 {
				time.Sleep(350 * time.Millisecond)
				require.NoError(t, pm.GB28181KeepAlive(t.Context(), defs.APIGB28181KeepAlive{
					Stream: item.Stream, ID: item.ID,
				}))
			}
			list, err := pm.GB28181List(t.Context(), "")
			require.NoError(t, err)
			require.Len(t, list, 1)
			require.Equal(t, item.ID, list[0].ID)
			require.True(t, list[0].Online)
			require.Equal(t, uint64(1), received())
			require.Equal(t, uint64(1), list[0].InboundRTPPackets)
			send(1, 2)
			require.Eventually(t, func() bool { return received() == 2 }, time.Second, 10*time.Millisecond)
			require.Eventually(t, func() bool {
				_, e := pm.GB28181List(t.Context(), item.Stream)
				return e != nil
			}, 2*time.Second, 25*time.Millisecond)
		})
	}
}

func TestGB28181PortRange(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer occupied.Close()
	port := occupied.Addr().(*net.TCPAddr).Port
	p, ok := newInstance(t, gbTestConf+fmt.Sprintf("gb28181PortRange: '%d-%d'\npaths: {}\n", port, port))
	require.True(t, ok)
	defer p.Close()
	pm := p.pathManager
	req := defs.APIGB28181Open{Stream: "cam", IP: "127.0.0.1", Transport: "tcp"}
	_, err = pm.GB28181Open(t.Context(), req)
	require.ErrorIs(t, err, defs.ErrGB28181Conflict)
	_, err = pm.APIPathsGet(req.Stream)
	require.ErrorIs(t, err, conf.ErrPathNotFound)
	require.NoError(t, occupied.Close())
	item, err := pm.GB28181Open(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, port, int(item.Port))
	require.Equal(t, "tcp-passive", item.Transport)
	require.NoError(t, pm.GB28181Close(t.Context(), defs.APIGB28181Close{Stream: req.Stream}))
	req.Port = item.Port
	next, err := pm.GB28181Open(t.Context(), req)
	require.NoError(t, err)
	require.NotEqual(t, item.ID, next.ID)
	err = pm.GB28181Close(t.Context(), defs.APIGB28181Close{Stream: req.Stream, ID: item.ID})
	require.ErrorIs(t, err, defs.ErrGB28181Conflict)
}

func TestGB28181ActiveAPI(t *testing.T) {
	device, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer device.Close()
	p, ok := newInstance(t, gbTestConf+"paths: {}\n")
	require.True(t, ok)
	defer p.Close()
	pm := p.pathManager
	req := defs.APIGB28181Open{Stream: "gb/active", Transport: "tcp-active", RemoteAddr: device.Addr().String()}
	item, err := pm.GB28181Open(t.Context(), req)
	require.NoError(t, err)
	require.False(t, item.Listening)
	require.Equal(t, req.RemoteAddr, item.RemoteAddr)
	conn, err := device.Accept()
	require.NoError(t, err)
	require.Equal(t, conn.RemoteAddr().String(), item.LocalAddr)
	conn.Close()
	require.Eventually(t, func() bool {
		_, e := pm.APIPathsGet(req.Stream)
		return e != nil
	}, 2*time.Second, 25*time.Millisecond)
}

func TestGB28181ConcurrentOpen(t *testing.T) {
	p, ok := newInstance(t, gbTestConf+"paths: {}\n")
	require.True(t, ok)
	defer p.Close()
	pm := p.pathManager
	req := defs.APIGB28181Open{Stream: "test", IP: "127.0.0.1"}
	var wg sync.WaitGroup
	var ids [12]string
	for i := range ids {
		wg.Go(func() {
			item, err := pm.GB28181Open(t.Context(), req)
			if err != nil {
				t.Error(err)
				return
			}
			ids[i] = item.ID
		})
	}
	wg.Wait()
	require.NotEmpty(t, ids[0])
	for _, id := range ids {
		require.Equal(t, ids[0], id)
	}
	var pc conf.OptionalPath
	require.NoError(t, json.Unmarshal([]byte(`{}`), &pc))
	require.NoError(t, p.APIConfigPathsAdd(t.Context(), "unrelated", pc))
	list, err := pm.GB28181List(t.Context(), req.Stream)
	require.NoError(t, err)
	require.Equal(t, ids[0], list[0].ID)
	require.NoError(t, p.APIConfigPathsAdd(t.Context(), req.Stream, pc))
	require.ErrorIs(t, pm.GB28181Close(t.Context(), defs.APIGB28181Close{Stream: req.Stream}), conf.ErrPathNotFound)
	_, err = pm.APIPathsGet(req.Stream)
	require.NoError(t, err)
}

func TestGB28181IdleTimeout(t *testing.T) {
	p, ok := newInstance(t, gbTestConf+"paths: {}\n")
	require.True(t, ok)
	defer p.Close()
	pm := p.pathManager
	req := defs.APIGB28181Open{Stream: "test", IP: "127.0.0.1", Timeout: 1}
	item, err := pm.GB28181Open(t.Context(), req)
	require.NoError(t, err)
	conn, err := net.Dial("udp", item.LocalAddr)
	require.NoError(t, err)
	defer conn.Close()
	ssrc, err := strconv.ParseUint(item.SSRC, 10, 32)
	require.NoError(t, err)
	for seq := range 6 {
		header := rtp.Header{
			Version: 2, PayloadType: 96, SSRC: uint32(ssrc),
			Marker: true, SequenceNumber: uint16(seq), Timestamp: uint32(seq) * 3600,
		}
		buf, marshalErr := (&rtp.Packet{Header: header, Payload: gbPack()}).Marshal()
		require.NoError(t, marshalErr)
		_, err = conn.Write(buf)
		require.NoError(t, err)
		time.Sleep(220 * time.Millisecond)
	}
	list, err := pm.GB28181List(t.Context(), req.Stream)
	require.NoError(t, err)
	require.True(t, list[0].Online)
	require.Eventually(t, func() bool {
		_, e := pm.APIPathsGet(req.Stream)
		return e != nil
	}, 2*time.Second, 25*time.Millisecond)
}

func TestGB28181ControlAPIPrefix(t *testing.T) {
	p, ok := newInstance(t, gbTestConf+`api: true
apiAddress: 127.0.0.1:19973
authInternalUsers:
  - user: operator
    pass: secret
    permissions: [{action: api}]
paths: {}
`)
	require.True(t, ok)
	defer p.Close()
	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	check := func(path string, authenticated bool, expected int) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, "http://127.0.0.1:19973"+path, nil)
		require.NoError(t, err)
		if authenticated {
			req.SetBasicAuth("operator", "secret")
		}
		res, err := client.Do(req)
		require.NoError(t, err)
		defer res.Body.Close()
		require.Equal(t, expected, res.StatusCode, path)
	}
	for _, route := range []string{"/info", "/stats", "/gb28181/list"} {
		check(defs.ControlAPIPrefix+route, false, http.StatusUnauthorized)
		check(defs.ControlAPIPrefix+route, true, http.StatusOK)
		check("/api/v1"+route, true, http.StatusNotFound)
	}
}
