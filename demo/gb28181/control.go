package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
)

type callInfo struct {
	Device        string     `json:"device"`
	Channel       string     `json:"channel"`
	Path          string     `json:"path"`
	SSRC          string     `json:"ssrc"`
	Transport     string     `json:"transport"`
	Port          int        `json:"port"`
	Passthrough   bool       `json:"passthrough,omitempty"`
	DownloadSpeed int        `json:"downloadSpeed,omitempty"`
	RecoveredAt   *time.Time `json:"recoveredAt,omitempty"`
}

type call struct {
	callInfo
	playback            *recordRange
	recovery            *playbackProgress  // single retry, protected by p.mu
	cancelRecovery      context.CancelFunc // only during a replacement INVITE
	controlSeq          uint32             // MANSRTSP CSeq, protected by c.mu
	mu                  sync.Mutex         // serialize setup and teardown for this channel only
	addr                string
	sipTransport        string
	sessionID           string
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
	p.recordRoutes(mux)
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
	mux.HandleFunc("DELETE /devices/{device}/play/{channel}", p.closeCall("gb/"))
	return mux
}

func (p *platform) closeCall(prefix string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		c := p.calls[prefix+r.PathValue("device")+"/"+r.PathValue("channel")]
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
	if !validID.MatchString(deviceID) || !validID.MatchString(channelID) || (transport != "tcp" && transport != "udp") {
		http.Error(w, "expected 20-digit device and channel IDs and transport=udp or tcp", 400)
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
	if p.calls[path] != nil {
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
			Device: deviceID, Channel: channelID, Transport: transport, Path: path, SSRC: ssrc,
			DownloadSpeed: downloadSpeed, Passthrough: passthrough == "true",
		},
		playback: playback, addr: d.Addr, sipTransport: d.Transport,
	}
	if recoverMode == "once" {
		c.recovery = &playbackProgress{rate: 1}
	}
	c.mu.Lock()
	p.calls[path] = c
	p.mu.Unlock()
	ctx, cancel := context.WithTimeoutCause(r.Context(), 10*time.Second, sipgo.WaitAnswerForceCancelErr)
	defer cancel()
	err := p.start(ctx, c)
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
		http.Error(w, err.Error(), 502)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(c.callInfo)
}

func (p *platform) start(ctx context.Context, c *call) error {
	port, err := p.openMedia(ctx, c)
	if err != nil {
		return err
	}
	proto, extra := "RTP/AVP", ""
	if c.Transport == "tcp" {
		proto = "TCP/RTP/AVP"
		extra = "a=setup:passive\r\na=connection:new\r\n"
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
	p.mu.Lock()
	c.Port, c.dialog, c.dialogID = port, dlg, dlg.ID
	p.mu.Unlock()
	for line := range strings.SplitSeq(string(dlg.InviteResponse.Body()), "\n") {
		if y, ok := strings.CutPrefix(strings.TrimSpace(line), "y="); ok && strings.TrimLeft(y, "0") != strings.TrimLeft(c.SSRC, "0") {
			return fmt.Errorf("device answered with SSRC %s, expected %s", y, c.SSRC)
		}
	}
	log.Printf("playing %s via %s:%d SSRC %s", c.Path, c.Transport, port, c.SSRC)
	return nil
}

func (p *platform) stop(c *call, sendBye bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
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
