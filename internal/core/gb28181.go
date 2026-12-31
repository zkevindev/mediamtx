package core

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net"
	"net/netip"
	"sort"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/bluenviron/mediamtx/internal/conf"
	"github.com/bluenviron/mediamtx/internal/defs"
	"github.com/bluenviron/mediamtx/internal/protocols/gb28181"
	gbsource "github.com/bluenviron/mediamtx/internal/staticsources/gb28181"
)

// All session mutations run on the path manager goroutine. Binding and dialing
// happen on the source goroutine, so a slow peer cannot block the path manager.
type gbSession struct {
	recording *recordingStats
	request   defs.APIGB28181Open
	receiver  *gbsource.Receiver
	id        string
	created   time.Time
	ssrc      string
	waiters   int
	opened    bool
	waiting   bool
}

func validateReceiverStream(name string) error {
	if name == "all" || name == "all_others" {
		return fmt.Errorf("reserved stream name")
	}
	return conf.IsValidPathName(name)
}

func normalizeGBPayloadType(pt *uint8) error {
	if *pt == 0 {
		*pt = gb28181.DefaultPayloadType
	} else if *pt < 96 || *pt > 127 {
		return fmt.Errorf("payloadType must be between 96 and 127")
	}
	return nil
}

func normalizeGB(req *defs.APIGB28181Open) error {
	if err := validateReceiverStream(req.Stream); err != nil {
		return err
	}
	if err := normalizeGBPayloadType(&req.PayloadType); err != nil {
		return err
	}
	if req.SSRC != "" {
		value, err := strconv.ParseUint(req.SSRC, 10, 32)
		if err != nil || value == 0 || len(req.SSRC) > 10 {
			return fmt.Errorf("ssrc must be a nonzero decimal uint32 of at most ten digits")
		}
		req.SSRC = fmt.Sprintf("%010d", value)
	}
	if req.RTCPMux && (req.Multiplex || (req.Transport != "" && req.Transport != "udp")) {
		return fmt.Errorf("rtcpMux requires a dedicated UDP socket")
	}
	if req.ReorderDelayMS > 1000 || (req.ReorderDelayMS > 0 && req.Transport != "" && req.Transport != "udp") {
		return fmt.Errorf("reorderDelayMs requires UDP and must not exceed 1000")
	}
	switch req.Transport {
	case "", "udp":
		req.Transport = "udp"
	case "tcp", "tcp-passive":
		req.Transport = "tcp-passive"
	case "tcp-active":
		remote, err := netip.ParseAddrPort(req.RemoteAddr)
		if err != nil || remote.Port() == 0 || remote.Addr().Zone() != "" ||
			remote.Addr().IsUnspecified() || remote.Addr().IsMulticast() {
			return fmt.Errorf("tcp-active requires remoteAddr with a unicast IP and nonzero port")
		}
		if req.Multiplex || req.IP != "" || req.Port != 0 {
			return fmt.Errorf("tcp-active does not accept multiplex, ip or port")
		}
		req.RemoteAddr = remote.String()
		return nil
	default:
		return fmt.Errorf("transport must be udp, tcp-passive or tcp-active")
	}
	if req.RemoteAddr != "" {
		return fmt.Errorf("remoteAddr is only supported for tcp-active")
	}
	if req.IP == "" {
		req.IP = "0.0.0.0"
	}
	ip := net.ParseIP(req.IP)
	if ip == nil || ip.IsMulticast() {
		return fmt.Errorf("invalid listener IP")
	}
	req.IP = ip.String()
	return nil
}

func (pm *pathManager) receiverDo(ctx context.Context, fn func() error) error {
	done := make(chan error, 1)
	select {
	case pm.chReceiver <- func() { done <- fn() }:
		return <-done
	case <-ctx.Done():
		return ctx.Err()
	case <-pm.ctx.Done():
		return context.Canceled
	}
}

func (pm *pathManager) gbSSRC() string {
	// A live SSRC has a leading zero. A SIP platform can supply its own
	// domain-specific value instead.
	for {
		candidate := fmt.Sprintf("%010d", 1+rand.IntN(999999999))
		used := false
		for _, other := range pm.gbSessions {
			if other.ssrc == candidate {
				used = true
				break
			}
		}
		if !used {
			return candidate
		}
	}
}

func (pm *pathManager) reserveGB(req defs.APIGB28181Open) (*gbSession, error) {
	if s := pm.gbSessions[req.Stream]; s != nil {
		if s.request != req {
			return nil, fmt.Errorf("%w: stream parameters differ", defs.ErrGB28181Conflict)
		}
		return s, nil
	}
	if pm.paths[req.Stream] != nil || pm.pathConfs[req.Stream] != nil {
		return nil, fmt.Errorf("%w: stream already exists", defs.ErrGB28181Conflict)
	}
	c := pm.receiverConfig()
	r := &gbsource.Receiver{
		Ready: make(chan struct{}), RTCPMux: req.RTCPMux,
		ReorderDelay: time.Duration(req.ReorderDelayMS) * time.Millisecond,
	}
	if req.Port == 0 && req.Transport != "tcp-active" {
		r.First, r.Last, _ = c.GB28181Ports()
	}
	s := &gbSession{request: req, id: uuid.NewString(), created: time.Now(), ssrc: req.SSRC, receiver: r}
	if s.ssrc == "" {
		s.ssrc = pm.gbSSRC()
	}
	var source string
	if req.Transport == "tcp-active" {
		source = "tcp+gb28181://" + req.RemoteAddr + "?mode=active&ssrc=" + s.ssrc
	} else {
		network := "udp"
		if req.Transport == "tcp-passive" {
			network = "tcp"
		}
		source = network + "+gb28181://" + net.JoinHostPort(req.IP, strconv.Itoa(int(req.Port))) + "?ssrc=" + s.ssrc
	}
	if req.PayloadType != gb28181.DefaultPayloadType {
		source += "&pt=" + strconv.Itoa(int(req.PayloadType))
	}
	if req.Passthrough {
		source += "&passthrough=true"
	}
	pc, err := c.ReceiverPath(req.Stream, source, req.Multiplex, req.Record, pm)
	if err != nil {
		return nil, err
	}
	pm.pathConfs[req.Stream] = pc
	if pc.Record {
		s.recording = &recordingStats{closed: defs.APIGB28181Recording{ID: s.id, Stream: req.Stream}}
	}
	pm.gbSessions[req.Stream] = s
	if len(pm.gbSessions)+len(pm.jtSessions) == 1 {
		pm.receiverTicker.Reset(250 * time.Millisecond)
	}
	pm.createPath(pc, req.Stream, nil)
	return s, nil
}

func (pm *pathManager) removeGB(name string) {
	s := pm.gbSessions[name]
	delete(pm.gbSessions, name)
	delete(pm.pathConfs, name)
	if pa := pm.paths[name]; pa != nil {
		pm.doClosePath(pa)
	}
	if s != nil && s.recording != nil {
		if len(pm.closedRecordings) >= 256 {
			pm.closedRecordings = pm.closedRecordings[1:]
		}
		pm.closedRecordings = append(pm.closedRecordings, s.recording.snapshot(true))
	}
	if len(pm.gbSessions)+len(pm.jtSessions) == 0 {
		pm.receiverTicker.Stop()
	}
}

func (pm *pathManager) expireGB() {
	for name, s := range pm.gbSessions {
		if !s.opened {
			continue
		}
		if s.receiver.Expired(time.Duration(s.request.Timeout) * time.Second) {
			pm.events.emit(mediaEvent{Event: "receiver.expired", Stream: name, SessionID: s.id})
			pm.removeGB(name)
		} else if pm.events != nil {
			if state := s.receiver.Status(); state != nil {
				if state.WaitingKeyFrame && !s.waiting {
					pm.paths[name].notify("stream.waitingKeyFrame")
				}
				s.waiting = state.WaitingKeyFrame
			}
		}
	}
}

func (pm *pathManager) gbItem(s *gbSession) (*defs.APIGB28181Session, error) {
	info := s.receiver.Status()
	if info == nil {
		return nil, fmt.Errorf("%w: receiver closed", defs.ErrGB28181Conflict)
	}
	addr, err := netip.ParseAddrPort(info.LocalAddr)
	if err != nil {
		return nil, err
	}
	return &defs.APIGB28181Session{
		ID: s.id, Stream: s.request.Stream, Created: s.created, LocalAddr: info.LocalAddr, RemoteAddr: info.RemoteAddr,
		Port: addr.Port(), SSRC: s.ssrc, Transport: info.Transport, Multiplex: info.Multiplex, Timeout: s.request.Timeout,
		Listening: info.Transport != "tcp-active", Online: pm.paths[s.request.Stream].available,
		RTCPMux: s.request.RTCPMux, ReorderDelayMS: s.request.ReorderDelayMS,
		PayloadType: info.PayloadType, Passthrough: info.Passthrough,
		ReaderCount:        pm.paths[s.request.Stream].readerTotal.Load(),
		InboundRTPPackets:  info.InboundRTPPackets,
		WaitingKeyFrame:    info.WaitingKeyFrame,
		SkippedVideoFrames: info.SkippedVideoFrames,
		Record:             pm.pathConfs[s.request.Stream].Record,
	}, nil
}

// GB28181Open waits for the actual socket, sharing setup across identical requests.
func (pm *pathManager) GB28181Open(ctx context.Context, req defs.APIGB28181Open) (*defs.APIGB28181Session, error) {
	if err := normalizeGB(&req); err != nil {
		return nil, err
	}
	var s *gbSession
	err := pm.receiverDo(ctx, func() error {
		var e error
		s, e = pm.reserveGB(req)
		if e == nil {
			s.waiters++
		}
		return e
	})
	if err != nil {
		return nil, err
	}

	select {
	case <-s.receiver.Ready:
	case <-ctx.Done():
	case <-pm.ctx.Done():
		return nil, context.Canceled
	}
	var item *defs.APIGB28181Session
	// Even when the client goes away, release its reservation. Check identity
	// before touching a path that may have been closed and opened again.
	err = pm.receiverDo(pm.ctx, func() error {
		if pm.gbSessions[req.Stream] != s {
			return fmt.Errorf("%w: session replaced or closed", defs.ErrGB28181Conflict)
		}
		s.waiters--
		defer func() {
			if !s.opened && s.waiters == 0 {
				pm.removeGB(req.Stream)
			}
		}()
		if e := ctx.Err(); e != nil {
			return e
		}
		if e := s.receiver.Err; e != nil {
			return fmt.Errorf("%w: %w", defs.ErrGB28181Conflict, e)
		}
		var e error
		item, e = pm.gbItem(s)
		if e == nil {
			s.opened = true
		}
		return e
	})
	return item, err
}

// GB28181KeepAlive refreshes the read and idle deadlines of one receiver.
func (pm *pathManager) GB28181KeepAlive(ctx context.Context, req defs.APIGB28181KeepAlive) error {
	if err := validateReceiverStream(req.Stream); err != nil {
		return err
	}
	if req.ID == "" {
		return fmt.Errorf("session ID is required")
	}
	return pm.receiverDo(ctx, func() error {
		s := pm.gbSessions[req.Stream]
		if s == nil || !s.opened {
			return conf.ErrPathNotFound
		}
		if req.ID != s.id {
			return fmt.Errorf("%w: session ID changed", defs.ErrGB28181Conflict)
		}
		if err := s.receiver.KeepAlive(); err != nil {
			return fmt.Errorf("%w: %w", defs.ErrGB28181Conflict, err)
		}
		return nil
	})
}

// GB28181Close releases only the matching transient stream.
func (pm *pathManager) GB28181Close(ctx context.Context, req defs.APIGB28181Close) error {
	if err := validateReceiverStream(req.Stream); err != nil {
		return err
	}
	return pm.receiverDo(ctx, func() error {
		s := pm.gbSessions[req.Stream]
		if s == nil {
			return conf.ErrPathNotFound
		}
		if req.ID != "" && req.ID != s.id {
			return fmt.Errorf("%w: session ID changed", defs.ErrGB28181Conflict)
		}
		pm.removeGB(req.Stream)
		return nil
	})
}

// GB28181List snapshots bound sessions, optionally restricted to a stream.
func (pm *pathManager) GB28181List(ctx context.Context, name string) ([]defs.APIGB28181Session, error) {
	items := []defs.APIGB28181Session{}
	err := pm.receiverDo(ctx, func() error {
		if name != "" {
			s := pm.gbSessions[name]
			if s == nil || !s.opened {
				return conf.ErrPathNotFound
			}
			item, e := pm.gbItem(s)
			if e != nil {
				return conf.ErrPathNotFound
			}
			items = append(items, *item)
			return nil
		}
		for _, s := range pm.gbSessions {
			if s.opened {
				if item, e := pm.gbItem(s); e == nil {
					items = append(items, *item)
				}
			}
		}
		return nil
	})
	sort.Slice(items, func(i, j int) bool { return items[i].Stream < items[j].Stream })
	return items, err
}

// GB28181Update changes the expected SSRC before media starts.
func (pm *pathManager) GB28181Update(ctx context.Context, req defs.APIGB28181Update) error {
	if err := validateReceiverStream(req.Stream); err != nil {
		return err
	}
	v, err := strconv.ParseUint(req.SSRC, 10, 32)
	if req.ID == "" || err != nil || v == 0 || len(req.SSRC) > 10 {
		return fmt.Errorf("session ID and nonzero decimal uint32 SSRC required")
	}
	return pm.receiverDo(ctx, func() error {
		s := pm.gbSessions[req.Stream]
		if s == nil || !s.opened {
			return conf.ErrPathNotFound
		}
		if req.ID != s.id {
			return fmt.Errorf("%w: session ID changed", defs.ErrGB28181Conflict)
		}
		if updateErr := s.receiver.UpdateSSRC(uint32(v)); updateErr != nil {
			return fmt.Errorf("%w: %w", defs.ErrGB28181Conflict, updateErr)
		}
		s.ssrc = fmt.Sprintf("%010d", v)
		s.request.SSRC = s.ssrc
		return nil
	})
}
