package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"
)

type ptzCommand struct {
	Action     string `json:"action"`
	Speed      int    `json:"speed"`
	DurationMS int    `json:"durationMs"`
	Preset     int    `json:"preset"`
}

// GB/T 28181-2022, A.3. Address 1, data 3 occupies the high nibble.
func (c ptzCommand) encode() (string, error) {
	code, ok := map[string]byte{
		"stop": 0, "right": 1, "left": 2, "down": 4, "up": 8,
		"downRight": 5, "downLeft": 6, "upRight": 9, "upLeft": 10,
		"zoomIn": 16, "zoomOut": 32,
		"lensStop": 0x40, "focusFar": 0x41, "focusNear": 0x42, "irisOpen": 0x44, "irisClose": 0x48,
		"presetSet": 0x81, "preset": 0x82, "presetDelete": 0x83,
	}[c.Action]
	if !ok {
		return "", errors.New("unknown PTZ action")
	}
	b := [8]byte{0xa5, 0x0f, 1, code}
	switch code {
	case 0, 0x40:
		if c.DurationMS != 0 || c.Speed != 0 || c.Preset != 0 {
			return "", errors.New("stop takes no parameters")
		}
	case 0x81, 0x82, 0x83:
		if c.DurationMS != 0 || c.Speed != 0 || c.Preset < 1 || c.Preset > 255 {
			return "", errors.New("preset requires a number from 1 to 255")
		}
		b[5] = byte(c.Preset)
	default:
		if c.Preset != 0 || c.DurationMS < 100 || c.DurationMS > 3000 ||
			c.Speed < 1 || c.Speed > 255 || (code&0x30 != 0 && c.Speed > 15) {
			return "", errors.New("expected durationMs 100-3000 and speed 1-255 (zoom 1-15)")
		}
		if code&3 != 0 {
			b[4] = byte(c.Speed)
		}
		if code&12 != 0 {
			b[5] = byte(c.Speed)
		}
		if code&48 != 0 {
			b[6] = byte(c.Speed << 4)
		}
	}
	for _, v := range b[:7] {
		b[7] += v
	}
	return fmt.Sprintf("<PTZCmd>%X</PTZCmd>", b), nil
}

func (p *platform) ptz(w http.ResponseWriter, r *http.Request) {
	t, ok := p.target(w, r)
	if !ok {
		return
	}
	var c ptzCommand
	if !readCommand(w, r, &c) {
		return
	}
	cmd, err := c.encode()
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	if c.Action != "stop" && c.Action != "lensStop" {
		key := t.device + "/" + t.channel
		if _, busy := p.moving.LoadOrStore(key, struct{}{}); busy {
			http.Error(w, "PTZ in progress", 409)
			return
		}
		defer p.moving.Delete(key)
	}
	if c.DurationMS == 0 {
		err = p.deviceControl(r.Context(), t, cmd)
	} else {
		// Stop even on client disconnect or a lost SIP response. A slow
		// acknowledgement must not extend the requested movement.
		ctx, cancel := context.WithTimeout(r.Context(), time.Duration(c.DurationMS)*time.Millisecond)
		err = p.deviceControl(ctx, t, cmd)
		if err == nil {
			<-ctx.Done()
		}
		cancel()
		action := "stop"
		switch c.Action {
		case "focusFar", "focusNear", "irisOpen", "irisClose":
			action = "lensStop"
		}
		stop, _ := (ptzCommand{Action: action}).encode()
		err = errors.Join(err, p.deviceControl(context.Background(), t, stop))
	}
	if err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}
