package gortsplib

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"sync"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/limitedreader"
	"github.com/gorilla/websocket"

	"github.com/bluenviron/gortsplib/v5/internal/wsreadwriter"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/conn"
	"github.com/bluenviron/gortsplib/v5/pkg/liberrors"
)

func isHTTPTunnel(req *http.Request) bool {
	return ((req.Method == http.MethodGet && req.Header.Get("Accept") == "application/x-rtsp-tunnelled") ||
		(req.Method == http.MethodPost && req.Header.Get("Content-Type") == "application/x-rtsp-tunnelled")) &&
		req.Header.Get("X-Sessioncookie") != ""
}

func isWebSocketTunnel(req *http.Request) bool {
	return req.Method == http.MethodGet &&
		req.Header.Get("Connection") == "Upgrade" &&
		req.Header.Get("Upgrade") == "websocket" &&
		req.Header.Get("Sec-WebSocket-Protocol") == "rtsp.onvif.org"
}

// maximum size of a single RTSP-over-WebSocket message.
const maxWebSocketMessageSize = 1 * 1024 * 1024

// maximum size of the HTTP request used to detect tunnels.
const maxTunnelRequestSize = 64 * 1024

var upgrader = websocket.Upgrader{
	CheckOrigin: func(_ *http.Request) bool {
		return true
	},
}

type switchReadFuncError struct {
	tcp bool
}

func (switchReadFuncError) Error() string {
	return "switching read function"
}

func isSwitchReadFuncError(err error) bool {
	var eerr switchReadFuncError
	return errors.As(err, &eerr)
}

type serverConnReader struct {
	sc *ServerConn

	requestMutex sync.Mutex
}

func (cr *serverConnReader) handleRequest(req *base.Request) error {
	cr.requestMutex.Lock()
	defer cr.requestMutex.Unlock()

	if cr.sc.ctx.Err() != nil {
		return fmt.Errorf("terminated")
	}
	return cr.sc.handleRequestOuter(req)
}

func (cr *serverConnReader) runInner() error {
	var rw io.ReadWriter = cr.sc.bc
	// The largest fields parsed with Peek are the URL and a header value.
	// Bodies and interleaved frames use ReadFull and can span many fills.
	br := bufio.NewReaderSize(rw, 2048)

	if cr.sc.tunnel == TunnelNone {
		cr.sc.nconn.SetReadDeadline(time.Now().Add(cr.sc.s.IdleTimeout))

		prefix, err := br.Peek(4)
		if err != nil {
			return err
		}
		if string(prefix) == "GET " || string(prefix) == "POST" {
			rw, err = cr.handleTunneling(br, rw)
			if err != nil {
				return err
			}
			br = bufio.NewReader(rw)
		}
	}

	cr.sc.conn = conn.NewConn(br, rw)

	readFunc := cr.readFuncStandard

	for {
		err := readFunc()

		if eerr, ok := errors.AsType[switchReadFuncError](err); ok {
			if eerr.tcp {
				if cr.sc.session.state == ServerSessionStateRecord {
					cr.sc.conn.PrepareForRecord()
				}
				readFunc = cr.readFuncTCP
			} else {
				readFunc = cr.readFuncStandard
			}
			continue
		}

		return err
	}
}

func (cr *serverConnReader) handleTunneling(br *bufio.Reader, in io.ReadWriter) (io.ReadWriter, error) {
	lr := &limitedreader.Reader{R: br, N: maxTunnelRequestSize}
	buf := bufio.NewReader(lr)
	req, err := http.ReadRequest(buf)
	if err != nil {
		return nil, err
	}

	lr.N = math.MaxInt64

	switch {
	case isHTTPTunnel(req):
		h := http.Header{}
		h.Set("Cache-Control", "no-cache")
		h.Set("Connection", "close")
		h.Set("Content-Type", "application/x-rtsp-tunnelled")
		h.Set("Pragma", "no-cache")
		res := http.Response{
			StatusCode:    http.StatusOK,
			ProtoMajor:    1,
			ProtoMinor:    req.ProtoMinor,
			Header:        h,
			ContentLength: -1,
		}
		var buf2 bytes.Buffer
		res.Write(&buf2) //nolint:errcheck
		cr.sc.nconn.SetWriteDeadline(time.Now().Add(cr.sc.s.WriteTimeout))
		_, err = in.Write(buf2.Bytes())
		if err != nil {
			return nil, err
		}

		cr.sc.httpBuf = buf
		cr.sc.httpTunnelID = req.Header.Get("X-Sessioncookie")
		cr.sc.httpIsPOST = (req.Method == http.MethodPost)
		cr.sc.chHTTPOK = make(chan struct{})

		cr.sc.s.handleHTTPChannel(cr.sc)

		t := time.NewTimer(5 * time.Second)
		defer t.Stop()

		select {
		case <-cr.sc.chHTTPOK:
		case <-cr.sc.ctx.Done():
			return nil, fmt.Errorf("terminated")
		case <-t.C:
			if cr.sc.httpIsPOST {
				return nil, fmt.Errorf("did not find a corresponding HTTP GET request")
			}
			return nil, fmt.Errorf("did not find a corresponding HTTP POST request")
		}

		return nil, errHTTPUpgraded

	case isWebSocketTunnel(req):
		resw := &wsResponseWriter{r: cr.sc.nconn, buf: buf, w: in, req: req}
		resw.initialize()
		var wconn *websocket.Conn
		wconn, err = upgrader.Upgrade(resw, req, nil)
		if err != nil {
			return nil, err
		}

		wconn.SetReadLimit(maxWebSocketMessageSize)

		cr.sc.propsMutex.Lock()
		cr.sc.tunnel = TunnelWebSocket
		cr.sc.propsMutex.Unlock()

		return &wsreadwriter.ReadWriter{Conn: wconn}, nil

	default:
		res := http.Response{
			StatusCode: http.StatusBadRequest,
			ProtoMajor: req.ProtoMajor,
			ProtoMinor: req.ProtoMinor,
			Request:    req,
		}
		var buf2 bytes.Buffer
		res.Write(&buf2) //nolint:errcheck
		cr.sc.nconn.SetWriteDeadline(time.Now().Add(cr.sc.s.WriteTimeout))
		_, err = in.Write(buf2.Bytes())
		if err != nil {
			return nil, err
		}

		return nil, fmt.Errorf("invalid HTTP request")
	}
}

func (cr *serverConnReader) readFuncStandard() error {
	for {
		// when FFmpeg is recording with UDP, it does not send keepalives, no matter what.
		// disable read deadline.
		if cr.sc.session != nil && cr.sc.session.state == ServerSessionStateRecord {
			cr.sc.nconn.SetReadDeadline(time.Time{})
		} else {
			cr.sc.nconn.SetReadDeadline(time.Now().Add(cr.sc.s.IdleTimeout))
		}

		what, err := cr.sc.conn.Read()
		if err != nil {
			return err
		}

		switch what := what.(type) {
		case *base.Request:
			if err := cr.handleRequest(what); err != nil {
				return err
			}

		case *base.Response:
			return liberrors.ErrServerUnexpectedResponse{}

		case *base.InterleavedFrame:
			return liberrors.ErrServerUnexpectedFrame{}
		}
	}
}

func (cr *serverConnReader) readFuncTCP() error {
	cr.sc.session.asyncStartWriter()
	take := cr.sc.session.takeTCPBuffer

	for {
		if cr.sc.session.state == ServerSessionStateRecord {
			cr.sc.nconn.SetReadDeadline(time.Now().Add(cr.sc.s.ReadTimeout))
		} else {
			cr.sc.nconn.SetReadDeadline(time.Now().Add(cr.sc.s.IdleTimeout))
		}

		what, err := cr.sc.conn.ReadWithBuffer(take)
		if err != nil {
			return err
		}

		switch what := what.(type) {
		case *base.Request:
			if err := cr.handleRequest(what); err != nil {
				return err
			}

		case *base.Response:
			return liberrors.ErrServerUnexpectedResponse{}

		case *base.InterleavedFrame:
			if cb, ok := cr.sc.session.tcpCallbackByChannel[what.Channel]; ok {
				cb(what.Payload)
			}
		}
	}
}
