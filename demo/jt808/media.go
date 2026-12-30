package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

type session struct {
	ID              string `json:"id"`
	Stream          string `json:"stream"`
	Port            uint16 `json:"port"`
	Transport       string `json:"transport"`
	Record          bool   `json:"record"`
	paused, started bool
}

func (s *session) target() map[string]any {
	return map[string]any{"stream": s.Stream, "id": s.ID}
}

func (p *platform) apiCall(ctx context.Context, path string, body any, out any) error {
	method := http.MethodGet
	var data []byte
	if body != nil {
		method = http.MethodPost
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, p.api+"/v3/jt1078/"+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	if user := os.Getenv("MTX_API_USER"); user != "" {
		req.SetBasicAuth(user, os.Getenv("MTX_API_PASS"))
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		if res.StatusCode == 404 {
			if path == "close" {
				return nil
			}
			return errMissing
		}
		if res.StatusCode == http.StatusConflict {
			return errConflict
		}
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 512))
		return fmt.Errorf("MediaMTX %s: HTTP %d %s", path, res.StatusCode, msg)
	}
	return json.NewDecoder(res.Body).Decode(&struct {
		Data any `json:"data"`
	}{out})
}

func (p *platform) release(s *session) {
	if err := p.apiCall(context.Background(), "close", s.target(), nil); err != nil {
		log.Printf("release receiver: %v", err)
	}
}

// Only return the media counters for this session, excluding the shared
// listener, peer address and information about other routes on the socket.
type mediaStatus struct {
	ID     string `json:"id"`
	Stream string `json:"stream"`
	Online bool   `json:"online"`
	Paused bool   `json:"paused"`
	State  string `json:"state"`
	Source struct {
		SequenceMode       string `json:"sequenceMode"`
		InboundPackets     uint64 `json:"inboundPackets"`
		OutboundPackets    uint64 `json:"outboundPackets"`
		MissingPackets     uint64 `json:"missingPackets"`
		ReorderedPackets   uint64 `json:"reorderedPackets"`
		LatePackets        uint64 `json:"latePackets"`
		DecodeErrors       uint64 `json:"decodeErrors"`
		QueueDrops         uint64 `json:"queueDrops"`
		WaitingKeyFrame    bool   `json:"waitingKeyFrame"`
		SkippedVideoFrames uint64 `json:"skippedVideoFrames"`
		RemoteAddr         string `json:"remoteAddr,omitempty"`
	} `json:"source"`
}

func (p *platform) status(ctx context.Context, s *session) (*mediaStatus, error) {
	var cur mediaStatus
	if err := p.apiCall(ctx, "get/"+s.Stream, nil, &cur); err != nil {
		return nil, err
	}
	if cur.ID != s.ID || cur.Stream != s.Stream {
		return nil, errConflict
	}
	cur.Paused = s.paused
	switch {
	case cur.Source.WaitingKeyFrame:
		cur.State = "waitingKeyFrame"
	case cur.Online:
		cur.State = "online"
	case cur.Source.InboundPackets == 0:
		cur.State = "waitingMedia"
	case cur.Source.RemoteAddr == "":
		cur.State = "reconnecting"
	default:
		cur.State = "probing"
	}
	cur.Source.RemoteAddr = ""
	return &cur, nil
}

func (p *platform) reconcile(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		p.mu.Lock()
		var devices []*terminal
		for _, t := range p.devices {
			devices = append(devices, t)
		}
		p.mu.Unlock()
		for _, t := range devices {
			if !t.mediaMu.TryLock() {
				continue
			}
			for key, s := range t.media {
				cur, err := p.status(ctx, s)
				if err != nil {
					if errors.Is(err, errMissing) || errors.Is(err, errConflict) {
						delete(t.media, key)
					}
					continue
				}
				// A live terminal may reconnect to the same port after a
				// switch. Let the media receiver enforce its idle timeout.
				if strings.HasPrefix(key, "playback/") && s.started && !cur.Online {
					p.release(s)
					delete(t.media, key)
					continue
				}
				s.started = cur.Online
				if s.paused && cur.Online {
					if err = p.apiCall(ctx, "keepalive", s.target(), nil); err != nil && ctx.Err() == nil {
						log.Print(err)
					}
				}
			}
			t.mediaMu.Unlock()
		}
	}
}

var (
	errMissing  = errors.New("media receiver expired")
	errConflict = errors.New("media receiver conflict")
	errInvalid  = errors.New("invalid command or parameters")
)

func parseChannel(value string) (byte, error) {
	n, err := strconv.ParseUint(value, 10, 8)
	if err != nil || n == 0 {
		return 0, errInvalid
	}
	return byte(n), nil
}

// Terminal playback times are Beijing local time, on the wire as YYMMDDhhmmss.
func parseTime(value string) (time.Time, error) {
	if len(value) != 12 {
		return time.Time{}, errors.New("invalid time")
	}
	return time.Parse("20060102150405", "20"+value)
}

func (t *terminal) query(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/attributes") {
		b, err := t.command(r.Context(), 0x9003, nil)
		if err != nil {
			http.Error(w, err.Error(), 502)
			return
		}
		writeJSON(w, map[string]any{
			"audioCodec": b[0], "audioChannels": b[1], "audioFrameLength": be.Uint16(b[4:]),
			"audioOutput": b[6] != 0, "videoCodec": b[7], "maxAudioChannels": b[8], "maxVideoChannels": b[9],
		})
		return
	}
	query := make([]byte, 24)
	q := r.URL.Query()
	if q.Has("channel") {
		ch, err := parseChannel(q.Get("channel"))
		if err != nil {
			http.Error(w, "invalid channel", 400)
			return
		}
		query[0] = ch
	}
	if q.Has("start") || q.Has("end") {
		start, e1 := parseTime(q.Get("start"))
		end, e2 := parseTime(q.Get("end"))
		if e1 != nil || e2 != nil || !end.After(start) {
			http.Error(w, "invalid time range", 400)
			return
		}
		copy(query[1:7], bcdTime(start))
		copy(query[7:13], bcdTime(end))
	}
	b, err := t.command(r.Context(), 0x9205, query)
	if err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	if len(b) < 6 || (len(b)-6)%28 != 0 || uint32((len(b)-6)/28) != be.Uint32(b[2:]) {
		http.Error(w, "invalid recording list", 502)
		return
	}
	items := make([]map[string]any, 0, (len(b)-6)/28)
	for b = b[6:]; len(b) > 0; b = b[28:] {
		items = append(items, map[string]any{
			"channel": b[0], "start": hex.EncodeToString(b[1:7]),
			"end": hex.EncodeToString(b[7:13]), "type": b[21], "streamType": b[22], "storage": b[23], "size": be.Uint32(b[24:]),
		})
	}
	writeJSON(w, items)
}

func (t *terminal) mediaControl(w http.ResponseWriter, r *http.Request) {
	mode, action := r.PathValue("mode"), r.PathValue("action")
	channel, err := parseChannel(r.PathValue("channel"))
	if err != nil || (mode != "live" && mode != "playback" && mode != "talk" && mode != "broadcast") {
		http.Error(w, "invalid mode or channel", 400)
		return
	}
	// Live, talk and broadcast occupy the same terminal slot.
	slot := "live"
	if mode == "playback" {
		slot = mode
	}
	key := fmt.Sprintf("%s/%d", slot, channel)
	stream := fmt.Sprintf("jt/%s/%s/%d", t.info.SIM, mode, channel)
	t.mediaMu.Lock()
	defer t.mediaMu.Unlock()
	s := t.media[key]
	if r.Method == http.MethodPost && action == "" {
		if s != nil {
			http.Error(w, "channel busy", 409)
			return
		}
		s, err = t.start(r, stream, mode, channel)
		if err == nil {
			t.media[key] = s
		}
	} else {
		if s == nil || s.Stream != stream {
			http.Error(w, "no session", 404)
			return
		}
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			var status *mediaStatus
			status, err = t.p.status(r.Context(), s)
			if err == nil {
				writeJSON(w, status)
				return
			}
		} else {
			if r.Method == http.MethodDelete {
				action = "stop"
			}
			err = t.update(r, s, mode, channel, action)
			if err == nil && action == "stop" {
				err = t.p.apiCall(context.Background(), "close", s.target(), nil)
				delete(t.media, key)
			}
		}
	}
	if err != nil {
		code := 502
		switch {
		case errors.Is(err, errInvalid):
			code = 400
		case errors.Is(err, errConflict):
			code = 409
		case errors.Is(err, errMissing):
			code = 404
		}
		http.Error(w, err.Error(), code)
		return
	}
	writeJSON(w, s)
}

func streamType(value string) (byte, error) {
	switch value {
	case "main":
		return 0, nil
	case "sub":
		return 1, nil
	default:
		return 0, errInvalid
	}
}

func parseMediaRequest(mode string, ch byte, q url.Values) (mediaRequest, error) {
	m := mediaRequest{transport: "tcp", channel: ch}
	if q.Has("sequenceMode") {
		if len(q["sequenceMode"]) != 1 {
			return m, errInvalid
		}
		m.sequenceMode = q.Get("sequenceMode")
		switch m.sequenceMode {
		case "shared", "separate", "all":
		default:
			return m, errInvalid
		}
	}
	if q.Has("transport") {
		m.transport = q.Get("transport")
		if m.transport != "tcp" && m.transport != "udp" {
			return m, errInvalid
		}
	}
	if q.Has("port") {
		port, err := strconv.ParseUint(q.Get("port"), 10, 16)
		if err != nil {
			return m, errInvalid
		}
		m.port = uint16(port)
	}
	if q.Has("record") {
		v, err := strconv.ParseBool(q.Get("record"))
		if err != nil {
			return m, errInvalid
		}
		m.record = v
	}
	if mode != "live" && (q.Has("streamType") || q.Has("type")) {
		return m, errInvalid
	}
	switch mode {
	case "talk", "broadcast":
		if mode == "broadcast" && m.transport != "tcp" {
			return m, errInvalid
		}
		m.kind = 2
		if mode == "broadcast" {
			m.kind = 4
		}
	case "playback":
		var e1, e2 error
		m.start, e1 = parseTime(q.Get("start"))
		m.end, e2 = parseTime(q.Get("end"))
		if e1 != nil || e2 != nil || !m.end.After(m.start) {
			return m, errInvalid
		}
	case "live":
		switch q.Get("type") {
		case "", "av":
		case "video":
			m.kind = 1
		case "audio":
			m.kind = 3
		default:
			return m, errInvalid
		}
		if q.Has("streamType") {
			var err error
			m.stream, err = streamType(q.Get("streamType"))
			if err != nil {
				return m, err
			}
		}
	default:
		return m, errInvalid
	}
	return m, nil
}

func (t *terminal) start(r *http.Request, stream, mode string, ch byte) (*session, error) {
	m, err := parseMediaRequest(mode, ch, r.URL.Query())
	if err != nil {
		return nil, err
	}
	var s session
	params := map[string]any{
		"stream": stream, "ip": t.p.bind,
		"sim": t.info.SIM, "channel": ch, "transport": m.transport, "port": m.port, "record": m.record, "timeout": 30,
	}
	if m.sequenceMode != "" {
		params["sequenceMode"] = m.sequenceMode
	}
	err = t.p.apiCall(r.Context(), "open", params, &s)
	if err != nil {
		return nil, err
	}
	if s.Stream != stream || s.ID == "" || s.Port == 0 {
		return nil, errors.New("invalid MediaMTX open response")
	}
	s.Transport = m.transport
	id, body := m.command(t.p.ip, s.Port)
	if _, err = t.command(r.Context(), id, body); err != nil {
		t.p.release(&s)
		return nil, err
	}
	return &s, nil
}

func (t *terminal) update(r *http.Request, s *session, mode string, ch byte, action string) error {
	id, body := uint16(0x9102), []byte{ch, 0, 0, 0}
	if mode == "playback" {
		id, body = 0x9202, make([]byte, 9)
		body[0] = ch
		switch action {
		case "stop":
			body[1] = 2
		case "pause":
			body[1] = 1
		case "resume":
		case "seek":
			tm, err := parseTime(r.URL.Query().Get("time"))
			if err != nil {
				return errInvalid
			}
			body[1] = 5
			copy(body[3:], bcdTime(tm))
		case "speed":
			speed := map[string]byte{"1": 1, "2": 2, "4": 3, "8": 4, "16": 5}[r.URL.Query().Get("rate")]
			if speed == 0 {
				return errInvalid
			}
			body[1], body[2] = 3, speed
		default:
			return errInvalid
		}
	} else {
		switch action {
		case "stop":
		case "pause":
			body[1] = 2
		case "resume":
			body[1] = 3
		case "switch":
			v, err := streamType(r.URL.Query().Get("streamType"))
			if mode != "live" || err != nil {
				return errInvalid
			}
			body[1], body[3] = 1, v
		case "audio":
			if mode != "talk" && mode != "broadcast" {
				return errInvalid
			}
			samples, err := io.ReadAll(io.LimitReader(r.Body, 951))
			if err != nil || len(samples) < 1 || len(samples) > 950 {
				return errInvalid
			}
			req := s.target()
			codec := r.URL.Query().Get("codec")
			if codec == "" {
				codec = "pcma"
			}
			if codec != "pcma" && codec != "pcmu" {
				return errInvalid
			}
			req[codec] = samples
			return t.p.apiCall(r.Context(), "audio", req, nil)
		default:
			return errInvalid
		}
	}
	_, err := t.command(r.Context(), id, body)
	if err == nil && action != "switch" {
		s.paused = action == "pause"
	}
	return err
}
