package core

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/bluenviron/mediamtx/internal/conf"
	"github.com/bluenviron/mediamtx/internal/defs"
	"github.com/bluenviron/mediamtx/internal/protocols/jt1078"
	ssjt1078 "github.com/bluenviron/mediamtx/internal/staticsources/jt1078"
)

type jtSession struct {
	id       string
	request  defs.APIJT1078Open
	receiver *ssjt1078.Receiver
}

func (s *jtSession) item() *defs.APIJT1078Session {
	return &defs.APIJT1078Session{
		ID: s.id, Stream: s.request.Stream, Port: s.receiver.Port(),
		Timeout: s.request.Timeout, Record: s.request.Record, Online: s.receiver.Online(),
		Source: s.receiver.Status(),
	}
}

// JT1078Open returns only after the actual socket is bound and the path is reserved.
func (pm *pathManager) JT1078Open(ctx context.Context, req defs.APIJT1078Open) (*defs.APIJT1078Session, error) {
	if err := validateReceiverStream(req.Stream); err != nil {
		return nil, err
	}
	if req.Transport == "" {
		req.Transport = "tcp"
	}
	if req.IP == "" {
		req.IP = "127.0.0.1"
	}
	if net.ParseIP(req.IP) == nil || (req.Transport != "tcp" && req.Transport != "udp") {
		return nil, errors.New("invalid listener IP or transport")
	}
	route, err := jt1078.NewRoute(req.SIM, req.Channel)
	if err != nil {
		return nil, err
	}
	source := fmt.Sprintf("%s+jt1078://%s?sim=%s&channel=%d", req.Transport,
		net.JoinHostPort(req.IP, strconv.Itoa(int(req.Port))), route.SIM, route.Channel)
	if req.SequenceMode != "" {
		source += "&sequenceMode=" + url.QueryEscape(req.SequenceMode)
	}
	u, err := jt1078.ParseURL(source)
	if err != nil {
		return nil, err
	}
	pc, err := pm.receiverConfig().ReceiverPath(req.Stream, source, false, req.Record, pm)
	if err != nil {
		return nil, err
	}
	r, err := pm.jtPool.Subscribe(u, time.Duration(pm.readTimeout), pm.udpReadBufferSize)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", defs.ErrJT1078Conflict, err)
	}
	req.Record = pc.Record
	s := &jtSession{id: uuid.NewString(), request: req, receiver: r}
	err = pm.receiverDo(ctx, func() error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if pm.paths[req.Stream] != nil || pm.pathConfs[req.Stream] != nil {
			return fmt.Errorf("%w: stream already exists", defs.ErrJT1078Conflict)
		}
		pm.pathConfs[req.Stream] = pc
		pm.jtSessions[req.Stream] = s
		if len(pm.jtSessions)+len(pm.gbSessions) == 1 {
			pm.receiverTicker.Reset(250 * time.Millisecond)
		}
		pm.createPath(pc, req.Stream, nil)
		return nil
	})
	if err != nil {
		r.Close()
		return nil, err
	}
	return s.item(), nil
}

func (pm *pathManager) removeJT(name string) {
	delete(pm.jtSessions, name)
	delete(pm.pathConfs, name)
	if pa := pm.paths[name]; pa != nil {
		pm.doClosePath(pa)
	}
	if len(pm.jtSessions)+len(pm.gbSessions) == 0 {
		pm.receiverTicker.Stop()
	}
}

func (pm *pathManager) expireJT() {
	for name, s := range pm.jtSessions {
		if s.receiver.Expired(time.Duration(s.request.Timeout) * time.Second) {
			pm.removeJT(name)
		}
	}
}

func (pm *pathManager) withJT(
	ctx context.Context, target defs.APIJT1078Target, fn func(*ssjt1078.Receiver) error,
) error {
	if err := validateReceiverStream(target.Stream); err != nil {
		return err
	}
	if target.ID == "" {
		return errors.New("session ID is required")
	}
	return pm.receiverDo(ctx, func() error {
		s := pm.jtSessions[target.Stream]
		if s == nil {
			return conf.ErrPathNotFound
		}
		if s.id != target.ID {
			return fmt.Errorf("%w: session ID changed", defs.ErrJT1078Conflict)
		}
		return fn(s.receiver)
	})
}

// JT1078Close releases only the specified generation.
func (pm *pathManager) JT1078Close(ctx context.Context, target defs.APIJT1078Target) error {
	return pm.withJT(ctx, target, func(*ssjt1078.Receiver) error {
		pm.removeJT(target.Stream)
		return nil
	})
}

// JT1078KeepAlive extends deadlines during a pause.
func (pm *pathManager) JT1078KeepAlive(ctx context.Context, target defs.APIJT1078Target) error {
	return pm.withJT(ctx, target, (*ssjt1078.Receiver).KeepAlive)
}

// JT1078Audio writes outside the path manager so a stalled peer cannot block other streams.
func (pm *pathManager) JT1078Audio(ctx context.Context, target defs.APIJT1078Target, pt byte, samples []byte) error {
	var r *ssjt1078.Receiver
	err := pm.withJT(ctx, target, func(receiver *ssjt1078.Receiver) error { r = receiver; return nil })
	if err != nil {
		return err
	}
	if err = r.SendAudio(pt, samples, time.Duration(pm.writeTimeout)); err != nil {
		return fmt.Errorf("%w: %w", defs.ErrJT1078Conflict, err)
	}
	return nil
}

// JT1078List snapshots bound temporary receivers.
func (pm *pathManager) JT1078List(ctx context.Context, name string) ([]defs.APIJT1078Session, error) {
	items := []defs.APIJT1078Session{}
	err := pm.receiverDo(ctx, func() error {
		if name != "" {
			s := pm.jtSessions[name]
			if s == nil {
				return conf.ErrPathNotFound
			}
			items = append(items, *s.item())
			return nil
		}
		for _, s := range pm.jtSessions {
			items = append(items, *s.item())
		}
		return nil
	})
	sort.Slice(items, func(i, j int) bool { return items[i].Stream < items[j].Stream })
	return items, err
}
