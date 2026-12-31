// Command cascade accepts direct UDP live INVITEs from trusted test peers.
// It neither registers with upstream platforms nor exposes arbitrary paths.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"

	"github.com/bluenviron/mediamtx/demo/gb28181/internal/mediaapi"
)

type route struct {
	Peer     string
	Platform string
	Channel  string
	Stream   string
}

type session struct {
	dialog *sipgo.DialogServerSession
	sender string
	peer   string
}

type bridge struct {
	ua          *sipgo.DialogUA
	api, ip, id string
	routes      []route
	mu          sync.Mutex
	calls       map[string]*session
	closed      bool
}

func (b *bridge) close(s *session) {
	b.mu.Lock()
	if b.calls[s.dialog.ID] != s {
		b.mu.Unlock()
		return
	}
	delete(b.calls, s.dialog.ID)
	b.mu.Unlock()
	defer s.dialog.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	status, err := mediaapi.Call(ctx, b.api, http.MethodPost, "gb28181/send/close", map[string]string{"id": s.sender}, nil)
	if err != nil && status != 404 {
		log.Printf("close sender %s: %v", s.sender, err)
	}
}

// If a source disappears the media server tears down its senders. Do not
// mistake a temporary Control API outage for an ended stream.
func (b *bridge) reconcile(ctx context.Context) {
	b.mu.Lock()
	var active []*session
	for _, s := range b.calls {
		if s.dialog.LoadState() == sip.DialogStateConfirmed {
			active = append(active, s)
		}
	}
	b.mu.Unlock()
	for _, s := range active {
		if ctx.Err() != nil {
			return
		}
		check, cancel := context.WithTimeout(ctx, 2*time.Second)
		status, _ := mediaapi.Call(check, b.api, http.MethodGet, "gb28181/send/get/"+s.sender, nil, nil)
		cancel()
		if status == http.StatusNotFound {
			bye, stop := context.WithTimeout(ctx, 2*time.Second)
			_ = s.dialog.Bye(bye)
			stop()
			b.close(s)
		}
	}
}

func (b *bridge) find(req *sip.Request) *session {
	id, err := sip.DialogIDFromRequestUAS(req)
	if err != nil || req.CSeq() == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.calls[id]
	if s == nil || s.peer != req.Source() {
		return nil
	}
	return s
}

func (b *bridge) invite(req *sip.Request, tx sip.ServerTransaction) {
	reject := func(code int, msg string) { _ = tx.Respond(sip.NewResponseFromRequest(req, code, msg, nil)) }
	stream := ""
	for _, r := range b.routes {
		if r.Peer == req.Source() && req.From() != nil && r.Platform == req.From().Address.User && r.Channel == req.Recipient.User {
			stream = r.Stream
			break
		}
	}
	if stream == "" || req.GetHeader("Record-Route") != nil {
		reject(403, "Unknown route")
		return
	}
	peer, err := netip.ParseAddrPort(req.Source())
	if err != nil {
		reject(400, "Bad peer")
		return
	}
	port, ssrc, ok := offer(string(req.Body()), peer.Addr())
	if !ok {
		reject(488, "Expected live PS over UDP")
		return
	}
	dlg, err := b.ua.ReadInvite(req, tx)
	if err != nil {
		reject(400, "Invalid INVITE")
		return
	}
	remote := netip.AddrPortFrom(peer.Addr(), port)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	var out struct {
		ID        string
		LocalPort int
	}
	_, err = mediaapi.Call(ctx, b.api, http.MethodPost, "gb28181/send/open", map[string]any{
		"stream": stream, "ssrc": ssrc, "remoteAddr": remote.String(), "transport": "udp",
	}, &out)
	if err != nil || out.ID == "" {
		reject(503, "Media unavailable")
		dlg.Close()
		return
	}
	s := &session{dialog: dlg, peer: req.Source(), sender: out.ID}
	b.mu.Lock()
	b.calls[dlg.ID] = s
	closed := b.closed
	b.mu.Unlock()
	if closed {
		b.close(s)
		return
	}
	body := fmt.Sprintf("v=0\r\no=%s 0 0 IN IP4 %s\r\ns=Play\r\nc=IN IP4 %s\r\nt=0 0\r\nm=video %d RTP/AVP 96\r\na=sendonly\r\na=rtpmap:96 PS/90000\r\ny=%s\r\n", b.id, b.ip, b.ip, out.LocalPort, ssrc)
	stop := context.AfterFunc(ctx, tx.Terminate)
	defer stop()
	if err := dlg.RespondSDP([]byte(body)); err != nil || dlg.LoadState() != sip.DialogStateConfirmed {
		b.close(s)
	}
}

func offer(body string, host netip.Addr) (uint16, string, bool) {
	var port uint16
	var ssrc string
	var play, ps bool
	for line := range strings.SplitSeq(body, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "s="):
			play = line == "s=Play"
		case strings.HasPrefix(line, "c="):
			if line != "c=IN IP4 "+host.String() {
				return 0, "", false
			}
		case strings.HasPrefix(line, "m="):
			f := strings.Fields(line)
			if port != 0 || len(f) < 4 || f[0] != "m=video" || f[2] != "RTP/AVP" || f[3] != "96" {
				return 0, "", false
			}
			n, err := strconv.ParseUint(f[1], 10, 16)
			if err != nil || n == 0 {
				return 0, "", false
			}
			port = uint16(n)
		case strings.EqualFold(line, "a=rtpmap:96 PS/90000"):
			ps = true
		case strings.HasPrefix(line, "y="):
			v, err := strconv.ParseUint(line[2:], 10, 32)
			if err != nil || v == 0 || ssrc != "" || len(line) > 12 {
				return 0, "", false
			}
			ssrc = fmt.Sprintf("%010d", v)
		}
	}
	return port, ssrc, play && ps && port != 0 && ssrc != ""
}

func main() {
	var b bridge
	var file string
	var port int
	flag.StringVar(&file, "routes", "", "JSON array of trusted routes")
	flag.StringVar(&b.ip, "ip", "127.0.0.1", "local SIP and advertised media IPv4")
	flag.IntVar(&port, "port", 5062, "SIP UDP port")
	flag.StringVar(&b.id, "id", "34020000002000000002", "local platform ID")
	flag.StringVar(&b.api, "mtx", "http://127.0.0.1:9997", "Control API")
	flag.Parse()
	raw, err := os.ReadFile(file)
	if err != nil {
		log.Fatal(err)
	}
	valid := regexp.MustCompile("^[0-9]{20}$")
	if json.Unmarshal(raw, &b.routes) != nil || len(b.routes) == 0 || !valid.MatchString(b.id) || net.ParseIP(b.ip).To4() == nil {
		log.Fatal("invalid route file or platform")
	}
	for _, r := range b.routes {
		addr, e := netip.ParseAddrPort(r.Peer)
		if e != nil || !addr.Addr().Is4() || addr.Port() == 0 || !valid.MatchString(r.Channel) || !valid.MatchString(r.Platform) || r.Stream == "" {
			log.Fatal("invalid peer, channel, platform or stream")
		}
	}
	b.calls = make(map[string]*session)
	ua, err := sipgo.NewUA(sipgo.WithUserAgent(b.id))
	if err != nil {
		log.Fatal(err)
	}
	defer ua.Close()
	srv, err := sipgo.NewServer(ua)
	if err != nil {
		log.Fatal(err)
	}
	client, err := sipgo.NewClient(ua)
	if err != nil {
		log.Fatal(err)
	}
	b.ua = &sipgo.DialogUA{Client: client, RewriteContact: true, ContactHDR: sip.ContactHeader{Address: sip.Uri{Scheme: "sip", User: b.id, Host: b.ip, Port: port}}}
	srv.OnInvite(b.invite)
	srv.OnAck(func(req *sip.Request, tx sip.ServerTransaction) {
		if s := b.find(req); s != nil {
			_ = s.dialog.ReadAck(req, tx)
		}
	})
	srv.OnBye(func(req *sip.Request, tx sip.ServerTransaction) {
		if s := b.find(req); s != nil && s.dialog.ReadBye(req, tx) == nil {
			b.close(s)
			return
		}
		_ = tx.Respond(sip.NewResponseFromRequest(req, 481, "Unknown dialog", nil))
	})
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	conn, err := net.ListenPacket("udp4", net.JoinHostPort(b.ip, strconv.Itoa(port)))
	if err != nil {
		log.Fatal(err)
	}
	defer conn.Close()
	go func() {
		if err := srv.ServeUDP(conn); err != nil && ctx.Err() == nil {
			log.Print(err)
			cancel()
		}
	}()
	log.Print("cascade ready")
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		select {
		case <-ticker.C:
			b.reconcile(ctx)
		case <-ctx.Done():
		}
	}
	b.mu.Lock()
	b.closed = true
	var active []*session
	for _, s := range b.calls {
		active = append(active, s)
	}
	b.mu.Unlock()
	for _, s := range active {
		b.close(s)
	}
}
