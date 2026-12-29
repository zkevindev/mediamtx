package main

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
)

// The transport names describe the platform's role, opposite to the offer.
const (
	talkUDP     = "udp"
	talkActive  = "tcp-active"
	talkPassive = "tcp-passive"
)

// Talk combines an independent Play session for listening with a Broadcast
// session for speaking. Only one reverse INVITE per registered device is
// allowed since some devices use their own ID as From for every channel.
type talkSession struct {
	target
	sn     string
	want   string
	codec  string
	pt     uint8
	ctx    context.Context
	cancel context.CancelFunc
	ready  chan struct{}

	// Negotiation is single-use. Publish the dialog under p.mu for ACK/BYE
	// and release the media to the upload handler only once ACK arrives.
	audioOffer
	udp      *net.UDPConn
	listener *net.TCPListener
	accepted bool
	inviting bool
	dialog   *sipgo.DialogServerSession
}

func (p *platform) talk(w http.ResponseWriter, r *http.Request) {
	dst, ok := p.target(w, r)
	if !ok {
		return
	}
	var pt uint8
	codec := strings.ToUpper(r.Header.Get("Content-Type"))
	switch codec {
	case "AUDIO/PCMA":
		pt = 8
	case "AUDIO/PCMU":
		pt = 0
	default:
		http.Error(w, "expected audio/PCMA or audio/PCMU (8 kHz mono)", 415)
		return
	}
	if r.ContentLength == 0 {
		http.Error(w, "empty audio", 400)
		return
	}
	want := r.URL.Query().Get("transport")
	switch want {
	case "", "auto", talkUDP, talkActive, talkPassive:
	default:
		http.Error(w, "expected transport=auto, udp, tcp-active or tcp-passive", 400)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	t := &talkSession{
		target: dst, sn: fmt.Sprint(p.serial.Add(1)), want: want,
		codec: strings.TrimPrefix(codec, "AUDIO/"), pt: pt,
		ctx: ctx, cancel: cancel, ready: make(chan struct{}),
	}
	p.mu.Lock()
	if p.talks[dst.device] != nil {
		p.mu.Unlock()
		http.Error(w, "device already in a broadcast", 409)
		return
	}
	p.talks[dst.device] = t
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		delete(p.talks, dst.device)
		p.mu.Unlock()
	}()
	notify := fmt.Sprintf("<Notify><CmdType>Broadcast</CmdType><SN>%s</SN>"+
		"<SourceID>%s</SourceID><TargetID>%s</TargetID></Notify>", t.sn, p.id, t.channel)
	if err := p.sendXML(ctx, dst, notify); err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	select {
	case <-t.ready:
	case <-ctx.Done():
		http.Error(w, "broadcast rejected or canceled", 502)
		return
	case <-time.After(10 * time.Second):
		http.Error(w, "timed out waiting for reverse INVITE and ACK", 504)
		return
	}
	w.Header().Set("X-GB28181-Transport", t.mode)
	err := t.stream(w, r.Body)
	if t.dialog.LoadState() == sip.DialogStateConfirmed {
		byeCtx, stop := context.WithTimeout(context.Background(), 3*time.Second)
		err = errors.Join(err, t.dialog.Bye(byeCtx))
		stop()
	}
	t.dialog.Close()
	if err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (t *talkSession) connectTCP() (net.Conn, error) {
	l := t.listener
	if t.mode == talkActive {
		// Reuse the port advertised in our answer. Some devices start
		// listening only after sending ACK, so allow a short startup delay.
		dialer := net.Dialer{LocalAddr: l.Addr()}
		l.Close()
		ctx, cancel := context.WithTimeout(t.ctx, 3*time.Second)
		defer cancel()
		for attempt := 0; ; attempt++ {
			conn, err := dialer.DialContext(ctx, "tcp4", t.remote.String())
			if !errors.Is(err, syscall.ECONNREFUSED) || attempt == 2 {
				return conn, err
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(200 * time.Millisecond):
			}
		}
	}
	defer l.Close()
	if err := l.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return nil, err
	}
	for {
		c, err := l.AcceptTCP()
		if err != nil {
			return nil, err
		}
		if c.RemoteAddr().(*net.TCPAddr).AddrPort().Addr().Unmap() == t.remote.Addr() {
			return c, nil
		}
		c.Close()
	}
}

// 160 G.711 samples per 20 ms. Pace file uploads as well as live bodies.
func (t *talkSession) stream(w http.ResponseWriter, body io.Reader) error {
	var tcp net.Conn
	if t.mode != talkUDP {
		var err error
		tcp, err = t.connectTCP()
		if err != nil {
			return err
		}
		defer tcp.Close()
		stop := context.AfterFunc(t.ctx, func() { tcp.Close() })
		defer stop()
	}
	rc := http.NewResponseController(w)
	defer rc.SetReadDeadline(time.Time{})
	pkt := rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: t.pt, SSRC: t.ssrc, Marker: true,
		SequenceNumber: uint16(rand.Uint32()), Timestamp: rand.Uint32()}}
	buf := make([]byte, 160)
	var next time.Time
	for {
		if t.ctx.Err() != nil {
			return t.ctx.Err()
		}
		if err := rc.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
			return err
		}
		n, err := io.ReadFull(body, buf)
		if err == io.EOF {
			return nil
		}
		if err != nil && err != io.ErrUnexpectedEOF {
			return err
		}
		if delay := time.Until(next); delay > 0 {
			select {
			case <-t.ctx.Done():
				return t.ctx.Err()
			case <-time.After(delay):
			}
		}
		if t.ctx.Err() != nil {
			return t.ctx.Err()
		}
		pkt.Payload = buf[:n]
		raw, err := pkt.Marshal()
		if err != nil {
			return err
		}
		if tcp != nil {
			// RFC 4571 frames each RTP packet with its length in network order.
			frame := binary.BigEndian.AppendUint16(nil, uint16(len(raw)))
			if err = tcp.SetWriteDeadline(time.Now().Add(3 * time.Second)); err == nil {
				_, err = tcp.Write(append(frame, raw...))
			}
		} else {
			_, err = t.udp.Write(raw)
		}
		if err != nil {
			return err
		}
		pkt.Marker = false
		pkt.SequenceNumber++
		pkt.Timestamp += uint32(n)
		// Account for scheduling jitter without bursting after a stalled upload.
		next = next.Add(20 * time.Millisecond)
		if now := time.Now(); next.Before(now) {
			next = now.Add(20 * time.Millisecond)
		}
	}
}

type audioOffer struct {
	remote netip.AddrPort
	ssrc   uint32
	mode   string
}

func (t *talkSession) talkOffer(body []byte, peer string) (audioOffer, error) {
	invalid := errors.New("expected matching G.711 audio on the registered IP")
	pt := strconv.Itoa(int(t.pt))
	var desc sdp.SessionDescription
	var lines []string
	var ssrc uint32
	for line := range strings.SplitSeq(string(body), "\n") {
		line = strings.TrimSpace(line)
		// Dahua can also advertise the GB SSRC as an SDP attribute.
		y, ok := strings.CutPrefix(line, "y=")
		if !ok {
			y, ok = strings.CutPrefix(line, "a=y:")
		}
		if ok {
			id, err := strconv.ParseUint(y, 10, 32)
			if err != nil || (ssrc != 0 && uint32(id) != ssrc) {
				return audioOffer{}, invalid
			}
			ssrc = uint32(id)
		} else if line != "" && !strings.HasPrefix(line, "f=") {
			lines = append(lines, line)
		}
	}
	if desc.Unmarshal([]byte(strings.Join(lines, "\r\n")+"\r\n")) != nil || len(desc.MediaDescriptions) != 1 {
		return audioOffer{}, invalid
	}
	m := desc.MediaDescriptions[0]
	c := m.ConnectionInformation
	if c == nil {
		c = desc.ConnectionInformation
	}
	src, err := netip.ParseAddrPort(peer)
	name := m.MediaName
	// A wildcard c= in a device offer can only refer back to its registered
	// SIP peer. Never use an arbitrary address from SDP for a media dial.
	if err != nil || !src.Addr().Is4() || c == nil || c.Address == nil || c.NetworkType != "IN" || c.AddressType != "IP4" ||
		(c.Address.Address != src.Addr().String() && c.Address.Address != "0.0.0.0") ||
		name.Media != "audio" || name.Port.Value < 1 || name.Port.Value > 65535 ||
		!slices.Contains(name.Formats, pt) {
		return audioOffer{}, invalid
	}
	setup := ""
	for _, attrs := range [][]sdp.Attribute{desc.Attributes, m.Attributes} {
		localSetup := ""
		for _, a := range attrs {
			switch a.Key {
			case "sendonly", "inactive":
				return audioOffer{}, invalid
			case "setup":
				if localSetup != "" || a.Value == "" {
					return audioOffer{}, invalid
				}
				localSetup = a.Value
			case "connection":
				if a.Value != "new" {
					return audioOffer{}, invalid
				}
			case "rtpmap":
				fields := strings.Fields(a.Value)
				if len(fields) > 0 && fields[0] == pt && (len(fields) != 2 ||
					!strings.EqualFold(strings.TrimSuffix(fields[1], "/1"), t.codec+"/8000")) {
					return audioOffer{}, invalid
				}
			}
		}
		if localSetup != "" {
			setup = localSetup
		}
	}
	mode := talkUDP
	switch strings.Join(name.Protos, "/") {
	case "TCP/RTP/AVP", "RTP/AVP/TCP":
		switch setup {
		case "active":
			mode = talkPassive
		case "passive":
			mode = talkActive
		case "actpass":
			mode = talkPassive
			if t.want == talkActive {
				mode = talkActive
			}
		default:
			return audioOffer{}, invalid
		}
	case "RTP/AVP":
		if setup != "" {
			return audioOffer{}, invalid
		}
	default:
		return audioOffer{}, invalid
	}
	if t.want != "" && t.want != "auto" && t.want != mode {
		return audioOffer{}, fmt.Errorf("device offered %s, requested %s", mode, t.want)
	}
	if ssrc == 0 {
		ssrc = 1 + rand.Uint32N(999999999)
	}
	return audioOffer{remote: netip.AddrPortFrom(src.Addr(), uint16(name.Port.Value)), ssrc: ssrc, mode: mode}, nil
}

// Only accept an offer after a matching positive Broadcast Response.
func (p *platform) talkInvite(req *sip.Request, tx sip.ServerTransaction) {
	if req.From() == nil || req.Recipient.User != p.id || req.GetHeader("Record-Route") != nil {
		reply(req, tx, 403, "Unexpected INVITE")
		return
	}
	p.mu.Lock()
	var t *talkSession
	for _, candidate := range p.talks {
		d := p.devices[candidate.device]
		if d != nil && d.Addr == candidate.addr && d.Transport == candidate.transport && time.Now().Before(d.Expires) &&
			authenticatedFor(tx, candidate.device) && candidate.matches(req) && candidate.accepted && !candidate.inviting && candidate.ctx.Err() == nil {
			candidate.inviting = true
			t = candidate
			break
		}
	}
	p.mu.Unlock()
	if t == nil {
		reply(req, tx, 403, "Broadcast required")
		return
	}
	offer, err := t.talkOffer(req.Body(), req.Source())
	if err != nil {
		t.cancel()
		reply(req, tx, 488, "Unsupported audio offer")
		return
	}
	proto, extra := "RTP/AVP", ""
	var port int
	var udp *net.UDPConn
	var l *net.TCPListener
	if offer.mode == talkUDP {
		udp, err = net.DialUDP("udp4", &net.UDPAddr{IP: net.ParseIP(p.ip)}, net.UDPAddrFromAddrPort(offer.remote))
		if err == nil {
			port = udp.LocalAddr().(*net.UDPAddr).Port
			context.AfterFunc(t.ctx, func() { udp.Close() })
		}
	} else {
		l, err = net.ListenTCP("tcp4", &net.TCPAddr{IP: net.ParseIP(p.ip)})
		if err == nil {
			port = l.Addr().(*net.TCPAddr).Port
			context.AfterFunc(t.ctx, func() { l.Close() })
		}
		proto = "TCP/RTP/AVP"
		extra = "a=setup:" + strings.TrimPrefix(offer.mode, "tcp-") + "\r\na=connection:new\r\n"
	}
	if err != nil {
		t.cancel()
		reply(req, tx, 500, "Audio transport unavailable")
		return
	}
	dlg, err := p.sipFor(t.device).ReadInvite(req, tx)
	if err != nil {
		t.cancel()
		reply(req, tx, 400, "Invalid INVITE")
		return
	}
	p.mu.Lock()
	if p.talks[t.device] != t || t.dialog != nil || t.ctx.Err() != nil {
		p.mu.Unlock()
		dlg.Close()
		reply(req, tx, 486, "Busy")
		return
	}
	t.dialog, t.audioOffer, t.udp, t.listener = dlg, offer, udp, l
	p.mu.Unlock()
	answer := fmt.Sprintf("v=0\r\no=%s 0 0 IN IP4 %s\r\ns=Play\r\nc=IN IP4 %s\r\nt=0 0\r\n"+
		"m=audio %d %s %d\r\na=sendonly\r\na=rtpmap:%d %s/8000\r\n%sy=%010d\r\n",
		p.id, p.ip, p.ip, port, proto, t.pt, t.pt, t.codec, extra, offer.ssrc)
	if t.codec == "PCMA" {
		answer += "f=v/////a/1/8/1\r\n"
	}
	stop := context.AfterFunc(t.ctx, tx.Terminate)
	defer stop()
	if err = dlg.RespondSDP([]byte(answer)); err != nil || dlg.LoadState() != sip.DialogStateConfirmed {
		t.cancel()
		dlg.Close()
		return
	}
	close(t.ready)
}

func (t *talkSession) matches(req *sip.Request) bool {
	return req.From() != nil && (req.From().Address.User == t.device || req.From().Address.User == t.channel) &&
		t.addr == req.Source() && t.transport == req.Transport()
}

func (p *platform) talkDialog(req *sip.Request) *talkSession {
	id, err := sip.DialogIDFromRequestUAS(req)
	if err != nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, t := range p.talks {
		if t.dialog != nil && t.dialog.ID == id && t.matches(req) {
			return t
		}
	}
	return nil
}

func (p *platform) talkAck(req *sip.Request, tx sip.ServerTransaction) {
	if t := p.talkDialog(req); t != nil && authenticatedFor(tx, t.device) && req.CSeq() != nil && t.dialog.LoadState() == sip.DialogStateEstablished {
		_ = t.dialog.ReadAck(req, tx)
	}
}
