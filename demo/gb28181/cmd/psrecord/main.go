//go:build gb35114

// Command psrecord captures a bounded sample of an existing PS passthrough
// path via a temporary loopback cascade. It never requests device credentials.
package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/pion/rtp"

	"github.com/bluenviron/mediamtx/demo/gb28181/internal/mediaapi"
)

const (
	ssrc        = 300000001
	payloadType = 108
	maxBytes    = 32 << 20
)

// RFC 4571. Discard the initial partial pack, then require continuous RTP
// through the final requested marker. The pack prefix can span packets.
func capture(src io.Reader, dst io.Writer, markers, limit int) (int, error) {
	prefix := []byte{0, 0, 1, 0xba}
	var candidate []byte
	var next uint16
	n := 0
	buf := make([]byte, 65535)
	for markers > 0 {
		if _, err := io.ReadFull(src, buf[:2]); err != nil {
			return n, err
		}
		size := binary.BigEndian.Uint16(buf)
		if size == 0 {
			continue
		}
		if _, err := io.ReadFull(src, buf[:size]); err != nil {
			return n, err
		}
		var pkt rtp.Packet
		if err := pkt.Unmarshal(buf[:size]); err != nil || pkt.Version != 2 ||
			pkt.PayloadType != payloadType || pkt.SSRC != ssrc || len(pkt.Payload) == 0 {
			return n, errors.New("invalid cascade RTP packet")
		}
		if next != pkt.SequenceNumber {
			if n != 0 {
				return n, errors.New("RTP discontinuity during recording")
			}
			candidate = nil
		}
		next = pkt.SequenceNumber + 1
		data := pkt.Payload
		if n == 0 {
			data = append(candidate, data...)
			start := bytes.Index(data, prefix)
			if start < 0 {
				candidate = data[max(0, len(data)-3):]
				continue
			}
			data = data[start:]
		}
		if len(data) > limit-n {
			return n, errors.New("sample exceeds size limit")
		}
		if _, err := dst.Write(data); err != nil {
			return n, err
		}
		n += len(data)
		if pkt.Marker {
			markers--
		}
	}
	return n, nil
}

func record(ctx context.Context, api, stream, out string, markers int) (int, error) {
	if _, err := os.Lstat(out); err == nil {
		return 0, os.ErrExist
	} else if !errors.Is(err, os.ErrNotExist) {
		return 0, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(out), ".psrecord-*")
	if err != nil {
		return 0, err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	var s struct {
		ID, Stream  string
		LocalPort   uint16
		Passthrough bool
	}
	body := map[string]any{"stream": stream, "transport": "tcp-passive", "localIP": "127.0.0.1",
		"ssrc": fmt.Sprint(ssrc), "payloadType": payloadType}
	_, err = mediaapi.Call(ctx, api, http.MethodPost, "gb28181/send/open", body, &s)
	if err != nil {
		return 0, err
	}
	if s.ID == "" {
		return 0, errors.New("missing sender ID")
	}
	var conn net.Conn
	defer func() {
		if conn != nil {
			defer conn.Close()
		}
		cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		status, closeErr := mediaapi.Call(cleanup, api, http.MethodPost, "gb28181/send/close",
			map[string]string{"id": s.ID, "stream": stream}, nil)
		if closeErr != nil && status != http.StatusNotFound {
			fmt.Fprintln(os.Stderr, "psrecord: close sender:", closeErr)
		}
	}()
	if s.Stream != stream || !s.Passthrough || s.LocalPort == 0 {
		return 0, errors.New("expected a PS passthrough path on the local server")
	}
	conn, err = (&net.Dialer{}).DialContext(ctx, "tcp", fmt.Sprintf("127.0.0.1:%d", s.LocalPort))
	if err != nil {
		return 0, err
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	n, err := capture(conn, tmp, markers, maxBytes)
	if err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, err
	}
	if err = tmp.Close(); err != nil {
		return 0, err
	}
	// Publish only a complete capture, without overwriting an existing file.
	return n, os.Link(tmp.Name(), out)
}

func main() {
	api := flag.String("mtx", "http://127.0.0.1:9997", "local MediaMTX Control API")
	stream := flag.String("stream", "", "online PS passthrough path")
	out := flag.String("out", "", "new .ps output file, max 32 MiB")
	markers := flag.Int("markers", 1, "stop after this many RTP markers")
	timeout := flag.Duration("timeout", 15*time.Second, "overall deadline")
	flag.Parse()
	if flag.NArg() != 0 || *stream == "" || *out == "" || *markers < 1 || *timeout <= 0 {
		flag.Usage()
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	n, err := record(ctx, strings.TrimRight(*api, "/"), *stream, *out, *markers)
	if err != nil {
		fmt.Fprintln(os.Stderr, "psrecord:", err)
		os.Exit(1)
	}
	fmt.Printf("recorded %d PS bytes\n", n)
}
