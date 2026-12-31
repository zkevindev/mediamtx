package main

import (
	"context"
	"fmt"
	"log"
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

// GB/T 28181-2022 9.8.2 and A.2.5.4. A channel can also have a live
// dialog or a newer playback. Never route an end notification by channel alone.
func (p *platform) playbackStatus(req *sip.Request, tx sip.ServerTransaction, targetID, kind string) {
	id, err := sip.DialogIDFromRequestUAC(req)
	if err != nil {
		reply(req, tx, 481, "Call Does Not Exist")
		return
	}
	p.mu.Lock()
	for _, c := range p.calls {
		if c.playback == nil || c.dialog == nil || c.dialogID != id {
			continue
		}
		d := p.devices[c.Device]
		from := req.From().Address.User
		if !authenticatedFor(tx, c.Device) || d == nil || !time.Now().Before(d.Expires) || d.Addr != c.addr || d.Transport != c.sipTransport ||
			req.Source() != c.addr || req.Transport() != c.sipTransport ||
			(from != c.Device && from != c.Channel) || (targetID != c.Device && targetID != c.Channel) {
			p.mu.Unlock()
			reply(req, tx, 403, "Invalid playback source")
			return
		}
		d.LastSeen = time.Now()
		if kind == "121" {
			c.disableRecovery()
			for i := range p.downloads {
				if p.downloads[i].ID == c.sessionID {
					p.downloads[i].Ended = true
				}
			}
		}
		p.mu.Unlock()
		reply(req, tx, 200, "OK")
		if kind == "121" {
			if err := p.stop(c, true); err != nil {
				log.Printf("%s: playback ended: %v", c.Path, err)
			}
		}
		return
	}
	p.mu.Unlock()
	reply(req, tx, 481, "Call Does Not Exist")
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

// Called with p.mu held. A failed PLAY must leave the previous pause in effect.
func (c *call) stopKeepAlive() {
	if c.cancelKeepAlive != nil {
		c.cancelKeepAlive()
		c.cancelKeepAlive = nil
	}
}

func (p *platform) keepPaused(ctx context.Context, c *call) {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := p.keepAliveMedia(ctx, c); err != nil && ctx.Err() == nil {
				log.Printf("%s: receiver keepalive: %v", c.Path, err)
			}
		}
	}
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
	paused := c.cancelKeepAlive != nil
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
	var stop context.CancelFunc
	if command.Action == "pause" && !paused {
		// Check the receiver before pausing the device, and cover the INFO round trip.
		if err := p.keepAliveMedia(r.Context(), c); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		var hold context.Context
		hold, stop = context.WithCancel(dlg.Context())
		go p.keepPaused(hold, c)
		defer func() {
			if stop != nil {
				stop()
			}
		}()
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
	p.mu.Lock()
	if c.recovery != nil && c.dialog == dlg {
		c.recovery.control(command)
	}
	if command.Action != "pause" {
		c.stopKeepAlive()
	} else if stop != nil && c.dialog == dlg {
		c.cancelKeepAlive, stop = stop, nil
	}
	p.mu.Unlock()
	w.WriteHeader(http.StatusAccepted)
}
