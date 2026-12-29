package main

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/emiago/sipgo"
)

// Estimate the offset in seconds only while RTP is advancing. A new INVITE
// takes whole seconds, so rounding down may replay part of the last second.
type playbackProgress struct {
	packets uint64
	last    time.Time
	seconds float64
	rate    float64
}

func (r *playbackProgress) observe(now time.Time, packets uint64) {
	if packets > r.packets && !r.last.IsZero() {
		r.seconds += now.Sub(r.last).Seconds() * r.rate
	}
	r.last, r.packets = now, packets
}

func (r *playbackProgress) control(cmd playbackCommand) {
	r.last = time.Time{} // do not include a pause or the INFO round trip
	switch cmd.Action {
	case "seek":
		r.seconds = float64(*cmd.Offset)
	case "speed":
		r.rate = *cmd.Scale
	}
}

// Called under p.mu before releasing a channel or ending its dialog.
func (c *call) disableRecovery() {
	c.recovery = nil
	if c.cancelRecovery != nil {
		c.cancelRecovery()
		c.cancelRecovery = nil
	}
}

// Called only when a successful full receiver list no longer contains the
// original ID. Never replace a paused call or claim a path since reused.
func (p *platform) replacePlayback(ctx context.Context, c *call, status map[string]mediaState) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	r := c.recovery
	d := p.devices[c.Device]
	if r == nil || r.packets == 0 || c.cancelKeepAlive != nil || c.dialog == nil || p.calls[c.Path] != c ||
		d == nil || d.Addr != c.addr || d.Transport != c.sipTransport || !time.Now().Before(d.Expires) ||
		(d.CatalogComplete && d.Channels[c.Channel].ID == "") || ctx.Err() != nil {
		return false
	}
	for _, item := range status {
		if item.Stream == c.Path {
			return false
		}
	}
	span := *c.playback
	// A device may finish a clip without sending MediaStatus. Do not
	// automatically replay its last GOP while waiting for the end notice.
	if r.seconds+2*r.rate >= span.End.Sub(span.Start).Seconds() {
		return false
	}
	span.Start = span.Start.Add(time.Duration(r.seconds) * time.Second)
	next := &call{callInfo: c.callInfo, playback: &span, addr: c.addr, sipTransport: c.sipTransport}
	next.SSRC = p.nextSSRC("1")
	if next.SSRC == "" {
		return false
	}
	next.Port, next.RecoveredAt = 0, &span.Start
	old := c.dialog
	c.dialog, c.dialogID = nil, ""
	c.recovery = nil
	// Reserve the path before retiring the old dialog. DELETE can cancel
	// the attempt, and an old BYE or end notification cannot own the new call.
	retryCtx, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	cancelInvite := func() { cancel(sipgo.WaitAnswerForceCancelErr) }
	stopShutdown := context.AfterFunc(ctx, cancelInvite)
	next.cancelRecovery = cancelInvite
	next.mu.Lock()
	p.calls[c.Path] = next
	go func() {
		defer cancelInvite()
		defer stopShutdown()
		byeCtx, stop := context.WithTimeout(retryCtx, 3*time.Second)
		if err := old.Bye(byeCtx); err != nil {
			log.Printf("%s: closing interrupted playback: %v", c.Path, err)
		}
		stop()
		inviteCtx, finish := context.WithTimeoutCause(retryCtx, 10*time.Second, sipgo.WaitAnswerForceCancelErr)
		err := p.start(inviteCtx, next)
		finish()
		p.mu.Lock()
		next.cancelRecovery = nil
		p.mu.Unlock()
		next.mu.Unlock()
		if err != nil {
			log.Printf("%s: recovering playback: %v", next.Path, errors.Join(err, p.stop(next, true)))
		}
	}()
	return true
}
