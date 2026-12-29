package main

import (
	"context"
	"testing"
	"time"

	"github.com/emiago/sipgo"
)

func TestPlaybackProgress(t *testing.T) {
	r := playbackProgress{rate: 1}
	start := time.Unix(1000, 0)
	r.observe(start, 10)
	r.observe(start.Add(time.Second), 40)
	r.observe(start.Add(31*time.Second), 40)
	if r.seconds != 1 {
		t.Fatal("idle time advanced playback", r.seconds)
	}
	r.control(playbackCommand{Action: "pause"})
	r.control(playbackCommand{Action: "resume"})
	r.observe(start.Add(time.Minute), 50)
	if r.seconds != 1 {
		t.Fatal("pause advanced playback", r.seconds)
	}
	r.control(playbackCommand{Action: "seek", Offset: new(int64(18))})
	r.control(playbackCommand{Action: "speed", Scale: new(2.0)})
	r.observe(start.Add(70*time.Second), 60)
	r.observe(start.Add(72*time.Second), 100)
	if r.seconds != 22 {
		t.Fatal("incorrect position after seek and speed", r.seconds)
	}
}

func TestPlaybackRecoveryGuards(t *testing.T) {
	for _, why := range []string{"no media", "end", "paused", "stop", "unregistered", "changed registration", "path replaced", "old call", "bye", "shutdown"} {
		t.Run(why, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			d := &device{Addr: "127.0.0.1:5060", Transport: "UDP", Expires: time.Now().Add(time.Minute)}
			c := &call{callInfo: callInfo{Path: "gb-playback/a/b", Device: "a", Channel: "b"},
				playback: &recordRange{Start: time.Unix(1000, 0), End: time.Unix(1060, 0)},
				dialog:   &sipgo.DialogClientSession{}, addr: d.Addr, sipTransport: d.Transport,
				recovery: &playbackProgress{rate: 1, packets: 2}}
			p := platform{devices: map[string]*device{"a": d}, calls: map[string]*call{c.Path: c}}
			status := make(map[string]mediaState)
			switch why {
			case "no media":
				c.recovery.packets = 0
			case "end":
				c.recovery.seconds = 59
			case "paused":
				c.cancelKeepAlive = cancel
			case "stop":
				c.disableRecovery()
			case "unregistered":
				delete(p.devices, c.Device)
			case "changed registration":
				d.Addr = "127.0.0.1:5070"
			case "path replaced":
				status["new"] = mediaState{Stream: c.Path}
			case "old call":
				p.calls[c.Path] = &call{}
			case "bye":
				c.dialog = nil
			case "shutdown":
				cancel()
			}
			if p.replacePlayback(ctx, c, status) {
				t.Fatalf("unexpected recovery after %s", why)
			}
		})
	}
}
