package hls

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/auth"
	"github.com/bluenviron/mediamtx/internal/conf"
	"github.com/bluenviron/mediamtx/internal/defs"
	"github.com/bluenviron/mediamtx/internal/externalcmd"
	"github.com/bluenviron/mediamtx/internal/logger"
	"github.com/bluenviron/mediamtx/internal/stream"
	"github.com/bluenviron/mediamtx/internal/test"
)

type sessionTestPath struct {
	defs.Path
	removed chan struct{}
}

func (p *sessionTestPath) SafeConf() *conf.Path                    { return &conf.Path{} }
func (p *sessionTestPath) ExternalCmdEnv() externalcmd.Environment { return nil }
func (p *sessionTestPath) RemoveReader(defs.PathRemoveReaderReq)   { close(p.removed) }

type sessionTestManager struct {
	serverPathManager
	result *defs.PathAddReaderRes
}

func (m *sessionTestManager) AddReader(defs.PathAddReaderReq) (*defs.PathAddReaderRes, error) {
	return m.result, nil
}

type sessionTestServer struct {
	logger.Writer
	instance *muxerInstance
}

func (s *sessionTestServer) getOrCreateMuxer(string, *session, bool) (*muxer, error) {
	return &muxer{instance: s.instance}, nil
}
func (*sessionTestServer) closeSession(*session) {}

func TestSessionLifetime(t *testing.T) {
	for _, tc := range []struct{ name, reason string }{
		{"cancel", "terminated"},
		{"expire", "session expired"},
		{"expireAfterMuxerClose", "session expired"},
		{"cdn", "muxer instance closed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			muxCtx, stop := context.WithCancel(context.Background())
			defer stop()
			path := &sessionTestPath{removed: make(chan struct{})}
			res := &defs.PathAddReaderRes{Path: path, AuthRes: &auth.Result{}, Stream: &stream.Stream{}}
			if tc.reason == "session expired" {
				expiry := time.Now().Add(50 * time.Millisecond)
				res.AuthRes.ExpiresAt = &expiry
			}
			s := &session{
				ctx: ctx, chReady: make(chan struct{}), isCDN: tc.name == "cdn",
				pathManager: &sessionTestManager{result: res},
				server: &sessionTestServer{
					Writer:   test.NilLogger,
					instance: &muxerInstance{ctx: muxCtx, reader: &stream.Reader{}},
				},
			}
			s.lastRequestTime.Store(time.Now().UnixNano())
			result := make(chan error, 1)
			go func() { result <- s.runInner() }()
			select {
			case <-s.chReady:
			case <-time.After(3 * time.Second):
				t.Fatal("session did not start")
			}
			switch tc.name {
			case "cancel":
				cancel()
			case "cdn", "expireAfterMuxerClose":
				stop()
			}
			select {
			case err := <-result:
				require.EqualError(t, err, tc.reason)
			case <-time.After(3 * time.Second):
				t.Fatal("session did not close")
			}
			select {
			case <-path.removed:
			default:
				t.Fatal("reader not removed")
			}
		})
	}
}
