package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"testing/synctest"
	"time"
)

func TestMediaCommands(t *testing.T) {
	for _, tc := range []struct {
		mode, query string
		id          uint16
		wire        string
	}{
		{"live", "", 0x9101, "13 88 00 00 02 00 00"},
		{"live", "transport=udp&streamType=sub&type=video", 0x9101, "00 00 13 88 02 01 01"},
		{"broadcast", "", 0x9101, "13 88 00 00 02 04 00"},
		{"talk", "transport=udp", 0x9101, "00 00 13 88 02 02 00"},
		{"talk", "", 0x9101, "13 88 00 00 02 02 00"},
		{
			"playback", "transport=udp&start=260109040506&end=260109040536", 0x9201,
			"00 00 13 88 02 00 00 00 00 00 26 01 09 04 05 06 26 01 09 04 05 36",
		},
	} {
		q, err := url.ParseQuery(tc.query)
		if err != nil {
			t.Fatal(err)
		}
		req, err := parseMediaRequest(tc.mode, 2, q)
		if err != nil {
			t.Fatal(err)
		}
		id, data := req.command("127.0.0.1", 5000)
		if id != tc.id || string(data[:10]) != "\x09127.0.0.1" || fmt.Sprintf("% x", data[10:]) != tc.wire {
			t.Fatalf("%s: 0x%04x % x", tc.mode, id, data)
		}
	}
	for _, tc := range []struct{ mode, query string }{
		{"live", "sequenceMode=guess"},
		{"live", "sequenceMode=shared&sequenceMode=separate"},
		{"live", "transport=srt"},
		{"live", "port=65536"},
		{"live", "port=-1"},
		{"live", "record=maybe"},
		{"live", "streamType=bogus"},
		{"broadcast", "transport=udp"},
		{"broadcast", "type=video"},
		{"playback", "start=260101000001&end=260101000000"},
	} {
		q, _ := url.ParseQuery(tc.query)
		if _, err := parseMediaRequest(tc.mode, 1, q); err == nil {
			t.Errorf("accepted %s %s", tc.mode, tc.query)
		}
	}
}

func TestLocationReports(t *testing.T) {
	term := terminal{p: &platform{}}
	fix := func(stamp string) []byte {
		b := be.AppendUint32(nil, 5)
		b = be.AppendUint32(b, 15) // ACC, valid, south and west.
		b = be.AppendUint32(b, 23_250_000)
		b = be.AppendUint32(b, 11_500_000)
		b = be.AppendUint16(b, 8)
		b = be.AppendUint16(b, 423)
		b = be.AppendUint16(b, 60)
		ts, err := hex.DecodeString(stamp)
		if err != nil {
			t.Fatal(err)
		}
		return append(b, ts...)
	}
	now := fix("260102030405")
	if err := term.report(message{id: 0x0200, body: now}); err != nil {
		t.Fatal(err)
	}
	l := term.info.location
	if l.Latitude != -23.25 || l.Longitude != -11.5 || l.Speed != 42.3 || l.Altitude != 8 ||
		l.Direction != 60 || l.Alarm != 5 || !l.Positioned || l.Time != "260102030405" {
		t.Fatalf("bad location: %+v", l)
	}
	batch := []byte{0, 2, 1}
	for _, ts := range []string{"260102030301", "260102030300"} {
		batch = append(append(batch, 0, 28), fix(ts)...)
	}
	if err := term.report(message{id: 0x0704, body: batch}); err != nil {
		t.Fatal(err)
	}
	for _, b := range [][]byte{nil, {0, 0, 1}, batch[:len(batch)-1], append(bytes.Clone(batch), 0)} {
		if term.report(message{id: 0x0704, body: b}) == nil {
			t.Fatal("accepted bad batch")
		}
	}
	if term.info.Reports != 3 || term.info.Backfilled != 2 || term.info.location != l {
		t.Fatalf("bad batch accounting or changed live fix: %+v", term.info)
	}
	if _, err := parseLocation(fix("261302030405")); err == nil {
		t.Fatal("accepted invalid date")
	}
}

func TestPhotoRetransmit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server, client := net.Pipe()
		defer client.Close()
		defer server.Close()
		client.SetDeadline(time.Now().Add(15 * time.Second))
		rd := bufio.NewReader(client)
		term := &terminal{conn: server, wire: "013800000001", info: device{Version: 2019}, done: make(chan struct{})}
		var img bytes.Buffer
		if err := jpeg.Encode(&img, image.NewGray(image.Rect(0, 0, 8, 8)), nil); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
		defer cancel()
		type result struct {
			data []byte
			err  error
		}
		res := make(chan result, 1)
		go func() {
			_, b, err := term.snapshot(ctx, 2)
			res <- result{b, err}
		}()
		read := func(id uint16) message {
			t.Helper()
			m, err := readMessage(rd)
			if err != nil || m.id != id {
				t.Fatalf("waiting for %04x: %+v, %v", id, m, err)
			}
			return m
		}
		command := read(0x8801)
		if !bytes.Equal(command.body[:6], []byte{2, 0, 1, 0, 0, 0}) {
			t.Fatal("expected a single upload")
		}
		id := []byte{0, 0, 0x7d, 0x7e}
		reply := func(serial uint16) message {
			return message{id: 0x0805, body: append(append(be.AppendUint16(nil, serial), 0, 0, 1), id...)}
		}
		term.deliver(reply(command.serial - 1))
		term.deliver(reply(command.serial))
		data := append(append(bytes.Clone(id), 0, 0, 0, 2), make([]byte, 28)...)
		data = append(data, img.Bytes()...)
		part := func(i uint16, b []byte) message {
			return message{id: 0x0801, total: 3, index: i, serial: i - 2, body: b}
		}
		// An old upload must not start the retry clock while the camera is busy.
		term.deliver(part(1, make([]byte, 64))) // Wrong media ID.
		time.Sleep(7 * time.Second)
		term.deliver(part(1, data[:64]))
		term.deliver(part(3, data[128:]))
		term.deliver(part(3, data[128:])) // Duplicate after serial wrap.
		if got := read(0x8800); !bytes.Equal(got.body, append(bytes.Clone(id), 1, 0, 2)) {
			t.Fatalf("bad retransmit request: %x", got.body)
		}
		term.deliver(part(2, data[64:128]))
		if got := read(0x8800); !bytes.Equal(got.body, append(bytes.Clone(id), 0)) {
			t.Fatalf("bad final ack: %x", got.body)
		}
		if r := <-res; r.err != nil || !bytes.Equal(r.data, img.Bytes()) {
			t.Fatalf("wrong snapshot: %v", r.err)
		}
		if _, err := decodePhoto(data[:len(data)-20], 2019); err == nil {
			t.Fatal("accepted a truncated photo")
		}
	})
}

func TestMediaStatus(t *testing.T) {
	const stream = "jt/13800000001/live/2"
	current := &session{ID: "current", Stream: stream}
	media := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v3/jt1078/get/"+stream {
			t.Errorf("unexpected API request %s %s", r.Method, r.URL.Path)
		}
		fmt.Fprintf(w, `{"data":{"id":"current","stream":%q,"source":{"inboundPackets":1,"remoteAddr":"private","listener":{"routes":5}}}}`, stream)
	}))
	defer media.Close()
	p := &platform{api: media.URL, devices: map[string]*terminal{}}
	p.devices["13800000001"] = &terminal{p: p, info: device{SIM: "13800000001"}, media: map[string]*session{"live/2": current}}
	handler := p.routes()
	get := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("GET", "/devices/13800000001/live/2", nil))
		return w
	}
	w := get()
	var status mediaStatus
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &status) != nil || status.State != "probing" ||
		bytes.Contains(w.Body.Bytes(), []byte("private")) || bytes.Contains(w.Body.Bytes(), []byte("listener")) {
		t.Fatalf("unexpected status %d %s", w.Code, w.Body)
	}
	current.ID = "stale"
	if w = get(); w.Code != 409 || bytes.Contains(w.Body.Bytes(), []byte("current")) {
		t.Fatalf("exposed another session: %d %s", w.Code, w.Body)
	}
}
