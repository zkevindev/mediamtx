package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strings"
	"time"
)

func (p *platform) mediaEvent(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16384))
	sig, e := hex.DecodeString(r.Header.Get("X-MTX-Signature"))
	mac := hmac.New(sha256.New, []byte(p.webhookSecret))
	mac.Write(raw)
	if err != nil || e != nil || p.webhookSecret == "" || !hmac.Equal(sig, mac.Sum(nil)) {
		w.WriteHeader(403)
		return
	}
	var event struct {
		Event, EventID, Stream string
		Time                   time.Time
	}
	if json.Unmarshal(raw, &event) != nil || event.EventID == "" || time.Since(event.Time).Abs() > time.Minute {
		w.WriteHeader(400)
		return
	}
	parts := strings.Split(event.Stream, "/")
	if event.Event == "stream.notFound" && len(parts) == 3 && parts[0] == "gb" && validID.MatchString(parts[1]) && validID.MatchString(parts[2]) {
		p.mu.Lock()
		if p.seenEvents == nil {
			p.seenEvents = make(map[string]time.Time)
		}
		for id, t := range p.seenEvents {
			if time.Since(t) > 2*time.Minute {
				delete(p.seenEvents, id)
			}
		}
		_, seen := p.seenEvents[event.EventID]
		p.seenEvents[event.EventID] = time.Now()
		p.mu.Unlock()
		if !seen {
			p.demandWG.Go(func() { p.startDemand(parts[1], parts[2]) })
		}
	}
	w.WriteHeader(204)
}

func (p *platform) startDemand(deviceID, channelID string) {
	path := "gb/" + deviceID + "/" + channelID
	p.mu.Lock()
	d := p.devices[deviceID]
	if d == nil || time.Now().After(d.Expires) || d.CatalogComplete && d.Channels[channelID].ID == "" || p.calls[path] != nil {
		p.mu.Unlock()
		return
	}
	ssrc := p.nextSSRC("0")
	if ssrc == "" {
		p.mu.Unlock()
		return
	}
	c := &call{callInfo: callInfo{Path: path, Device: deviceID, Channel: channelID, SSRC: ssrc, Transport: "udp"}, addr: d.Addr, sipTransport: d.Transport, automatic: true}
	c.mu.Lock()
	p.calls[path] = c
	p.mu.Unlock()
	if err := p.establish(p.demandCtx, c); err != nil {
		log.Printf("on demand %s: %v", path, err)
	}
}
