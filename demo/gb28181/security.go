package main

import (
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
)

// The media server never receives device certificates, signing keys or
// negotiated secrets. Only the tagged SIP demo implements this interface.
type signalingSecurity interface {
	register(id, peer, authorization string, expires time.Time) (int, string)
	forget(id string)
	validUntil(id string) time.Time
	verify(id string, msg sip.Message) bool
	sign(id string, msg sip.Message) error
	client(id string, ua *sipgo.DialogUA) *sipgo.DialogUA
}

func (p *platform) sipFor(id string) *sipgo.DialogUA {
	if p.security == nil {
		return p.ua
	}
	return p.security.client(id, p.ua)
}

// Resolve child-channel From addresses only within the registered endpoint.
// A channel named in an ongoing query or dialog can precede the first catalog.
func (p *platform) signalingDevice(req *sip.Request) string {
	if req.From() == nil {
		return ""
	}
	from := req.From().Address.User
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	matches := func(id string) bool {
		d := p.devices[id]
		return d != nil && d.Addr == req.Source() && d.Transport == req.Transport() && now.Before(d.Expires) &&
			(p.heartbeatTimeout == 0 || now.Sub(d.LastSeen) <= p.heartbeatTimeout)
	}
	if matches(from) {
		return from
	}
	var owner string
	var ambiguous bool
	consider := func(id, channel string) {
		if channel == from && matches(id) {
			ambiguous = ambiguous || (owner != "" && owner != id)
			owner = id
		}
	}
	for id, d := range p.devices {
		if _, ok := d.Channels[from]; ok || d.controls[from] != nil {
			consider(id, from)
		}
	}
	for _, c := range p.calls {
		consider(c.Device, c.Channel)
	}
	for _, t := range p.talks {
		consider(t.device, t.channel)
	}
	for _, q := range p.queries {
		consider(q.device, q.channel)
	}
	if ambiguous {
		return ""
	}
	return owner
}

// Wrap the transaction so that sipgo's own dialog responses (including
// reverse INVITE SDP and BYE) receive the same protection as MESSAGE.
type signedServerTx struct {
	sip.ServerTransaction
	security signalingSecurity
	device   string
}

func (t *signedServerTx) Respond(res *sip.Response) error {
	// A 200 OK to an INVITE can be sent several times from the same object.
	out := res.Clone()
	if err := t.security.sign(t.device, out); err != nil {
		return err
	}
	return t.ServerTransaction.Respond(out)
}

func authenticatedFor(tx sip.ServerTransaction, id string) bool {
	signed, ok := tx.(*signedServerTx)
	return !ok || signed.device == id
}

func (p *platform) secureHandler(next sipgo.RequestHandler) sipgo.RequestHandler {
	if p.security == nil {
		return next
	}
	return func(req *sip.Request, tx sip.ServerTransaction) {
		id := p.signalingDevice(req)
		if id == "" || !p.security.verify(id, req) {
			if !req.IsAck() {
				reply(req, tx, 403, "Invalid signaling authentication")
			}
			return
		}
		next(req, &signedServerTx{ServerTransaction: tx, security: p.security, device: id})
	}
}
