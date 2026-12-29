// Command jt808 is a loopback JT/T 808 test platform for the MediaMTX JT/T 1078 API.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

type platform struct {
	api, bind, ip string
	client        http.Client
	mu            sync.Mutex
	devices       map[string]*terminal
	resume        map[string]registration
	ftp           []byte
	uploadSIM     string
}

func main() {
	var p platform
	var listen, addr string
	flag.StringVar(&listen, "listen", "127.0.0.1:7808", "JT808 TCP listener")
	flag.StringVar(&addr, "http", "127.0.0.1:18081", "demo HTTP listener (unauthenticated)")
	flag.StringVar(&p.api, "mtx", "http://127.0.0.1:9997", "MediaMTX Control API base URL")
	flag.StringVar(&p.bind, "media-bind", "127.0.0.1", "media listener IP on MediaMTX")
	flag.StringVar(&p.ip, "media-ip", "127.0.0.1", "media IPv4 address advertised to terminals")
	flag.StringVar(&p.uploadSIM, "upload-sim", "", "allow recording uploads only for this terminal")
	flag.Parse()
	if p.uploadSIM != "" {
		var err error
		p.ftp, err = uploadDestination(os.Getenv("JT808_UPLOAD_FTP"))
		if err != nil {
			log.Fatal("invalid JT808_UPLOAD_FTP destination")
		}
	}
	if net.ParseIP(p.bind) == nil || net.ParseIP(p.ip).To4() == nil || net.ParseIP(p.ip).IsUnspecified() {
		log.Fatal("invalid media IP")
	}
	p.api = strings.TrimRight(p.api, "/")
	p.client.Timeout = 4 * time.Second
	p.devices = make(map[string]*terminal)
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		log.Fatal(err)
	}
	web, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatal(err)
	}
	server := &http.Server{Handler: p.routes(), ReadTimeout: 8 * time.Second, WriteTimeout: 15 * time.Second}
	log.Printf("JT808 TCP %s, control http://%s", ln.Addr(), web.Addr())
	go func() {
		if err := server.Serve(web); err != nil && err != http.ErrServerClosed {
			log.Print(err)
			cancel()
		}
	}()
	context.AfterFunc(ctx, func() { ln.Close() })
	var wg sync.WaitGroup
	wg.Go(func() { p.reconcile(ctx) })
	for {
		c, err := ln.Accept()
		if err != nil {
			break
		}
		t := &terminal{p: &p, conn: c, done: make(chan struct{}), media: make(map[string]*session)}
		wg.Go(func() {
			stop := context.AfterFunc(ctx, func() { c.Close() })
			defer stop()
			t.serve()
		})
	}
	cancel()
	server.Close()
	wg.Wait()
}

func writeJSON(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(data)
}

func (p *platform) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /devices", func(w http.ResponseWriter, _ *http.Request) {
		p.mu.Lock()
		items := make([]device, 0, len(p.devices))
		for _, t := range p.devices {
			items = append(items, t.info)
		}
		p.mu.Unlock()
		sort.Slice(items, func(i, j int) bool { return items[i].SIM < items[j].SIM })
		writeJSON(w, items)
	})
	mux.HandleFunc("GET /devices/{sim}/attributes", p.control((*terminal).query))
	mux.HandleFunc("GET /devices/{sim}/records", p.control((*terminal).query))
	mux.HandleFunc("GET /devices/{sim}/location", p.control((*terminal).queryLocation))
	mux.HandleFunc("POST /devices/{sim}/snapshot/{channel}", p.control((*terminal).capture))
	mux.HandleFunc("GET /devices/{sim}/uploads", p.control((*terminal).uploads))
	mux.HandleFunc("POST /devices/{sim}/uploads/{channel}", p.control((*terminal).uploads))
	mux.HandleFunc("POST /devices/{sim}/uploads/{serial}/{action}", p.control((*terminal).uploads))
	mux.HandleFunc("GET /devices/{sim}/{mode}/{channel}", p.control((*terminal).mediaControl))
	mux.HandleFunc("POST /devices/{sim}/{mode}/{channel}", p.control((*terminal).mediaControl))
	mux.HandleFunc("DELETE /devices/{sim}/{mode}/{channel}", p.control((*terminal).mediaControl))
	mux.HandleFunc("POST /devices/{sim}/{mode}/{channel}/{action}", p.control((*terminal).mediaControl))
	return mux
}

func (p *platform) control(fn func(*terminal, http.ResponseWriter, *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		t := p.devices[r.PathValue("sim")]
		p.mu.Unlock()
		if t == nil {
			http.Error(w, "terminal offline", http.StatusNotFound)
			return
		}
		t.control.Lock()
		defer t.control.Unlock()
		if r.Context().Err() != nil {
			return
		}
		select {
		case <-t.done:
			http.Error(w, "terminal offline", http.StatusNotFound)
			return
		default:
		}
		fn(t, w, r)
	}
}
