//go:build ignore

// Capture one complete access unit at a time on WHEP, or raw MPEG-TS on SRT.
package main

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	srt "github.com/datarhei/gosrt"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
)

func check(e error) {
	if e != nil {
		panic(e)
	}
}

var start = time.Now()
var count atomic.Int32

func run(i int, proto, dir string) {
	time.Sleep(time.Duration(i) * 50 * time.Millisecond)
	t := time.Now()
	file, e := os.Create(fmt.Sprintf("%s/%02d.%s", dir, i, proto))
	check(e)
	first := true
	var bytes, n, gaps int
	add := func(b []byte) {
		if len(b) == 0 {
			return
		}
		if first {
			first = false
			fmt.Println("FIRST", i, time.Since(t).Milliseconds())
			count.Add(1)
		}
		_, e = file.Write(b)
		check(e)
		bytes += len(b)
		n++
	}
	defer func() { file.Close(); fmt.Println("END", i, n, bytes, gaps) }()
	if proto == "srt" {
		c := srt.DefaultConfig()
		c.StreamId = "read:live/s0"
		s, e := srt.Dial("srt", "127.0.0.1:29748", c)
		check(e)
		defer s.Close()
		b := make([]byte, 2048)
		for {
			m, e := s.Read(b)
			check(e)
			add(b[:m])
			if stop.Load() {
				return
			}
		}
	}
	var se webrtc.SettingEngine
	se.SetIncludeLoopbackCandidate(true)
	se.SetIPFilter(func(ip net.IP) bool { return ip.String() == "127.0.0.1" })
	pc, e := webrtc.NewAPI(webrtc.WithSettingEngine(se)).NewPeerConnection(webrtc.Configuration{})
	check(e)
	defer pc.Close()
	ch := make(chan *webrtc.TrackRemote, 1)
	pc.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) { ch <- tr })
	_, e = pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly})
	check(e)
	o, e := pc.CreateOffer(nil)
	check(e)
	g := webrtc.GatheringCompletePromise(pc)
	check(pc.SetLocalDescription(o))
	<-g
	url := "http://127.0.0.1:29747/live/s0/whep"
	r, e := http.Post(url, "application/sdp", strings.NewReader(pc.LocalDescription().SDP))
	check(e)
	answer, e := io.ReadAll(r.Body)
	r.Body.Close()
	check(e)
	if r.StatusCode >= 300 {
		panic(string(answer))
	}
	check(pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: string(answer)}))
	tr := <-ch
	var dep codecs.H264Packet
	var seq uint16
	var frame []byte
	for {
		p, _, e := tr.ReadRTP()
		check(e)
		if seq != 0 && p.SequenceNumber != seq {
			gaps++
		}
		seq = p.SequenceNumber + 1
		if len(p.Payload) == 0 {
			continue
		}
		b, e := dep.Unmarshal(p.Payload)
		check(e)
		frame = append(frame, b...)
		if p.Marker {
			add(frame)
			frame = frame[:0]
			if stop.Load() {
				return
			}
		}
	}
}

var stop atomic.Bool

func main() {
	n, err := strconv.Atoi(os.Args[2])
	check(err)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			run(i, os.Args[1], os.Args[3])
		}()
	}
	for count.Load() != int32(n) {
		time.Sleep(10 * time.Millisecond)
		if time.Since(start) > 14*time.Second {
			panic("no first data")
		}
	}
	fmt.Println("READY")
	fmt.Scanln()
	stop.Store(true)
	wg.Wait()
}
