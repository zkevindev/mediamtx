package core

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/conf"
	"github.com/bluenviron/mediamtx/internal/defs"
	"github.com/bluenviron/mediamtx/internal/protocols/gb28181"
)

func TestHTTPLiveTranscodedStats(t *testing.T) {
	p, ok := newInstance(t, gbTestConf+`httpFLV: true
httpFLVAddress: 127.0.0.1:18081
httpFMP4: true
httpFMP4Address: 127.0.0.1:18084
paths: {}
`)
	require.True(t, ok)
	defer p.Close()

	recv, err := p.pathManager.GB28181Open(t.Context(), defs.APIGB28181Open{
		Stream: "audio", IP: "127.0.0.1", SSRC: "1",
	})
	require.NoError(t, err)
	conn, err := net.Dial("udp", recv.LocalAddr)
	require.NoError(t, err)
	defer conn.Close()
	enc := gb28181.Encoder{AudioType: gb28181.PCMA, SSRC: 1, PayloadType: 96, MaxPayloadSize: 1400}
	packets, err := enc.EncodeAudio(0, make([]byte, 160))
	require.NoError(t, err)
	for _, pkt := range packets {
		b, pktErr := pkt.Marshal()
		require.NoError(t, pktErr)
		_, pktErr = conn.Write(b)
		require.NoError(t, pktErr)
	}
	require.Eventually(t, func() bool {
		path, getErr := p.pathManager.APIPathsGet("audio")
		return getErr == nil && path.Online && len(path.Tracks2) == 1 && path.Tracks2[0].Codec == "G711"
	}, 3*time.Second, 10*time.Millisecond)

	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	flv, err := client.Get("http://127.0.0.1:18081/audio.flv")
	require.NoError(t, err)
	defer flv.Body.Close()
	var header [26]byte
	_, err = io.ReadFull(flv.Body, header[:])
	require.NoError(t, err)
	require.Equal(t, byte(8), header[13])     // audio tag
	require.Equal(t, byte(10), header[24]>>4) // AAC
	mp4, err := client.Get("http://127.0.0.1:18084/audio.mp4")
	require.NoError(t, err)
	defer mp4.Body.Close()
	require.Contains(t, mp4.Header.Get("Content-Type"), "mp4a.40.2")

	require.Eventually(t, func() bool {
		return len(p.stats.Snapshot().Connections) == 2
	}, time.Second, 10*time.Millisecond)
	for _, c := range p.stats.Snapshot().Connections {
		require.Equal(t, []string{"MPEG-4 Audio"}, c.Codecs, c.Type)
	}
}

func TestHTTPFMP4(t *testing.T) {
	p, ok := newInstance(t, `
rtsp: false
rtmp: false
hls: false
webrtc: true
webrtcAddress: 127.0.0.1:0
webrtcLocalUDPAddress: 127.0.0.1:0
moq: false
srt: false
httpFLV: true
httpFLVAddress: 127.0.0.1:0
httpFMP4: true
httpFMP4Address: 127.0.0.1:18084
httpFMP4AllowOrigins: ["https://viewer.example"]
httpLive: true
httpLiveAddress: 127.0.0.1:18085
dashboard: true
dashboardAddress: 127.0.0.1:18086
authInternalUsers:
  - user: viewer
    pass: secret
    permissions:
      - action: read
  - user: admin
    pass: secret
    permissions:
      - action: api
      - action: read
paths:
  live/cam:
    alwaysAvailable: true
    alwaysAvailableTracks:
      - codec: H264
  unsupported:
    alwaysAvailable: true
    alwaysAvailableTracks:
      - codec: Opus
  offline:
`)
	require.True(t, ok)
	defer p.Close()
	const direct = "http://127.0.0.1:18084"
	const live = "http://127.0.0.1:18085"
	const dashboard = "http://127.0.0.1:18086"
	client := &http.Client{Timeout: 12 * time.Second}
	request := func(method, url, user string, status int) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, url, nil)
		require.NoError(t, err)
		if user != "" {
			req.SetBasicAuth(user, "secret")
		}
		if method == http.MethodOptions {
			req.Header.Set("Origin", "https://viewer.example")
		}
		res, err := client.Do(req)
		require.NoError(t, err)
		if res.StatusCode != status {
			res.Body.Close()
		}
		require.Equal(t, status, res.StatusCode, url)
		return res
	}
	check := func(method, url, user string, status int) http.Header {
		t.Helper()
		res := request(method, url, user, status)
		res.Body.Close()
		return res.Header
	}

	for _, url := range []string{direct + "/live/cam.mp4", live + "/fmp4/live/cam.mp4"} {
		preflight := check(http.MethodOptions, url, "", http.StatusNoContent)
		require.Equal(t, "https://viewer.example", preflight.Get("Access-Control-Allow-Origin"))
		check(http.MethodGet, url, "", http.StatusUnauthorized)
		check(http.MethodPost, url, "viewer", http.StatusMethodNotAllowed)
	}
	check(http.MethodGet, direct+"/unsupported.mp4", "viewer", http.StatusUnsupportedMediaType)
	check(http.MethodGet, direct+"/offline.mp4", "viewer", http.StatusNotFound)
	check(http.MethodGet, direct+"/live/cam.flv", "viewer", http.StatusNotFound)
	for _, route := range []string{
		"/status", "/api/v3/config/global/get", "/pprof/", "/hls/live/cam/", "/webrtc/live/cam/publish",
	} {
		check(http.MethodGet, live+route, "admin", http.StatusNotFound)
	}
	check(http.MethodPost, live+"/webrtc/live/cam/whip", "admin", http.StatusNotFound)
	check(http.MethodGet, live+"/webrtc/live/cam/", "viewer", http.StatusOK)
	check(http.MethodGet, dashboard+"/media/fmp4/live/cam.mp4", "", http.StatusUnauthorized)
	res := request(http.MethodGet, dashboard+"/status", "admin", http.StatusOK)
	defer res.Body.Close()
	var data struct {
		Endpoints map[string]string `json:"endpoints"`
	}
	require.NoError(t, json.NewDecoder(res.Body).Decode(&data))
	require.Equal(t, "http://{host}:18085/fmp4", data.Endpoints["HTTP-fMP4"])

	readMP4 := func(url, user string) *http.Response {
		t.Helper()
		stream := request(http.MethodGet, url, user, http.StatusOK)
		require.Contains(t, stream.Header.Get("Content-Type"), "video/mp4")
		header := make([]byte, 8)
		_, err := io.ReadFull(stream.Body, header)
		require.NoError(t, err)
		require.Equal(t, "ftyp", string(header[4:]))
		return stream
	}
	shared := readMP4(live+"/fmp4/live/cam.mp4?x=1", "viewer")
	defer shared.Body.Close()
	list, err := p.pathManager.APIReadersList("live/cam")
	require.NoError(t, err)
	require.Len(t, list.Items, 1)
	require.Equal(t, defs.APIPathReaderTypeHTTPFMP4Conn, list.Items[0].Type)
	preview := readMP4(dashboard+"/media/fmp4/live/cam.mp4", "admin")
	preview.Body.Close()
	flv := request(http.MethodGet, live+"/flv/live/cam.flv", "viewer", http.StatusOK)
	require.Equal(t, "video/x-flv", flv.Header.Get("Content-Type"))
	flv.Body.Close()

	var change conf.OptionalGlobal
	require.NoError(t, json.Unmarshal([]byte(`{"httpLive":false}`), &change))
	require.NoError(t, p.APIConfigGlobalPatch(t.Context(), change))
	_, err = io.Copy(io.Discard, shared.Body)
	require.NoError(t, err)
	// Disabling the unified listener leaves the direct listener available.
	readMP4(direct+"/live/cam.mp4", "viewer").Body.Close()
	require.Eventually(t, func() bool {
		snap := p.stats.Snapshot()
		if len(snap.Outputs) != 4 || len(snap.Connections) != 0 {
			return false
		}
		for _, o := range snap.Outputs {
			if o.Requests != 1 || o.Active != 0 || o.OutboundBytes == 0 {
				return false
			}
		}
		return true
	}, 2*time.Second, 10*time.Millisecond)
}
