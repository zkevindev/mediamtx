// Command gb28181 is a small SIP platform for testing MediaMTX on a trusted network.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
)

var validID = regexp.MustCompile(`^[0-9]{20}$`)

type config struct {
	gbFallback                                                 string
	webhookSecret                                              string
	demandIdle                                                 time.Duration
	securityCheck, securityControls                            bool
	securityDir, securityTrust                                 string
	alarmFile                                                  string
	id, realm, ip, mediaIP, mediaAddr, api, httpAddr, password string
	sipPort                                                    int
	activeSDPPort                                              int
	mediaTimeout                                               uint
	heartbeatTimeout                                           time.Duration
}

type platform struct {
	demandCtx  context.Context
	demandWG   sync.WaitGroup
	downloads  []downloadJob
	seenEvents map[string]time.Time
	config
	security signalingSecurity
	ua       *sipgo.DialogUA
	serial   atomic.Uint32
	moving   sync.Map // device/channel with a pending PTZ stop

	mu          sync.Mutex
	talks       map[string]*talkSession
	stats       statistics
	alarms      []alarm
	alarmFileMu sync.Mutex
	queries     map[string]*recordQuery
	devices     map[string]*device
	challenges  map[string]challenge
	calls       map[string]*call
}

func main() {
	var c config
	flag.StringVar(&c.id, "id", "34020000002000000001", "platform SIP ID")
	flag.StringVar(&c.realm, "realm", "3402000000", "SIP domain")
	flag.StringVar(&c.ip, "ip", "127.0.0.1", "local SIP IPv4 address reachable by devices")
	flag.IntVar(&c.sipPort, "sip-port", 5060, "SIP UDP and TCP port")
	flag.DurationVar(&c.heartbeatTimeout, "heartbeat-timeout", 3*time.Minute, "maximum SIP inactivity before expiry (0 disables)")
	flag.UintVar(&c.mediaTimeout, "media-timeout", 30, "seconds without matching RTP before closing a call (0 disables)")
	flag.StringVar(&c.mediaIP, "media-ip", "", "MediaMTX IPv4 address in SDP (defaults to -ip)")
	flag.StringVar(&c.mediaAddr, "media-bind", "0.0.0.0:30000", "shared MediaMTX listener address")
	flag.IntVar(&c.activeSDPPort, "active-sdp-port", 30000, "advertised video port for active TCP offers only")
	flag.StringVar(&c.api, "mtx", "http://127.0.0.1:9997", "MediaMTX Control API base URL")
	flag.StringVar(&c.httpAddr, "http", "127.0.0.1:18080", "local control HTTP address")
	flag.StringVar(&c.alarmFile, "alarm-file", "", "optional JSON file for the last 100 alarms")
	flag.StringVar(&c.securityDir, "experimental-gb35114", "", "experimental GB 35114 SM2 signaling certificate directory (requires -tags gb35114)")
	flag.StringVar(&c.securityTrust, "gb35114-trust", "", "optional GB 35114 local CA and CRL directory (requires -experimental-gb35114)")
	flag.BoolVar(&c.securityCheck, "gb35114-check", false, "check the GB 35114 certificate files and exit without opening listeners")
	flag.BoolVar(&c.securityControls, "gb35114-media-controls", false, "allow experimental signed video signature/encryption commands on test devices")
	flag.DurationVar(&c.demandIdle, "demand-idle", 10*time.Second, "idle delay for automatic live calls")
	flag.StringVar(&c.gbFallback, "gb-fallback", "auto", "edition for devices without X-GB-Ver (auto, 2011, 2016, 2022)")
	flag.Parse()
	switch c.gbFallback {
	case "auto", "2011", "2016", "2022":
	default:
		log.Fatal("invalid gb-fallback")
	}
	c.webhookSecret = os.Getenv("GB28181_WEBHOOK_SECRET")
	if c.activeSDPPort < 1 || c.activeSDPPort > 65535 {
		log.Fatal("active-sdp-port must be between 1 and 65535")
	}
	if uint64(c.mediaTimeout) > 1<<32-1 || c.heartbeatTimeout < 0 || c.demandIdle <= 0 {
		log.Fatal("invalid timeout")
	}
	c.password = os.Getenv("GB28181_PASSWORD")
	if c.mediaIP == "" {
		c.mediaIP = c.ip
	}
	if !validID.MatchString(c.id) || !regexp.MustCompile(`^[0-9]{10}$`).MatchString(c.realm) {
		log.Fatal("expected a 20-digit platform ID and 10-digit realm")
	}
	for _, addr := range []string{c.ip, c.mediaIP} {
		if ip := net.ParseIP(addr); ip.To4() == nil || ip.IsUnspecified() {
			log.Fatal("use a reachable IPv4 address for -ip and -media-ip")
		}
	}
	if c.password == "" && c.securityDir == "" {
		log.Print("GB28181_PASSWORD unset: registration authentication disabled for testing")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, c); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, c config) error {
	var security signalingSecurity
	if (c.securityCheck || c.securityTrust != "" || c.securityControls) && c.securityDir == "" {
		return fmt.Errorf("GB 35114 options require -experimental-gb35114")
	}
	if c.securityDir != "" {
		if c.password != "" {
			return fmt.Errorf("unset GB28181_PASSWORD when using experimental GB 35114")
		}
		var err error
		security, err = loadSecurity(c.id, c.securityDir, c.securityTrust)
		if err != nil {
			return fmt.Errorf("experimental GB 35114: %w", err)
		}
		if c.securityCheck {
			log.Print("GB 35114 certificate checks passed, no listeners started")
			return nil
		}
		log.Print("experimental GB 35114 signaling enabled, no media verification or decryption")
	}
	pc, err := net.ListenPacket("udp4", fmt.Sprintf("%s:%d", c.ip, c.sipPort))
	if err != nil {
		return err
	}
	defer pc.Close()
	c.sipPort = pc.LocalAddr().(*net.UDPAddr).Port
	tcp, err := net.Listen("tcp4", pc.LocalAddr().String())
	if err != nil {
		return err
	}
	defer tcp.Close()
	c.api = strings.TrimRight(c.api, "/")
	agent, err := sipgo.NewUA(sipgo.WithUserAgent(c.id), sipgo.WithUserAgentHostname(c.realm))
	if err != nil {
		return err
	}
	defer agent.Close()
	server, err := sipgo.NewServer(agent)
	if err != nil {
		return err
	}
	client, err := sipgo.NewClient(agent, sipgo.WithClientAddr(pc.LocalAddr().String()),
		sipgo.WithClientConnectionAddr(pc.LocalAddr().String()), sipgo.WithClientNAT())
	if err != nil {
		return err
	}
	p := &platform{security: security, talks: make(map[string]*talkSession), config: c, devices: make(map[string]*device),
		challenges: make(map[string]challenge), calls: make(map[string]*call)}
	demandCtx, stopDemand := context.WithCancel(ctx)
	defer stopDemand()
	p.demandCtx = demandCtx
	if err := p.loadAlarms(); err != nil {
		return fmt.Errorf("load alarms: %w", err)
	}
	p.ua = &sipgo.DialogUA{Client: client, RewriteContact: true, ContactHDR: sip.ContactHeader{
		Address: sip.Uri{Scheme: "sip", User: c.id, Host: c.ip, Port: c.sipPort},
	}}
	server.OnRegister(p.register)
	server.OnMessage(p.secureHandler(p.message))
	server.OnBye(p.secureHandler(p.bye))
	server.OnInvite(p.secureHandler(p.talkInvite))
	server.OnAck(p.secureHandler(p.talkAck))
	server.OnOptions(p.secureHandler(func(req *sip.Request, tx sip.ServerTransaction) { reply(req, tx, 200, "OK") }))

	ln, err := net.Listen("tcp", c.httpAddr)
	if err != nil {
		return err
	}
	defer ln.Close()
	control := &http.Server{Handler: p.routes(), ReadHeaderTimeout: 5 * time.Second, BaseContext: func(net.Listener) context.Context { return ctx }}
	errs := make(chan error, 3)
	go func() { errs <- server.ServeTCP(tcp) }()
	go func() { errs <- server.ServeUDP(pc) }()
	go func() { errs <- control.Serve(ln) }()
	log.Printf("SIP %s/udp+tcp, platform %s, HTTP http://%s, media %s", pc.LocalAddr(), c.id, ln.Addr(), c.mediaAddr)
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	mediaTicker := time.NewTicker(500 * time.Millisecond)
	defer mediaTicker.Stop()
	defer func() {
		shutdown, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		stopDemand()
		control.Shutdown(shutdown)
		p.demandWG.Wait()
		p.stopAll("")
	}()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err = <-errs:
			return err
		case now := <-ticker.C:
			p.expire(now)
		case <-mediaTicker.C:
			p.reconcileMedia(ctx)
		}
	}
}
