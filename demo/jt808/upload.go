package main

import (
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// The FTP destination is set by the operator. Never accept a destination
// from the HTTP caller or include credentials in a response or log.
func uploadDestination(raw string) ([]byte, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "ftp" || net.ParseIP(u.Hostname()).To4() == nil ||
		u.User == nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errInvalid
	}
	port := uint64(21)
	if u.Port() != "" {
		port, err = strconv.ParseUint(u.Port(), 10, 16)
		if err != nil || port == 0 {
			return nil, errInvalid
		}
	}
	password, _ := u.User.Password()
	var body []byte
	for i, field := range []string{u.Hostname(), u.User.Username(), password, u.Path} {
		if len(field) == 0 || len(field) > 255 || strings.IndexFunc(field, func(r rune) bool {
			return r < 32 || r > 126
		}) >= 0 {
			return nil, errInvalid
		}
		body = append(body, byte(len(field)))
		body = append(body, field...)
		if i == 0 {
			body = be.AppendUint16(body, uint16(port))
		}
	}
	return body, nil
}

func uploadRequest(dst []byte, ch byte, q url.Values) ([]byte, error) {
	start, e1 := parseTime(q.Get("start"))
	end, e2 := parseTime(q.Get("end"))
	if e1 != nil || e2 != nil || !end.After(start) {
		return nil, errInvalid
	}
	stream := byte(0)
	if q.Has("streamType") {
		v, err := streamType(q.Get("streamType"))
		if err != nil {
			return nil, err
		}
		stream = v + 1 // stored resources use 1/2 for main/sub
	}
	body := append([]byte(nil), dst...)
	body = append(body, ch)
	body = append(body, bcdTime(start)...)
	body = append(body, bcdTime(end)...)
	body = be.AppendUint64(body, 0)           // no alarm filter
	return append(body, 0, stream, 0, 3), nil // AV, any storage, Wi-Fi or LAN
}

type uploadStatus struct {
	Serial uint16 `json:"serial"`
	State  string `json:"state"`
}

func (s uploadStatus) active() bool {
	switch s.State {
	case "pending", "accepted", "paused", "unknown":
		return true
	}
	return false
}

// The terminal may finish before the general response to 0x9206. A stale
// completion must never change a subsequent upload or release a pending control.
func (t *terminal) uploadComplete(m message) byte {
	if len(m.body) != 3 || m.body[2] > 1 {
		return 2
	}
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	if t.upload.State == "" || be.Uint16(m.body) != t.upload.Serial {
		return 1
	}
	if t.upload.active() {
		t.upload.State = "reportedSuccess"
		if m.body[2] != 0 {
			t.upload.State = "reportedFailure"
		}
		if q := t.wait; q != nil && q.id == 0x9206 && q.serial == t.upload.Serial {
			t.wait = nil
			q.reply <- m
		}
	}
	return 0
}

func (t *terminal) uploads(w http.ResponseWriter, r *http.Request) {
	t.writeMu.Lock()
	current := t.upload
	t.writeMu.Unlock()
	if r.Method == http.MethodGet {
		if current.State == "" {
			http.Error(w, "no upload", 404)
			return
		}
		writeJSON(w, current)
		return
	}
	var id uint16
	var body []byte
	var next string
	if action := r.PathValue("action"); action == "" {
		if len(t.p.ftp) == 0 || t.p.uploadSIM != t.info.SIM {
			http.Error(w, "upload disabled for this terminal", 403)
			return
		}
		if current.active() {
			http.Error(w, "upload in progress", 409)
			return
		}
		ch, err := parseChannel(r.PathValue("channel"))
		if err != nil {
			http.Error(w, "invalid channel", 400)
			return
		}
		body, err = uploadRequest(t.p.ftp, ch, r.URL.Query())
		if err != nil {
			http.Error(w, "invalid time range or stream type", 400)
			return
		}
		id, next = 0x9206, "accepted"
	} else {
		serial, err := strconv.ParseUint(r.PathValue("serial"), 10, 16)
		if err != nil || uint16(serial) != current.Serial || !current.active() {
			http.Error(w, "no matching active upload", 409)
			return
		}
		id = 0x9207
		body = be.AppendUint16(nil, current.Serial)
		switch action {
		case "pause":
			body, next = append(body, 0), "paused"
		case "resume":
			body, next = append(body, 1), "accepted"
		case "cancel":
			body, next = append(body, 2), "cancelled"
		default:
			http.Error(w, "invalid action", 400)
			return
		}
	}
	_, err := t.command(r.Context(), id, body)
	t.writeMu.Lock()
	if t.upload.active() {
		if err == nil {
			t.upload.State = next
		} else if id == 0x9206 {
			t.upload.State = "unknown"
		}
	}
	current = t.upload
	t.writeMu.Unlock()
	if err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	writeJSON(w, current)
}
