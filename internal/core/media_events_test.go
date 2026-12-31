package core

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/conf"
	"github.com/bluenviron/mediamtx/internal/defs"
)

func TestMediaWebhookDemandTimeout(t *testing.T) {
	var attempts atomic.Int32
	type delivery struct {
		body      []byte
		signature string
	}
	deliveries := make(chan delivery, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		deliveries <- delivery{body, r.Header.Get("X-MTX-Signature")}
		if attempts.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	p, ok := newInstance(t, gbTestConf+"mediaWebhook: "+server.URL+`
mediaWebhookSecret: test-secret
mediaDemandPrefix: gb/
paths:
  ~^gb/.*$:
    runOnDemandStartTimeout: 800ms
`)
	require.True(t, ok)
	defer p.Close()
	require.Equal(t, conf.RedactedCredential, p.APIConfigRedactedSnapshot().MediaWebhookSecret)
	req := defs.PathAccessRequest{Name: "gb/camera", SkipAuth: true}
	_, err := p.pathManager.Describe(defs.PathDescribeReq{AccessRequest: req})
	require.ErrorAs(t, err, new(*defs.PathNoStreamAvailableError))
	require.Len(t, deliveries, 2)
	first := <-deliveries
	require.Equal(t, first, <-deliveries)
	mac := hmac.New(sha256.New, []byte("test-secret"))
	mac.Write(first.body)
	require.Equal(t, hex.EncodeToString(mac.Sum(nil)), first.signature)
	var event mediaEvent
	require.NoError(t, json.Unmarshal(first.body, &event))
	require.Equal(t, "stream.notFound", event.Event)
	require.NotEmpty(t, event.EventID)
	require.Equal(t, req.Name, event.Stream)
	require.NoError(t, p.pathManager.receiverDo(t.Context(), func() error {
		if p.pathManager.paths[req.Name] != nil || len(p.pathManager.pendingDemand) != 0 {
			t.Error("timeout left a placeholder or pending demand")
		}
		return nil
	}))
}
