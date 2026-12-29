package main

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"time"

	"github.com/emiago/sipgo/sip"
)

// GB 35114-2017 C.5.3 and C.6.3. The signed SIP 200 and the device's
// separate execution report can arrive in either order.
type securityControl struct {
	command, sn string
	cancel      context.CancelFunc
	done        chan struct{}
	result      string // written once under p.mu, published by closing done
}

// Called under p.mu when the signing session is removed or replaced.
func (d *device) cancelControls() {
	for _, c := range d.controls {
		c.cancel()
	}
	d.controls = nil
}

func (p *platform) controlSecurity(w http.ResponseWriter, r *http.Request) {
	t, ok := p.target(w, r)
	if !ok {
		return
	}
	if typ, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || typ != "application/json" {
		http.Error(w, "expected application/json", http.StatusUnsupportedMediaType)
		return
	}
	var cmd struct {
		Feature string `json:"feature"`
		Action  string `json:"action"`
	}
	if !readCommand(w, r, &cmd) {
		return
	}
	command := map[string]string{"signature": "SignatureControl", "encryption": "EncryptionControl"}[cmd.Feature]
	action := map[string]string{"start": "Start", "stop": "Stop"}[cmd.Action]
	if command == "" || action == "" {
		http.Error(w, "expected signature or encryption and start or stop", http.StatusBadRequest)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	p.mu.Lock()
	d := p.devices[t.device]
	if d == nil || d.Addr != t.addr || d.Transport != t.transport || !time.Now().Before(d.Expires) {
		p.mu.Unlock()
		http.Error(w, "registration changed", http.StatusConflict)
		return
	}
	if d.controls[t.channel] != nil {
		p.mu.Unlock()
		http.Error(w, "security command in progress", http.StatusConflict)
		return
	}
	if d.controls == nil {
		d.controls = make(map[string]*securityControl)
	}
	sn := p.serial.Add(1)
	if sn == 0 {
		sn = p.serial.Add(1)
	}
	c := &securityControl{command: command, sn: fmt.Sprint(sn), cancel: cancel, done: make(chan struct{})}
	d.controls[t.channel] = c
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		if d.controls[t.channel] == c {
			delete(d.controls, t.channel)
		}
		p.mu.Unlock()
	}()

	body := fmt.Sprintf("<Control><CmdType>%s</CmdType><SN>%s</SN><DeviceID>%s</DeviceID>"+
		"<ControlCmd>%s</ControlCmd></Control>", command, c.sn, t.channel, action)
	res, err := p.doXML(ctx, t, body)
	if errors.Is(err, context.DeadlineExceeded) {
		http.Error(w, "security command acknowledgement timed out", http.StatusGatewayTimeout)
		return
	}
	if err != nil || res.StatusCode != 200 || len(res.Body()) != 0 {
		http.Error(w, "missing valid security command acknowledgement", http.StatusBadGateway)
		return
	}
	select {
	case <-c.done:
	case <-ctx.Done():
	}
	if ctx.Err() == context.DeadlineExceeded {
		http.Error(w, "security command result timed out", http.StatusGatewayTimeout)
		return
	}
	if ctx.Err() != nil {
		http.Error(w, "security command canceled", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if c.result != "OK" {
		w.WriteHeader(http.StatusBadGateway)
	}
	json.NewEncoder(w).Encode(map[string]any{
		"command": command, "action": action, "sn": c.sn, "result": c.result, "mediaVerified": false,
	})
}

func (p *platform) securityResponse(req *sip.Request, tx sip.ServerTransaction) {
	signed, ok := tx.(*signedServerTx)
	if !ok || !p.securityControls || req.From() == nil {
		reply(req, tx, 403, "Authenticated security control required")
		return
	}
	headers := req.GetHeaders("Content-Type")
	if len(headers) != 1 || len(req.Body()) > 4096 {
		reply(req, tx, 400, "Invalid security response")
		return
	}
	if typ, _, err := mime.ParseMediaType(headers[0].Value()); err != nil || typ != "application/manscdp+xml" {
		reply(req, tx, 400, "Invalid security response type")
		return
	}

	// The general MESSAGE decoder keeps the last value of each field.
	// Require exactly one unambiguous report before completing a command.
	var msg struct {
		XMLName                       xml.Name `xml:"Response"`
		CmdType, SN, DeviceID, Result []string
	}
	dec := mansDecoder(req.Body())
	if dec.Decode(&msg) != nil || dec.Decode(&struct{}{}) != io.EOF || len(msg.CmdType) != 1 ||
		len(msg.SN) != 1 || len(msg.DeviceID) != 1 || len(msg.Result) != 1 ||
		(msg.Result[0] != "OK" && msg.Result[0] != "ERROR") {
		reply(req, tx, 400, "Invalid security response")
		return
	}
	ch := msg.DeviceID[0]
	p.mu.Lock()
	d := p.devices[signed.device]
	from := req.From().Address.User
	if d != nil && d.Addr == req.Source() && d.Transport == req.Transport() &&
		time.Now().Before(d.Expires) && (from == signed.device || from == ch) {
		if c := d.controls[ch]; c != nil && c.command == msg.CmdType[0] && c.sn == msg.SN[0] && c.result == "" {
			d.LastSeen = time.Now()
			c.result = msg.Result[0]
			close(c.done)
			p.mu.Unlock()
			reply(req, tx, 200, "OK")
			return
		}
	}
	p.mu.Unlock()
	reply(req, tx, 403, "Unknown security command")
}
