package core

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/defs"
)

func TestDashboardGB28181(t *testing.T) {
	p, ok := newInstance(t, gbTestConf+`
dashboard: true
dashboardAddress: 127.0.0.1:18089
authInternalUsers:
  - user: viewer
    pass: secret
    permissions: [{action: api}]
  - user: admin
    pass: secret
    permissions: [{action: api}, {action: dashboardConfig}]
paths:
  fixed:
    source: udp+gb28181://127.0.0.1:0?ssrc=0100000001
  all_others:
`)
	require.True(t, ok)
	defer p.Close()
	require.Nil(t, p.api)
	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	const (
		open       = "/gb28181/open"
		closePath  = "/gb28181/close"
		permission = "X-MediaMTX-Can-Manage-GB28181"
	)
	request := func(user, path string, body any, header, origin string, status int, out any) http.Header {
		t.Helper()
		method := http.MethodGet
		if body != nil {
			method = http.MethodPost
		}
		b, err := json.Marshal(body)
		require.NoError(t, err)
		req, err := http.NewRequest(method, "http://127.0.0.1:18089"+path, bytes.NewReader(b))
		require.NoError(t, err)
		req.SetBasicAuth(user, "secret")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-MediaMTX-GB28181", header)
		req.Header.Set("Origin", origin)
		res, err := client.Do(req)
		require.NoError(t, err)
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		require.NoError(t, err)
		require.Equal(t, status, res.StatusCode, string(data))
		if out != nil {
			require.NoError(t, json.Unmarshal(data, out))
		}
		return res.Header
	}

	var snapshot struct {
		GB28181 []defs.APIGB28181Session `json:"gb28181"`
		Paths   []defs.APIPath           `json:"paths"`
	}
	require.Equal(t, "1", request("admin", "/status", nil, "", "", 200, &snapshot).Get(permission))
	require.Empty(t, snapshot.GB28181)
	require.Len(t, snapshot.Paths, 1)
	require.Equal(t, "fixed", snapshot.Paths[0].Name)
	req := defs.APIGB28181Open{Stream: "gb/cam", IP: "127.0.0.1", Multiplex: true}
	request("viewer", open, req, "1", "", 403, nil)
	request("admin", open, req, "", "", 403, nil)
	request("admin", open, req, "1", "https://example.com", 403, nil)
	request("admin", open, nil, "1", "", 405, nil)
	request("admin", open, map[string]string{"stream": "bad", "extra": "x"}, "1", "", 400, nil)
	request("admin", open, defs.APIGB28181Open{Stream: "fixed"}, "1", "", 409, nil)
	var first, second defs.APIGB28181Session
	request("admin", open, req, "1", "", 200, &first)
	require.Regexp(t, "^0[0-9]{9}$", first.SSRC)
	require.NotEmpty(t, first.ID)
	require.Positive(t, first.Port)
	require.False(t, first.Online)
	require.True(t, first.Listening)
	req.Stream, req.SSRC = "gb/second", "0000000002"
	if first.SSRC == req.SSRC {
		req.SSRC = "0000000003"
	}
	req.PayloadType, req.Passthrough = 106, true
	request("admin", open, req, "1", "", 200, &second)
	require.Equal(t, req.PayloadType, second.PayloadType)
	require.True(t, second.Passthrough)
	require.Equal(t, first.Port, second.Port)
	require.Equal(t, req.SSRC, second.SSRC)
	require.Empty(t, request("viewer", "/status", nil, "", "", 200, &snapshot).Get(permission))
	require.Equal(t, []defs.APIGB28181Session{first, second}, snapshot.GB28181)

	stop := defs.APIGB28181Close{Stream: first.Stream, ID: first.ID}
	request("viewer", closePath, stop, "1", "", 403, nil)
	request("admin", closePath, stop, "", "", 403, nil)
	request("admin", closePath, defs.APIGB28181Close{Stream: first.Stream}, "1", "", 400, nil)
	request("admin", closePath, defs.APIGB28181Close{Stream: first.Stream, ID: second.ID}, "1", "", 409, nil)
	request("admin", closePath, defs.APIGB28181Close{Stream: "fixed", ID: first.ID}, "1", "", 404, nil)
	request("admin", closePath, stop, "1", "", 204, nil)
	request("admin", "/status", nil, "", "", 200, &snapshot)
	require.Equal(t, []defs.APIGB28181Session{second}, snapshot.GB28181)
	stop.Stream, stop.ID = second.Stream, second.ID
	request("admin", closePath, stop, "1", "", 204, nil)
	socket, err := net.ListenPacket("udp", first.LocalAddr)
	require.NoError(t, err)
	socket.Close()
	request("admin", "/status", nil, "", "", 200, &snapshot)
	require.Empty(t, snapshot.GB28181)
	require.Len(t, snapshot.Paths, 1)
	require.Equal(t, "fixed", snapshot.Paths[0].Name)
}
