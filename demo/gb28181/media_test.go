package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestPassthroughParameters(t *testing.T) {
	p := &platform{}
	for _, tc := range []struct {
		query         string
		downloadSpeed int
		status        int
	}{
		{"passthrough=true", 0, http.StatusNotFound}, // passes validation, device is offline
		{"passthrough=false", 1, http.StatusNotFound},
		{"passthrough=true", 1, http.StatusBadRequest},
		{"passthrough=bad", 0, http.StatusBadRequest},
		{"passthrough=false&passthrough=true", 0, http.StatusBadRequest},
	} {
		r := httptest.NewRequest(http.MethodPost, "/?"+tc.query, nil)
		r.SetPathValue("device", "34020000001110000001")
		r.SetPathValue("channel", "34020000001320000001")
		w := httptest.NewRecorder()
		p.openCall(w, r, nil, tc.downloadSpeed)
		if w.Code != tc.status {
			t.Errorf("%s (download=%d): got %d, expected %d", tc.query, tc.downloadSpeed, w.Code, tc.status)
		}
	}
}

func TestRetryPlaybackClose(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Stream, ID string }
		if r.URL.Path != "/v3/gb28181/close" || json.NewDecoder(r.Body).Decode(&req) != nil ||
			req.Stream != "gb-playback/cam/1" || req.ID != "original" {
			t.Errorf("unexpected request %s %+v", r.URL.Path, req)
		}
		if attempts.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		// Another receiver has since taken over this path.
		w.WriteHeader(http.StatusConflict)
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := &call{callInfo: callInfo{Path: "gb-playback/cam/1"}, sessionID: "original", cancelKeepAlive: cancel}
	p := platform{config: config{api: srv.URL}, calls: map[string]*call{c.Path: c}}
	if err := p.stop(c, false); err == nil || ctx.Err() == nil || p.calls[c.Path] != c {
		t.Fatal("failed close must cancel keepalives and retain the receiver ID for retry")
	}
	p.reconcileMedia(t.Context())
	if p.calls[c.Path] != nil || attempts.Load() != 2 {
		t.Fatal("a stale receiver must not block the next playback")
	}
	replacement := &call{callInfo: c.callInfo, sessionID: "replacement"}
	p.calls[c.Path] = replacement
	if err := p.stop(c, true); err != nil || p.calls[c.Path] != replacement || attempts.Load() != 2 {
		t.Fatal("a late stop affected the replacement")
	}
}
