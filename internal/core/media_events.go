package core

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/bluenviron/mediamtx/internal/conf"
	"github.com/bluenviron/mediamtx/internal/defs"
	"github.com/bluenviron/mediamtx/internal/logger"
)

type mediaEvent struct {
	Event     string    `json:"event"`
	EventID   string    `json:"eventId"`
	Time      time.Time `json:"time"`
	Stream    string    `json:"stream"`
	SessionID string    `json:"sessionId,omitempty"`
	Duration  float64   `json:"duration,omitempty"`
	Segment   string    `json:"segment,omitempty"`
}

type mediaEvents struct {
	url, secret string
	queue       chan mediaEvent
}

func (e *mediaEvents) emit(ev mediaEvent) bool {
	if e == nil {
		return false
	}
	ev.EventID = uuid.NewString()
	ev.Time = time.Now().UTC()
	select {
	case e.queue <- ev:
		return true
	default:
		return false
	}
}

func (e *mediaEvents) run(ctx context.Context, log logger.Writer) {
	client := http.Client{
		Timeout:       2 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-e.queue:
			body, _ := json.Marshal(ev)
			mac := hmac.New(sha256.New, []byte(e.secret))
			mac.Write(body)
			for attempt := 0; attempt < 3; attempt++ {
				if attempt > 0 {
					select {
					case <-ctx.Done():
						return
					case <-time.After(time.Duration(attempt) * 150 * time.Millisecond):
					}
				}
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.url, bytes.NewReader(body))
				if err != nil {
					break
				}
				req.Header.Set("Content-Type", "application/json")
				if e.secret != "" {
					req.Header.Set("X-MTX-Signature", hex.EncodeToString(mac.Sum(nil)))
				}
				res, err := client.Do(req)
				if err == nil {
					res.Body.Close()
					if res.StatusCode/100 == 2 {
						break
					}
				}
				if attempt == 2 && ctx.Err() == nil {
					log.Log(logger.Warn, "webhook delivery failed for %s (%s)", ev.Event, ev.EventID)
				}
			}
		}
	}
}

func (pa *path) notify(event string) {
	pa.events.emit(mediaEvent{Event: event, Stream: pa.name, SessionID: pa.sessionID})
}

// Wait outside the manager loop. An external controller can then open the
// requested receiver without colliding with a placeholder publisher path.
type demandWait struct {
	ready     chan struct{}
	timer     *time.Timer
	available bool // published by closing ready
}

func (d *demandWait) wait(ctx context.Context) bool {
	select {
	case <-d.ready:
		return d.available
	case <-ctx.Done():
		return false
	}
}

func (*demandWait) Error() string { return "waiting for stream" }

func (pm *pathManager) demand(name string, pc *conf.Path) error {
	if pm.demandPrefix == "" || !strings.HasPrefix(name, pm.demandPrefix) {
		return nil
	}
	if d := pm.pendingDemand[name]; d != nil {
		return d
	}
	if pm.paths[name] != nil || pc.Regexp == nil || pc.Source != "publisher" || pc.RunOnDemand != "" {
		return nil
	}
	if len(pm.pendingDemand) >= 1024 || !pm.events.emit(mediaEvent{Event: "stream.notFound", Stream: name}) {
		return &defs.PathNoStreamAvailableError{PathName: name}
	}
	d := &demandWait{ready: make(chan struct{})}
	pm.pendingDemand[name] = d
	d.timer = time.AfterFunc(time.Duration(pc.RunOnDemandStartTimeout), func() {
		_ = pm.receiverDo(pm.ctx, func() error {
			if pm.pendingDemand[name] == d {
				delete(pm.pendingDemand, name)
				close(d.ready)
			}
			return nil
		})
	})
	return d
}
