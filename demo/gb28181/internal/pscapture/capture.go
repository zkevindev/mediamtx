//go:build gb35114

// Package pscapture reads a PS passthrough path over a temporary local TCP cascade.
package pscapture

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/pion/rtp"

	"github.com/bluenviron/mediamtx/demo/gb28181/internal/mediaapi"
)

const (
	ssrc        = 300000001
	payloadType = 108
)

// Reader maintains RFC 4571 and RTP state for one connection.
type Reader struct {
	src     io.Reader
	buf     [65535]byte
	next    uint16
	started bool
}

// Capture reads through the requested number of markers. Only the first
// capture may skip a partial PS pack. Sequence checks span captures.
func (r *Reader) Capture(dst io.Writer, markers, limit int) (int, error) {
	prefix := []byte{0, 0, 1, 0xba}
	var candidate []byte
	n := 0
	buf := r.buf[:]
	for markers > 0 {
		if _, err := io.ReadFull(r.src, buf[:2]); err != nil {
			return n, err
		}
		size := binary.BigEndian.Uint16(buf)
		if size == 0 {
			continue
		}
		if _, err := io.ReadFull(r.src, buf[:size]); err != nil {
			return n, err
		}
		var pkt rtp.Packet
		if err := pkt.Unmarshal(buf[:size]); err != nil || pkt.Version != 2 ||
			pkt.PayloadType != payloadType || pkt.SSRC != ssrc || len(pkt.Payload) == 0 {
			return n, errors.New("invalid cascade RTP packet")
		}
		if r.next != pkt.SequenceNumber {
			if r.started {
				return n, errors.New("RTP discontinuity during recording")
			}
			candidate = nil
		}
		r.next = pkt.SequenceNumber + 1
		data := pkt.Payload
		if !r.started {
			data = append(candidate, data...)
			start := bytes.Index(data, prefix)
			if start < 0 {
				candidate = data[max(0, len(data)-3):]
				continue
			}
			data = data[start:]
			r.started = true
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

// WithStream attaches once and releases only the sender created by this call.
func WithStream(ctx context.Context, api, stream string, consume func(*Reader) error) (result error) {
	var s struct {
		ID, Stream  string
		LocalPort   uint16
		Passthrough bool
	}
	body := map[string]any{"stream": stream, "transport": "tcp-passive", "localIP": "127.0.0.1",
		"ssrc": fmt.Sprint(ssrc), "payloadType": payloadType}
	_, err := mediaapi.Call(ctx, api, http.MethodPost, "gb28181/send/open", body, &s)
	if err != nil {
		return err
	}
	if s.ID == "" {
		return errors.New("missing sender ID")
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
			result = errors.Join(result, fmt.Errorf("close sender: %w", closeErr))
		}
	}()
	if s.Stream != stream || !s.Passthrough || s.LocalPort == 0 {
		return errors.New("expected a PS passthrough path on the local server")
	}
	conn, err = (&net.Dialer{}).DialContext(ctx, "tcp", fmt.Sprintf("127.0.0.1:%d", s.LocalPort))
	if err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	result = consume(&Reader{src: conn})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return result
}
