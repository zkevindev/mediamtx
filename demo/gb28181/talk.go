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
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
)

// Talk combines an independent Play session for listening with a Broadcast
// session for speaking. Only one reverse INVITE per registered device is
// allowed since some devices use their own ID as From for every channel.
type talkSession struct {
	target
	sn     string
	conn   *net.UDPConn
	codec  string
	pt     uint8
	ctx    context.Context
	cancel context.CancelFunc
	ready  chan struct{}

	// Guarded by p.mu until ready is closed.
	listener *net.TCPListener
	accepted bool
	dialog   *sipgo.DialogServerSession
	remote   netip.AddrPort
	ssrc     uint32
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
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP(p.ip)})
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	defer conn.Close()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	t := &talkSession{
		target: dst, sn: fmt.Sprint(p.serial.Add(1)), conn: conn,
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
	if err = p.sendXML(ctx, dst, notify); err != nil {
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
	err = t.stream(w, r.Body)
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

// 160 G.711 samples per 20 ms. Pace file uploads as well as live bodies.
func (t *talkSession) stream(w http.ResponseWriter, body io.Reader) error {
	var tcp *net.TCPConn
	if l := t.listener; l != nil {
		if err := l.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			return err
		}
		for {
			c, err := l.AcceptTCP()
			if err != nil {
				return err
			}
			if c.RemoteAddr().(*net.TCPAddr).AddrPort().Addr().Unmap() == t.remote.Addr() {
				tcp = c
				break
			}
			c.Close()
		}
		l.Close()
		defer tcp.Close()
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
			_, err = t.conn.WriteToUDPAddrPort(raw, t.remote)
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
	tcp    bool
}

func (t *talkSession) talkOffer(body []byte, peer string) (audioOffer, error) {
	invalid := errors.New("expected matching G.711 audio on the registered IP")
	pt := strconv.Itoa(int(t.pt))
	var desc sdp.SessionDescription
	var lines []string
	var ssrc uint32
	for line := range strings.SplitSeq(string(body), "\n") {
		line = strings.TrimSpace(line)
		if y, ok := strings.CutPrefix(line, "y="); ok {
			id, err := strconv.ParseUint(y, 10, 32)
			if err != nil {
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
	if err != nil || c == nil || c.Address == nil || c.Address.Address != src.Addr().String() ||
		name.Media != "audio" || name.Port.Value < 1 || name.Port.Value > 65535 ||
		!slices.Contains(name.Formats, pt) {
		return audioOffer{}, invalid
	}
	setup := ""
	for _, attrs := range [][]sdp.Attribute{desc.Attributes, m.Attributes} {
		for _, a := range attrs {
			switch a.Key {
			case "sendonly", "inactive":
				return audioOffer{}, invalid
			case "setup":
				setup = a.Value
			case "rtpmap":
				fields := strings.Fields(a.Value)
				if len(fields) > 0 && fields[0] == pt && (len(fields) != 2 ||
					!strings.EqualFold(strings.TrimSuffix(fields[1], "/1"), t.codec+"/8000")) {
					return audioOffer{}, invalid
				}
			}
		}
	}
	proto := strings.Join(name.Protos, "/")
	tcp := proto == "TCP/RTP/AVP"
	if (!tcp && proto != "RTP/AVP") || (tcp && setup != "active") {
		return audioOffer{}, invalid
	}
	if ssrc == 0 {
		ssrc = 1 + rand.Uint32N(999999999)
	}
	return audioOffer{remote: netip.AddrPortFrom(src.Addr(), uint16(name.Port.Value)), ssrc: ssrc, tcp: tcp}, nil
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
			candidate.matches(req) && candidate.accepted && candidate.dialog == nil && candidate.ctx.Err() == nil {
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
	port := t.conn.LocalAddr().(*net.UDPAddr).Port
	var l *net.TCPListener
	if offer.tcp {
		l, err = net.ListenTCP("tcp4", &net.TCPAddr{IP: net.ParseIP(p.ip)})
		if err != nil {
			t.cancel()
			reply(req, tx, 500, "Audio listener unavailable")
			return
		}
		context.AfterFunc(t.ctx, func() { l.Close() })
		proto, extra = "TCP/RTP/AVP", "a=setup:passive\r\na=connection:new\r\n"
		port = l.Addr().(*net.TCPAddr).Port
	}
	dlg, err := p.ua.ReadInvite(req, tx)
	if err != nil {
		t.cancel()
		reply(req, tx, 400, "Invalid INVITE")
		return
	}
	p.mu.Lock()
	if p.talks[t.device] != t || t.dialog != nil || t.ctx.Err() != nil {
		p.mu.Unlock()
		reply(req, tx, 486, "Busy")
		return
	}
	t.dialog, t.remote, t.ssrc, t.listener = dlg, offer.remote, offer.ssrc, l
	p.mu.Unlock()
	answer := fmt.Sprintf("v=0\r\no=%s 0 0 IN IP4 %s\r\ns=Play\r\nc=IN IP4 %s\r\nt=0 0\r\n"+
		"m=audio %d %s %d\r\na=sendonly\r\na=rtpmap:%d %s/8000\r\n%sy=%010d\r\n",
		p.id, p.ip, p.ip, port, proto, t.pt, t.pt, t.codec, extra, offer.ssrc)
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
	if t := p.talkDialog(req); t != nil && req.CSeq() != nil && t.dialog.LoadState() == sip.DialogStateEstablished {
		_ = t.dialog.ReadAck(req, tx)
	}
}
