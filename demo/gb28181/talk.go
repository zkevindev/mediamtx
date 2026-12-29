package main

import (
	"context"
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
	ctx    context.Context
	cancel context.CancelFunc
	ready  chan struct{}

	// Guarded by p.mu until ready is closed.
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
	if !strings.EqualFold(r.Header.Get("Content-Type"), "audio/PCMA") {
		http.Error(w, "expected audio/PCMA (8 kHz mono)", 415)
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
	t := &talkSession{target: dst, sn: fmt.Sprint(p.serial.Add(1)), conn: conn, ctx: ctx, cancel: cancel, ready: make(chan struct{})}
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
	rc := http.NewResponseController(w)
	defer rc.SetReadDeadline(time.Time{})
	pkt := rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 8, SSRC: t.ssrc, Marker: true,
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
		if _, err = t.conn.WriteToUDPAddrPort(raw, t.remote); err != nil {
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

func talkOffer(body []byte, peer string) (netip.AddrPort, uint32, error) {
	invalid := errors.New("expected PCMA/8000 over UDP to the registered IP")
	var desc sdp.SessionDescription
	var lines []string
	var ssrc uint32
	for line := range strings.SplitSeq(string(body), "\n") {
		line = strings.TrimSpace(line)
		if y, ok := strings.CutPrefix(line, "y="); ok {
			id, err := strconv.ParseUint(y, 10, 32)
			if err != nil {
				return netip.AddrPort{}, 0, invalid
			}
			ssrc = uint32(id)
		} else if line != "" && !strings.HasPrefix(line, "f=") {
			lines = append(lines, line)
		}
	}
	if desc.Unmarshal([]byte(strings.Join(lines, "\r\n")+"\r\n")) != nil || len(desc.MediaDescriptions) != 1 {
		return netip.AddrPort{}, 0, invalid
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
		strings.Join(name.Protos, "/") != "RTP/AVP" || !slices.Contains(name.Formats, "8") {
		return netip.AddrPort{}, 0, invalid
	}
	for _, attrs := range [][]sdp.Attribute{desc.Attributes, m.Attributes} {
		for _, a := range attrs {
			if a.Key == "sendonly" || a.Key == "inactive" ||
				(a.Key == "rtpmap" && strings.HasPrefix(a.Value, "8 ") && !strings.EqualFold(a.Value, "8 PCMA/8000") && !strings.EqualFold(a.Value, "8 PCMA/8000/1")) {
				return netip.AddrPort{}, 0, invalid
			}
		}
	}
	if ssrc == 0 {
		ssrc = 1 + rand.Uint32N(999999999)
	}
	return netip.AddrPortFrom(src.Addr(), uint16(name.Port.Value)), ssrc, nil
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
	remote, ssrc, err := talkOffer(req.Body(), req.Source())
	if err != nil {
		t.cancel()
		reply(req, tx, 488, "Unsupported audio offer")
		return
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
	t.dialog, t.remote, t.ssrc = dlg, remote, ssrc
	p.mu.Unlock()
	port := t.conn.LocalAddr().(*net.UDPAddr).Port
	answer := fmt.Sprintf("v=0\r\no=%s 0 0 IN IP4 %s\r\ns=Play\r\nc=IN IP4 %s\r\nt=0 0\r\n"+
		"m=audio %d RTP/AVP 8\r\na=sendonly\r\na=rtpmap:8 PCMA/8000\r\ny=%010d\r\n", p.id, p.ip, p.ip, port, ssrc)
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
