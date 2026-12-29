package main

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/emiago/sipgo/sip"
)

type playbackCommand struct {
	Action string   `json:"action"`
	Offset *int64   `json:"offset,omitempty"`
	Scale  *float64 `json:"scale,omitempty"`
}

// GB/T 28181-2022 B.2. Seek and rate changes are separate PLAY commands.
func (cmd playbackCommand) encode(duration int64, seq uint32) (string, error) {
	method := "PLAY"
	var header string
	switch {
	case cmd.Action == "pause" && cmd.Offset == nil && cmd.Scale == nil:
		method, header = "PAUSE", "PauseTime: now"
	case cmd.Action == "resume" && cmd.Offset == nil && cmd.Scale == nil:
		header = "Range: npt=now-"
	case cmd.Action == "seek" && cmd.Offset != nil && cmd.Scale == nil && *cmd.Offset >= 0 && *cmd.Offset < duration:
		header = fmt.Sprintf("Range: npt=%d-", *cmd.Offset)
	case cmd.Action == "speed" && cmd.Offset == nil && cmd.Scale != nil:
		switch *cmd.Scale {
		case 0.25, 0.5, 1, 2, 4:
			header = "Scale: " + strconv.FormatFloat(*cmd.Scale, 'f', -1, 64)
		default:
			return "", fmt.Errorf("expected scale 0.25, 0.5, 1, 2 or 4")
		}
	default:
		return "", fmt.Errorf("expected pause, resume, seek with offset in seconds within the recording, or speed with scale")
	}
	return fmt.Sprintf("%s RTSP/1.0\r\nCSeq: %d\r\n%s\r\n\r\n", method, seq, header), nil
}

func (p *platform) controlPlayback(w http.ResponseWriter, r *http.Request) {
	var command playbackCommand
	if !readCommand(w, r, &command) {
		return
	}
	path := "gb-playback/" + r.PathValue("device") + "/" + r.PathValue("channel")
	p.mu.Lock()
	c := p.calls[path]
	p.mu.Unlock()
	if c == nil || c.playback == nil {
		http.NotFound(w, r)
		return
	}
	// Serialize the SIP dialog sequence with BYE and other INFO requests.
	c.mu.Lock()
	defer c.mu.Unlock()
	p.mu.Lock()
	dlg := c.dialog
	current := p.calls[path] == c
	p.mu.Unlock()
	if !current || dlg == nil {
		http.NotFound(w, r)
		return
	}
	body, err := command.encode(c.playback.End.Unix()-c.playback.Start.Unix(), c.controlSeq+1)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	c.controlSeq++
	req := p.request(sip.INFO, c.Channel, c.addr, c.sipTransport, "Application/MANSRTSP", body)
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	res, err := dlg.Do(ctx, req)
	if err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	if !res.IsSuccess() {
		http.Error(w, fmt.Sprintf("playback: SIP %d", res.StatusCode), 502)
		return
	}
	// Some devices acknowledge INFO without an RTSP response body.
	if reply := strings.Fields(string(res.Body())); len(reply) > 0 && (len(reply) < 2 || reply[0] != "RTSP/1.0" || reply[1] != "200") {
		http.Error(w, "device rejected playback control", 502)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}
