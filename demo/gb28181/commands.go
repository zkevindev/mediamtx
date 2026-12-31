package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/emiago/sipgo/sip"
)

type target struct {
	device, channel, addr, transport string
}

// Use the registered endpoint, never an address supplied by the HTTP client.
func (p *platform) target(w http.ResponseWriter, r *http.Request) (target, bool) {
	id, ch := r.PathValue("device"), r.PathValue("channel")
	if !validID.MatchString(id) || !validID.MatchString(ch) {
		http.Error(w, "expected 20-digit device and channel IDs", 400)
		return target{}, false
	}
	p.mu.Lock()
	d := p.devices[id]
	if d == nil || !time.Now().Before(d.Expires) || (d.CatalogComplete && d.Channels[ch].ID == "") {
		p.mu.Unlock()
		http.Error(w, "device or channel unavailable", 404)
		return target{}, false
	}
	t := target{id, ch, d.Addr, d.Transport}
	p.mu.Unlock()
	return t, true
}

func readCommand(w http.ResponseWriter, r *http.Request, body any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if dec.Decode(body) != nil || dec.Decode(new(any)) != io.EOF {
		http.Error(w, "invalid command body", 400)
		return false
	}
	return true
}

func (p *platform) doXML(ctx context.Context, t target, body string) (*sip.Response, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	encoded, err := p.xmlBody(t.device, body)
	if err != nil {
		return nil, err
	}
	req := p.request(sip.MESSAGE, t.channel, t.addr, t.transport, "Application/MANSCDP+xml", encoded)
	res, err := p.sipFor(t.device).Client.Do(ctx, req)
	if err == nil && res == nil {
		return nil, fmt.Errorf("MESSAGE transaction ended without a response")
	}
	return res, err
}

func (p *platform) sendXML(ctx context.Context, t target, body string) error {
	res, err := p.doXML(ctx, t, body)
	if err != nil {
		return err
	}
	if !res.IsSuccess() {
		return fmt.Errorf("SIP %d", res.StatusCode)
	}
	return nil
}

func (p *platform) deviceControl(ctx context.Context, t target, command string) error {
	return p.sendXML(ctx, t, fmt.Sprintf("<Control><CmdType>DeviceControl</CmdType><SN>%d</SN>"+
		"<DeviceID>%s</DeviceID>%s</Control>", p.serial.Add(1), t.channel, command))
}
