package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"mime"
	"net/http"

	"github.com/bluenviron/mediamtx/internal/conf"
	"github.com/bluenviron/mediamtx/internal/conf/jsonwrapper"
	"github.com/bluenviron/mediamtx/internal/defs"
)

func (s *Server) serveGB28181(w http.ResponseWriter, r *http.Request, admin bool) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !admin || r.Header.Get("X-MediaMTX-GB28181") != "1" {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); kind != "application/json" {
		w.WriteHeader(http.StatusUnsupportedMediaType)
		return
	}

	body := http.MaxBytesReader(w, r.Body, 16<<10)
	var item *defs.APIGB28181Session
	var err error
	if r.URL.Path == "/gb28181/open" {
		var req defs.APIGB28181Open
		if err = jsonwrapper.Decode(body, &req); err == nil {
			item, err = s.GB28181.GB28181Open(r.Context(), req)
		}
	} else {
		var req defs.APIGB28181Close
		if err = jsonwrapper.Decode(body, &req); err == nil {
			// A stale dashboard must never close a replacement session.
			if req.ID == "" {
				http.Error(w, "missing session ID", http.StatusBadRequest)
				return
			}
			err = s.GB28181.GB28181Close(r.Context(), req)
		}
	}
	if err != nil {
		status := http.StatusBadRequest
		switch {
		case errors.Is(err, defs.ErrGB28181Conflict):
			status = http.StatusConflict
		case errors.Is(err, conf.ErrPathNotFound):
			status = http.StatusNotFound
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			status = http.StatusServiceUnavailable
		}
		http.Error(w, err.Error(), status)
		return
	}

	s.stats.mu.Lock()
	s.stats.dirty = true
	s.stats.mu.Unlock()
	if item == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(item)
}
