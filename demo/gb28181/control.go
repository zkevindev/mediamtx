package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
)

type callInfo struct {
	RecordingID   string     `json:"recordingId,omitempty"`
	DownloadID    string     `json:"downloadId,omitempty"`
	Device        string     `json:"device"`
	Channel       string     `json:"channel"`
	Path          string     `json:"path"`
	SSRC          string     `json:"ssrc"`
	Transport     string     `json:"transport"`
	Port          int        `json:"port"`
	Passthrough   bool       `json:"passthrough,omitempty"`
	Profile       string     `json:"profileAttribute,omitempty"`
	DownloadSpeed int        `json:"downloadSpeed,omitempty"`
	RecoveredAt   *time.Time `json:"recoveredAt,omitempty"`
}

type call struct {
	record    bool
	automatic bool
	idleSince time.Time
	callInfo
	playback            *recordRange
	recovery            *playbackProgress  // single retry, protected by p.mu
	cancelRecovery      context.CancelFunc // only during a replacement INVITE
	controlSeq          uint32             // MANSRTSP CSeq, protected by c.mu
	mu                  sync.Mutex         // serialize setup and teardown for this channel only
	addr                string
	sipTransport        string
	sessionID           string
	remoteAddr          string
	setupErr            error
	dialog              *sipgo.DialogClientSession
	dialogID            string
	cancelKeepAlive     context.CancelFunc // non-nil while paused, protected by p.mu
	retryClose          bool
	lastKeyFrameRequest time.Time // protected by p.mu
	keyFrameRequested   bool      // one automatic request per waiting period
}

func (p *platform) routes() http.Handler {
	mux := http.NewServeMux()
	p.statsRoutes(mux)
	if p.webhookSecret != "" {
		mux.HandleFunc("POST /media-events", p.mediaEvent)
	}
	p.recordRoutes(mux)
	mux.HandleFunc("GET /downloads/{id}", p.downloadStatus)
	mux.HandleFunc("POST /devices/{device}/talk/{channel}", p.talk)
	mux.HandleFunc("POST /devices/{device}/ptz/{channel}", p.ptz)
	if p.security != nil && p.securityControls {
		mux.HandleFunc("POST /devices/{device}/security/{channel}", p.controlSecurity)
	}
	p.alarmRoutes(mux)
	mux.HandleFunc("GET /devices", func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		data, _ := json.Marshal(p.devices)
		p.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Write(data)
	})
	mux.HandleFunc("GET /sessions", func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		type sessionInfo struct {
			callInfo
			Online *bool `json:"online"`
			Paused bool  `json:"paused,omitempty"`
			id     string
		}
		out := make([]sessionInfo, 0, len(p.calls))
		for _, c := range p.calls {
			info := sessionInfo{callInfo: c.callInfo, Paused: c.cancelKeepAlive != nil}
			if c.dialog != nil {
				info.id = c.sessionID
			}
			out = append(out, info)
		}
		p.mu.Unlock()
		if len(out) != 0 {
			if status, err := p.mediaStatus(r.Context()); err == nil {
				for i := range out {
					online := status[out[i].id].Online
					out[i].Online = &online
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("POST /devices/{device}/catalog", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("device")
		p.mu.Lock()
		var addr, transport string
		sn := fmt.Sprint(p.serial.Add(1))
		if d := p.devices[id]; d != nil && time.Now().Before(d.Expires) {
			addr, transport = d.Addr, d.Transport
			d.catalogSN, d.pending = sn, make(map[string]channel)
			d.CatalogComplete = false
		}
		p.mu.Unlock()
		if addr == "" {
			http.Error(w, "device not registered", 404)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if err := p.catalog(ctx, id, addr, transport, sn); err != nil {
			http.Error(w, err.Error(), 502)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	})
	mux.HandleFunc("POST /devices/{device}/play/{channel}", p.play)
	mux.HandleFunc("POST /devices/{device}/play/{channel}/keyframe", func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		c := p.calls["gb/"+r.PathValue("device")+"/"+r.PathValue("channel")]
		if c == nil || c.dialog == nil {
			p.mu.Unlock()
			http.NotFound(w, r)
			return
		}
		ok := c.reserveKeyFrame(time.Now())
		p.mu.Unlock()
		if !ok {
			http.Error(w, "keyframe requested recently", http.StatusTooManyRequests)
			return
		}
		if err := p.requestKeyFrame(r.Context(), c); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	})
	mux.HandleFunc("DELETE /devices/{device}/capture/{channel}", p.closeCall("gb-record/"))
	mux.HandleFunc("DELETE /devices/{device}/play/{channel}", p.closeCall("gb/"))
	return mux
}

func (p *platform) closeCall(prefix string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		c := p.calls[prefix+r.PathValue("device")+"/"+r.PathValue("channel")]
		if c != nil && c.record && (c.RecordingID == "" || r.URL.Query().Get("id") != c.RecordingID) {
			p.mu.Unlock()
			http.Error(w, "stale recording ID", 409)
			return
		}
		if c != nil {
			c.disableRecovery()
		}
		p.mu.Unlock()
		if c == nil {
			http.NotFound(w, r)
			return
		}
		if err := p.stop(c, true); err != nil {
			http.Error(w, err.Error(), 502)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// Called with p.mu held, including when replacing an expired receiver.
func (p *platform) nextSSRC(kind string) string {
	used := make(map[string]bool, len(p.calls))
	for _, active := range p.calls {
		used[active.SSRC] = true
	}
	for range 10000 {
		next := fmt.Sprintf("%s%s%04d", kind, p.realm[3:8], p.serial.Add(1)%10000)
		if !used[next] {
			return next
		}
	}
	return ""
}

func (p *platform) play(w http.ResponseWriter, r *http.Request) {
	p.openCall(w, r, nil, 0)
}

func (p *platform) openCall(w http.ResponseWriter, r *http.Request, playback *recordRange, downloadSpeed int) {
	deviceID, channelID := r.PathValue("device"), r.PathValue("channel")
	query := r.URL.Query()
	transport := query.Get("transport")
	if transport == "" {
		transport = "udp"
	}
	if !validID.MatchString(deviceID) || !validID.MatchString(channelID) || (transport != "tcp" && transport != "udp" && transport != "tcp-active") {
		http.Error(w, "expected 20-digit device and channel IDs and transport=udp, tcp or tcp-active", 400)
		return
	}
	profile, profileErr := profileAttribute(query.Get("profile"), query.Get("profileMode"))
	if profileErr != nil || playback != nil && profile != "" {
		http.Error(w, "invalid live profile or profileMode", 400)
		return
	}
	passthrough := query.Get("passthrough")
	if values, ok := query["passthrough"]; ok && (len(values) != 1 || (passthrough != "true" && passthrough != "false")) {
		http.Error(w, "passthrough must be true or false", http.StatusBadRequest)
		return
	}
	if passthrough == "true" && downloadSpeed != 0 {
		http.Error(w, "passthrough cannot be used for downloads", http.StatusBadRequest)
		return
	}
	recoverMode := query.Get("recover")
	if recoverMode != "" && (recoverMode != "once" || playback == nil || downloadSpeed != 0 || p.mediaTimeout == 0) {
		http.Error(w, "recover=once requires playback with media timeout enabled", http.StatusBadRequest)
		return
	}
	prefix, kind := "gb/", "0"
	record := query.Get("record") == "true"
	if query.Has("record") {
		if !record || playback != nil || passthrough == "true" {
			http.Error(w, "expected record=true on demultiplexed live video", 400)
			return
		}
		prefix = "gb-record/"
	}
	if playback != nil {
		prefix, kind = "gb-playback/", "1"
		if downloadSpeed != 0 {
			prefix = "gb-download/"
		}
	}
	path := prefix + deviceID + "/" + channelID
	p.mu.Lock()
	d := p.devices[deviceID]
	if d == nil || time.Now().After(d.Expires) {
		p.mu.Unlock()
		http.Error(w, "device not registered", 404)
		return
	}
	if d.CatalogComplete && d.Channels[channelID].ID == "" {
		p.mu.Unlock()
		http.Error(w, "channel not in catalog", 404)
		return
	}
	if existing := p.calls[path]; existing != nil {
		if !record && playback == nil && existing.Transport == transport &&
			existing.Passthrough == (passthrough == "true") && existing.Profile == profile &&
			existing.addr == d.Addr && existing.sipTransport == d.Transport {
			p.mu.Unlock()
			existing.mu.Lock()
			setupErr := existing.setupErr
			p.mu.Lock()
			ready := existing.dialog != nil && p.calls[path] == existing
			existing.automatic = false
			info := existing.callInfo
			p.mu.Unlock()
			existing.mu.Unlock()
			if setupErr != nil {
				http.Error(w, setupErr.Error(), 502)
				return
			}
			if !ready {
				http.Error(w, "channel closing", 409)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(info)
			return
		}

		p.mu.Unlock()
		http.Error(w, "channel already in use", 409)
		return
	}
	ssrc := p.nextSSRC(kind)
	if ssrc == "" {
		p.mu.Unlock()
		http.Error(w, "no SSRC available", 503)
		return
	}
	c := &call{
		callInfo: callInfo{
			Profile: profile, Device: deviceID, Channel: channelID, Transport: transport, Path: path, SSRC: ssrc,
			DownloadSpeed: downloadSpeed, Passthrough: passthrough == "true",
		},
		record: record, playback: playback, addr: d.Addr, sipTransport: d.Transport,
	}
	if recoverMode == "once" {
		c.recovery = &playbackProgress{rate: 1}
	}
	c.mu.Lock()
	p.calls[path] = c
	p.mu.Unlock()
	if err := p.establish(r.Context(), c); err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(c.callInfo)
}

// Caller holds c.mu and has reserved the path.
func (p *platform) establish(parent context.Context, c *call) error {
	ctx, cancel := context.WithTimeoutCause(parent, 10*time.Second, sipgo.WaitAnswerForceCancelErr)
	defer cancel()
	err := p.start(ctx, c)
	c.setupErr = err
	p.mu.Lock()
	if err != nil {
		p.stats.PlayFailure++
	} else {
		p.stats.PlaySuccess++
	}
	p.mu.Unlock()
	c.mu.Unlock()
	if err != nil {
		err = errors.Join(err, p.stop(c, true))
	}
	return err
}

func (p *platform) start(ctx context.Context, c *call) error {
	active := c.Transport == "tcp-active"
	// Some cameras ignore active offers with port 9. The offer is only a
	// placeholder. The answer supplies the remote port and openMedia the local one.
	port := p.activeSDPPort
	var err error
	if !active {
		port, err = p.openMedia(ctx, c)
	}
	if err != nil {
		return err
	}
	proto, extra := "RTP/AVP", ""
	if c.Transport == "tcp" {
		proto = "TCP/RTP/AVP"
		extra = "a=setup:passive\r\na=connection:new\r\n"
	}
	if active {
		proto = "TCP/RTP/AVP"
		extra = "a=setup:active\r\na=connection:new\r\n"
	}
	if c.Profile != "" {
		extra += "a=" + c.Profile + "\r\n"
	}
	session, period := "Play", "0 0"
	if span := c.playback; span != nil {
		session = "Playback"
		if c.DownloadSpeed != 0 {
			session = "Download"
			extra += fmt.Sprintf("a=downloadspeed:%d\r\n", c.DownloadSpeed)
		}
		session += "\r\nu=" + c.Channel + ":0"
		period = fmt.Sprintf("%d %d", span.Start.Unix(), span.End.Unix())
	}
	sdp := fmt.Sprintf("v=0\r\no=%s 0 0 IN IP4 %s\r\ns=%s\r\nc=IN IP4 %s\r\nt=%s\r\n"+
		"m=video %d %s 96\r\na=recvonly\r\na=rtpmap:96 PS/90000\r\n%sy=%s\r\n",
		p.id, p.mediaIP, session, p.mediaIP, period, port, proto, extra, c.SSRC)
	req := p.request(sip.INVITE, c.Channel, c.addr, c.sipTransport, "application/sdp", sdp)
	req.AppendHeader(sip.NewHeader("Subject", fmt.Sprintf("%s:%s,%s:0", c.Channel, c.SSRC, p.id)))
	dlg, err := p.sipFor(c.Device).WriteInvite(ctx, req)
	if err != nil {
		return err
	}
	if err = dlg.WaitAnswer(ctx, sipgo.AnswerOptions{}); err != nil {
		dlg.Close()
		return err
	}
	if err = dlg.Ack(ctx); err != nil {
		dlg.Close()
		return err
	}
	// Publish the dialog only once the media route matches the answer.
	negotiated, remote, err := videoAnswer(string(dlg.InviteResponse.Body()), c.addr, active)
	if err == nil && negotiated != "" && negotiated != c.SSRC {
		if !active {
			_, err = p.media(ctx, http.MethodPost, "gb28181/update", map[string]string{"stream": c.Path, "id": c.sessionID, "ssrc": negotiated}, nil)
		}
		if err == nil {
			p.mu.Lock()
			c.SSRC = negotiated
			p.mu.Unlock()
		}
	}
	if err == nil && active {
		c.remoteAddr = remote
		port, err = p.openMedia(ctx, c)
	}
	if err != nil {
		byeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		return errors.Join(err, dlg.Bye(byeCtx))
	}
	p.mu.Lock()
	c.Port, c.dialog, c.dialogID = port, dlg, dlg.ID
	if c.record {
		c.RecordingID = c.sessionID
	}
	if c.DownloadSpeed != 0 {
		c.DownloadID = c.sessionID
		if len(p.downloads) >= 256 {
			p.downloads = p.downloads[1:]
		}
		p.downloads = append(p.downloads, downloadJob{ID: c.sessionID, Duration: c.playback.End.Sub(c.playback.Start).Seconds()})
	}
	p.mu.Unlock()
	log.Printf("playing %s via %s:%d SSRC %s", c.Path, c.Transport, port, c.SSRC)
	return nil
}

func (p *platform) stopAutomatic(c *call) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	p.mu.Lock()
	automatic := c.automatic
	p.mu.Unlock()
	if !automatic {
		return nil
	}
	return p.stopLocked(c, true)
}

func (p *platform) stop(c *call, sendBye bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return p.stopLocked(c, sendBye)
}

func (p *platform) stopLocked(c *call, sendBye bool) error {
	p.mu.Lock()
	if p.calls[c.Path] != c {
		p.mu.Unlock()
		return nil
	}
	dlg := c.dialog
	c.stopKeepAlive()
	c.dialog = nil
	c.dialogID = ""
	p.mu.Unlock()
	// Release the receiver and the channel even if the peer ignores BYE.
	var closeErr error
	if c.sessionID != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		closeErr = p.closeMedia(ctx, c)
		cancel()
	}
	p.mu.Lock()
	if closeErr == nil {
		delete(p.calls, c.Path)
	} else {
		c.retryClose = true
	}
	p.mu.Unlock()
	var byeErr error
	if dlg != nil && sendBye {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		byeErr = dlg.Bye(ctx)
		cancel()
	}
	return errors.Join(closeErr, byeErr)
}

func (p *platform) stopAll(deviceID string) {
	p.mu.Lock()
	for id, t := range p.talks {
		if deviceID == "" || id == deviceID {
			t.cancel()
		}
	}
	var calls []*call
	for _, c := range p.calls {
		if deviceID == "" || c.Device == deviceID {
			c.disableRecovery()
			calls = append(calls, c)
		}
	}
	p.mu.Unlock()
	var wg sync.WaitGroup
	for _, c := range calls {
		wg.Go(func() {
			if err := p.stop(c, true); err != nil {
				log.Print(err)
			}
		})
	}
	wg.Wait()
}
