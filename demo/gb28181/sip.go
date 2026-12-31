package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/xml"
	"fmt"
	"io"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/icholy/digest"
	"golang.org/x/text/encoding/simplifiedchinese"
)

type channel struct {
	ID     string `xml:"DeviceID" json:"id"`
	Name   string `xml:"Name" json:"name"`
	Status string `xml:"Status" json:"status"`
}

type alarm struct {
	Device           string `xml:"-" json:"device"`
	Serial           string `xml:"-" json:"sn,omitempty"`
	EventType        string `xml:"Info>AlarmTypeParam>EventType" json:"eventType,omitempty"`
	Longitude        string `json:"longitude,omitempty"`
	Latitude         string `json:"latitude,omitempty"`
	DeviceID         string `json:"target"`
	AlarmPriority    string `json:"priority"`
	AlarmMethod      string `json:"method"`
	AlarmTime        string `json:"time"`
	AlarmDescription string `json:"description"`
	AlarmType        string `xml:"Info>AlarmType" json:"type"`
}

type device struct {
	Version         string `json:"gbVersion,omitempty"`
	Edition         string `json:"gbEdition"`
	Transport       string `json:"transport"`
	CatalogComplete bool   `json:"catalogComplete"`
	catalogSN       string
	pending         map[string]channel
	controls        map[string]*securityControl
	Addr            string             `json:"address"`
	Expires         time.Time          `json:"expires"`
	LastSeen        time.Time          `json:"lastSeen"`
	Channels        map[string]channel `json:"channels"`
}

type challenge struct {
	digest.Challenge
	expires time.Time
}

func reply(req *sip.Request, tx sip.ServerTransaction, code int, reason string, headers ...sip.Header) {
	res := sip.NewResponseFromRequest(req, code, reason, nil)
	if req.Method == sip.REGISTER {
		res.AppendHeader(sip.NewHeader("X-GB-Ver", "3.0"))
	}
	for _, h := range headers {
		res.AppendHeader(h)
	}
	if err := tx.Respond(res); err != nil {
		log.Printf("SIP response: %v", err)
	}
}

func (p *platform) authorize(req *sip.Request, tx sip.ServerTransaction, id string) bool {
	if p.password == "" {
		return true
	}
	key := id + "@" + req.Transport() + "/" + req.Source()
	p.mu.Lock()
	ch := p.challenges[key]
	delete(p.challenges, key)
	p.mu.Unlock()
	if h := req.GetHeader("Authorization"); h != nil && time.Now().Before(ch.expires) {
		cred, err := digest.ParseCredentials(h.Value())
		if err == nil && cred.Realm == p.realm && cred.Username == id && cred.Nonce == ch.Nonce &&
			cred.URI == req.Recipient.String() {
			expected, err := digest.Digest(&ch.Challenge, digest.Options{
				Method: "REGISTER", URI: cred.URI, Username: id, Password: p.password,
			})
			if err == nil && subtle.ConstantTimeCompare([]byte(expected.Response), []byte(cred.Response)) == 1 {
				return true
			}
		}
	}
	ch = challenge{digest.Challenge{Realm: p.realm, Algorithm: "MD5", Nonce: rand.Text()}, time.Now().Add(time.Minute)}
	p.mu.Lock()
	p.challenges[key] = ch
	p.mu.Unlock()
	reply(req, tx, 401, "Unauthorized", sip.NewHeader("WWW-Authenticate", ch.String()))
	return false
}

func (p *platform) register(req *sip.Request, tx sip.ServerTransaction) {
	if req.From() == nil || !validID.MatchString(req.From().Address.User) {
		reply(req, tx, 400, "Invalid device ID")
		return
	}
	id := req.From().Address.User
	expires := "3600"
	if h := req.GetHeader("Expires"); h != nil {
		expires = h.Value()
	} else if h := req.Contact(); h != nil {
		expires = h.Params.GetOr("expires", expires)
	}
	seconds, err := strconv.ParseUint(expires, 10, 32)
	if err != nil {
		reply(req, tx, 400, "Invalid Expires")
		return
	}
	if p.security == nil && !p.authorize(req, tx, id) {
		return
	}
	// Publish the negotiated key and registration together. Expiry must
	// never discard the key of a replacement registration.
	var securityInfo string
	p.mu.Lock()
	now := time.Now()
	deadline := now.Add(time.Duration(seconds) * time.Second)
	if p.security != nil {
		if req.To() == nil || req.To().Address.User != id || len(req.GetHeaders("From")) != 1 ||
			len(req.GetHeaders("To")) != 1 || len(req.GetHeaders("Expires")) > 1 {
			p.mu.Unlock()
			reply(req, tx, 400, "Invalid registration identity or expiry")
			return
		}
		if until := p.security.validUntil(id); seconds > 0 && until.Before(deadline) {
			if until.Sub(now) < time.Second {
				p.mu.Unlock()
				reply(req, tx, 403, "Registration failed")
				return
			}
			seconds = uint64(until.Sub(now) / time.Second)
			expires = strconv.FormatUint(seconds, 10)
			deadline = now.Add(time.Duration(seconds) * time.Second)
		}
		var auth string
		h := req.GetHeaders("Authorization")
		if len(h) > 1 {
			p.mu.Unlock()
			reply(req, tx, 400, "Ambiguous Authorization")
			return
		}
		if len(h) == 1 {
			auth = h[0].Value()
		}
		code, value := p.security.register(id, req.Transport()+"/"+req.Source(), auth, deadline)
		if code != 200 {
			p.mu.Unlock()
			if code == 401 {
				reply(req, tx, 401, "Unauthorized", sip.NewHeader("WWW-Authenticate", value))
			} else {
				reply(req, tx, code, "Registration failed")
			}
			return
		}
		securityInfo = value
	}
	if seconds == 0 {
		p.stats.Unregistrations++
		p.removeDevice(id)
	} else {
		p.stats.Registrations++
		d := p.devices[id]
		if d == nil {
			d = &device{Channels: make(map[string]channel)}
			p.devices[id] = d
		}
		if t := p.talks[id]; t != nil && !t.matches(req) {
			t.cancel()
		}
		d.cancelControls()
		d.Version, d.Edition = registrationVersion(req, p.gbFallback)
		d.Transport = req.Transport()
		d.Addr, d.LastSeen, d.Expires = req.Source(), now, deadline
	}
	p.mu.Unlock()
	if p.security != nil {
		now = now.UTC()
	}
	headers := []sip.Header{sip.NewHeader("Expires", expires), sip.NewHeader("Date", now.Format("2006-01-02T15:04:05.000"))}
	if securityInfo != "" {
		headers = append(headers, sip.NewHeader("SecurityInfo", securityInfo))
	}
	if h := req.Contact(); h != nil {
		headers = append(headers, sip.HeaderClone(h))
	}
	reply(req, tx, 200, "OK", headers...)
	log.Printf("REGISTER %s from %s, expires %ds", id, req.Source(), seconds)
	if seconds == 0 {
		p.stopAll(id)
	}
}

// Called with p.mu held.
func (p *platform) removeDevice(id string) {
	if d := p.devices[id]; d != nil {
		d.cancelControls()
	}
	delete(p.devices, id)
	if p.security != nil {
		p.security.forget(id)
	}
}

func (p *platform) expire(now time.Time) {
	p.mu.Lock()
	var expired []string
	for id, d := range p.devices {
		if now.After(d.Expires) || (p.heartbeatTimeout > 0 && now.Sub(d.LastSeen) > p.heartbeatTimeout) {
			p.removeDevice(id)
			expired = append(expired, id)
			p.stats.Expirations++
		}
	}
	for key, ch := range p.challenges {
		if now.After(ch.expires) {
			delete(p.challenges, key)
		}
	}
	p.mu.Unlock()
	for _, id := range expired {
		p.stopAll(id)
	}
}

func mansDecoder(body []byte) *xml.Decoder {
	decoder := xml.NewDecoder(bytes.NewReader(body))
	decoder.CharsetReader = func(label string, r io.Reader) (io.Reader, error) {
		switch strings.ToLower(label) {
		case "gb2312", "gbk", "gb18030":
			return simplifiedchinese.GB18030.NewDecoder().Reader(r), nil
		default:
			return nil, fmt.Errorf("unsupported charset %s", label)
		}
	}
	return decoder
}

func (p *platform) message(req *sip.Request, tx sip.ServerTransaction) {
	var msg struct {
		RootType   string `xml:"AlarmType"`
		XMLName    xml.Name
		CmdType    string
		NotifyType string
		Result     string
		Records    []recording `xml:"RecordList>Item"`
		alarm
		SN     string
		SumNum *int
		Items  []channel `xml:"DeviceList>Item"`
	}
	if err := mansDecoder(req.Body()).Decode(&msg); err != nil {
		reply(req, tx, 400, "Invalid XML")
		return
	}
	if msg.CmdType == "SignatureControl" || msg.CmdType == "EncryptionControl" {
		p.securityResponse(req, tx)
		return
	}
	if msg.CmdType == "MediaStatus" && msg.XMLName.Local == "Notify" {
		p.playbackStatus(req, tx, msg.DeviceID, msg.NotifyType)
		return
	}
	p.mu.Lock()
	if msg.CmdType == "Broadcast" && msg.XMLName.Local == "Response" {
		for _, t := range p.talks {
			if authenticatedFor(tx, t.device) && t.sn == msg.SN && (t.channel == msg.DeviceID || t.device == msg.DeviceID) && t.matches(req) {
				if msg.Result == "OK" {
					t.accepted = true
				} else {
					t.cancel()
				}
				p.mu.Unlock()
				reply(req, tx, 200, "OK")
				return
			}
		}
		p.mu.Unlock()
		reply(req, tx, 403, "Unknown broadcast")
		return
	}
	if msg.CmdType == "RecordInfo" && msg.XMLName.Local == "Response" {
		q := p.queries[msg.SN]
		if q == nil || !authenticatedFor(tx, q.device) || q.channel != msg.DeviceID || req.From() == nil ||
			(req.From().Address.User != q.device && req.From().Address.User != q.channel) ||
			q.addr != req.Source() || q.transport != req.Transport() {
			p.mu.Unlock()
			reply(req, tx, 403, "Unknown record query")
			return
		}
		d := p.devices[q.device]
		if d == nil || d.Addr != q.addr || d.Transport != q.transport || !time.Now().Before(d.Expires) {
			p.mu.Unlock()
			reply(req, tx, 403, "Registration required")
			return
		}
		d.LastSeen = time.Now()
		q.add(msg.SumNum, msg.Records, msg.Result)
		p.mu.Unlock()
		reply(req, tx, 200, "OK")
		return
	}
	id := msg.DeviceID
	if msg.CmdType == "Alarm" && req.From() != nil {
		id = req.From().Address.User
	}
	d := p.devices[id]
	if !authenticatedFor(tx, id) || d == nil || d.Addr != req.Source() || d.Transport != req.Transport() ||
		(id != msg.DeviceID && d.Channels[msg.DeviceID].ID == "") || time.Now().After(d.Expires) {
		p.mu.Unlock()
		reply(req, tx, 403, "Registration required")
		return
	}
	d.LastSeen = time.Now()
	changed := false
	switch msg.CmdType {
	case "Keepalive":
		p.stats.Heartbeats++
	case "Catalog":
		p.stats.Catalogs++
		d.addCatalog(msg.SN, msg.SumNum, msg.Items)
	case "Alarm":
		if msg.XMLName.Local == "Notify" {
			msg.Device, msg.Serial = id, msg.SN
			if msg.AlarmType == "" {
				msg.AlarmType = msg.RootType
			}
			changed = p.addAlarm(msg.alarm)
		}
	}
	p.mu.Unlock()
	reply(req, tx, 200, "OK")
	if changed && p.alarmFile != "" {
		if err := p.saveAlarms(); err != nil {
			log.Printf("persist alarms: %v", err)
		}
	}
	if msg.CmdType == "Alarm" && msg.XMLName.Local == "Notify" && msg.SN != "" {
		if _, err := strconv.ParseUint(msg.SN, 10, 32); err == nil {
			body := fmt.Sprintf("<Response><CmdType>Alarm</CmdType><SN>%s</SN><DeviceID>%s</DeviceID>"+
				"<Result>OK</Result></Response>", msg.SN, msg.DeviceID)
			if err := p.sendXML(context.Background(), target{id, id, req.Source(), req.Transport()}, body); err != nil {
				log.Printf("alarm response to %s: %v", id, err)
			}
		}
	}
}

// Keep the last complete snapshot visible while fragments are arriving.
func (d *device) addCatalog(sn string, total *int, items []channel) {
	if d.pending == nil || (sn != "" && sn != d.catalogSN) {
		return
	}
	for _, item := range items {
		if validID.MatchString(item.ID) {
			d.pending[item.ID] = item
		}
	}
	if total == nil {
		// Older devices omit SumNum. Merge these without claiming completeness.
		for id, item := range d.pending {
			d.Channels[id] = item
		}
		d.CatalogComplete = false
	} else if len(d.pending) == *total {
		d.Channels = d.pending
		d.pending = nil
		d.CatalogComplete = true
	}
}

func (p *platform) request(method sip.RequestMethod, id, addr, transport, typ, body string) *sip.Request {
	req := sip.NewRequest(method, sip.Uri{Scheme: "sip", User: id, Host: p.realm})
	req.SetDestination(addr)
	req.SetTransport(transport)
	req.AppendHeader(sip.NewHeader("Content-Type", typ))
	req.SetBody([]byte(body))
	return req
}

func (p *platform) catalog(ctx context.Context, id, addr, transport, sn string) error {
	body := fmt.Sprintf("<Query><CmdType>Catalog</CmdType><SN>%s</SN><DeviceID>%s</DeviceID></Query>", sn, id)
	res, err := p.doXML(ctx, target{id, id, addr, transport}, body)
	if err != nil {
		return err
	}
	if !res.IsSuccess() {
		return fmt.Errorf("catalog: SIP %d", res.StatusCode)
	}
	return nil
}

// Called under p.mu for both manual and automatic requests.
func (c *call) reserveKeyFrame(now time.Time) bool {
	if now.Sub(c.lastKeyFrameRequest) < 2*time.Second {
		return false
	}
	c.lastKeyFrameRequest = now
	c.keyFrameRequested = true
	return true
}

func (p *platform) requestKeyFrame(ctx context.Context, c *call) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return p.deviceControl(ctx, target{c.Device, c.Channel, c.addr, c.sipTransport}, "<IFrameCmd>Send</IFrameCmd>")
}

func (p *platform) bye(req *sip.Request, tx sip.ServerTransaction) {
	if t := p.talkDialog(req); t != nil && authenticatedFor(tx, t.device) && req.CSeq() != nil {
		if err := t.dialog.ReadBye(req, tx); err != nil {
			reply(req, tx, 400, "Invalid BYE")
			return
		}
		t.cancel()
		return
	}
	id, err := sip.DialogIDFromRequestUAC(req)
	if err == nil {
		p.mu.Lock()
		for _, c := range p.calls {
			if c.dialogID == id && c.addr == req.Source() && authenticatedFor(tx, c.Device) {
				dlg := c.dialog
				c.dialog, c.dialogID = nil, ""
				p.mu.Unlock()
				if err = dlg.ReadBye(req, tx); err != nil {
					log.Print(err)
				}
				if err = p.stop(c, false); err != nil {
					log.Print(err)
				}
				return
			}
		}
		p.mu.Unlock()
	}
	reply(req, tx, 481, "Call Does Not Exist")
}
