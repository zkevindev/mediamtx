package core

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestDashboardConfig(t *testing.T) {
	const original = `# dashboard test
rtsp: false
rtmp: false
hls: false
webrtc: false
moq: false
srt: false
dashboard: true
dashboardAddress: 127.0.0.1:18084
dashboardConfigWrite: true
authInternalUsers:
  - user: admin
    pass: 'private-key' # preserve this
    permissions: [{action: api}, {action: dashboardConfig}]
  - user: viewer
    pass: private-key
    permissions: [{action: api}]
logLevel: info
paths:
  camera:
    source: rtsp://a:private-key@localhost/test
    sourceOnDemand: true
`
	p, ok := newInstance(t, original)
	require.True(t, ok)
	defer p.Close()
	client := &http.Client{Timeout: 5 * time.Second}
	type result struct {
		YAML, Version, Job, Error, Runtime string
		Backups                            []string
		Writable, Diverged                 bool
	}
	call := func(user, job string, cmd map[string]string, status int) result {
		t.Helper()
		method := http.MethodGet
		var body io.Reader
		if cmd != nil {
			method = http.MethodPost
			payload, err := json.Marshal(cmd)
			require.NoError(t, err)
			body = bytes.NewReader(payload)
		}
		req, err := http.NewRequest(method, "http://127.0.0.1:18084/config?job="+job, body)
		require.NoError(t, err)
		req.SetBasicAuth(user, "private-key")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-MediaMTX-Config", "1")
		var data []byte
		var code int
		do := func() bool {
			resp, requestErr := client.Do(req)
			if requestErr != nil {
				err = requestErr
				return false
			}
			defer resp.Body.Close()
			code = resp.StatusCode
			data, err = io.ReadAll(resp.Body)
			// A request canceled by listener shutdown can return an empty
			// 200 response. A read is complete only once it has a body.
			if method == http.MethodGet && code == http.StatusOK {
				return err == nil && len(data) != 0
			}
			return true
		}
		// A reload can restart the listener even after a receipt was read.
		// Only retry reads. Never replay a command.
		if method == http.MethodGet {
			require.Eventually(t, do, 3*time.Second, 20*time.Millisecond)
		} else {
			do()
		}
		require.NoError(t, err)
		require.NotContains(t, string(data), "private-key")
		require.Equal(t, status, code, string(data))
		var res result
		if len(data) > 0 {
			require.NoError(t, json.Unmarshal(data, &res))
		}
		return res
	}
	get := func() result { return call("admin", "", nil, 200) }
	disk := func() string { b, err := os.ReadFile(p.confPath); require.NoError(t, err); return string(b) }
	view := call("viewer", "", nil, 200)
	require.False(t, view.Writable)
	require.NotContains(t, view.YAML, "preserve this")
	first := get()
	require.True(t, first.Writable)
	require.False(t, first.Diverged)
	require.Contains(t, first.YAML, "<redacted> # preserve this")
	require.Contains(t, first.Runtime, "logLevel: info")
	draft := strings.Replace(first.YAML, "logLevel: info", "logLevel: warn", 1)
	cmd := map[string]string{"action": "validate", "yaml": draft, "version": first.Version}
	call("viewer", "", cmd, 403)
	call("admin", "", cmd, 200)
	cmd["yaml"] = draft + "unknownKey: bad\n"
	call("admin", "", cmd, 400)
	cmd["yaml"] = draft
	run := func(action string) string {
		t.Helper()
		cmd["action"] = action
		receipt := call("admin", "", cmd, 202)
		require.NotEmpty(t, receipt.Job)
		return call("admin", receipt.Job, nil, 200).Error
	}
	require.Empty(t, run("apply"))
	require.Equal(t, original, disk())
	temp := get()
	require.True(t, temp.Diverged)
	require.Contains(t, temp.Runtime, "logLevel: warn")
	call("admin", "", cmd, 409)
	cmd["version"] = temp.Version
	require.Empty(t, run("save"))
	require.Equal(t, strings.Replace(original, "logLevel: info", "logLevel: warn", 1), disk())
	saved := get()
	require.Len(t, saved.Backups, 1)
	require.False(t, saved.Diverged)
	cmd = map[string]string{"version": saved.Version, "backup": "../invalid", "action": "restore"}
	call("admin", "", cmd, 400)
	cmd["backup"] = saved.Backups[0]
	require.Empty(t, run("restore"))
	require.Equal(t, original, disk())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer ln.Close()
	cmd = map[string]string{
		"version": get().Version,
		"yaml":    first.YAML + "httpFLV: true\nhttpFLVAddress: " + ln.Addr().String() + "\n",
	}
	require.Contains(t, run("save"), "已回滚")
	require.Equal(t, original, disk())
	require.False(t, get().Diverged)
	cmd = map[string]string{
		"version": get().Version,
		"yaml":    strings.Replace(first.YAML, "dashboardConfigWrite: true", "dashboardConfigWrite: false", 1),
	}
	require.Empty(t, run("apply"))
	require.False(t, get().Writable)
	call("admin", "", cmd, 403)
	require.Equal(t, original, disk())
	results := map[string]bool{}
	for _, op := range p.stats.Snapshot().Operations {
		if op.Success > 0 {
			results[op.Action] = true
		}
		if op.Failure > 0 {
			results[op.Action+"Failure"] = true
		}
	}
	for _, name := range []string{
		"save", "restore", "backup", "reload", "apply", "saveFailure", "restoreFailure", "reloadFailure",
	} {
		require.True(t, results[name], name)
	}
}
