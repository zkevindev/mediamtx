package srt

import (
	"sync"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/format"
	srt "github.com/datarhei/gosrt"

	"github.com/bluenviron/mediamtx/internal/logger"
	"github.com/bluenviron/mediamtx/internal/protocols/mpegts"
	"github.com/bluenviron/mediamtx/internal/stream"
)

type sliceWriter struct {
	buf []byte
}

func (w *sliceWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	return len(p), nil
}

func (w *sliceWriter) reset() {
	if cap(w.buf) > 256<<10 {
		w.buf = nil
	} else {
		w.buf = w.buf[:0]
	}
}

type sharedSubscriber struct {
	muxer        *sharedMuxer
	sconn        srt.Conn
	writeTimeout time.Duration
	lastDeadline time.Time
	waitingKey   bool
	needTables   bool
	failed       bool
	errCh        chan error
	untrack      func()
	closeOnce    sync.Once
}

func (sub *sharedSubscriber) Formats() []format.Format {
	return sub.muxer.formats
}

func (sub *sharedSubscriber) Error() <-chan error {
	return sub.errCh
}

func (sub *sharedSubscriber) OutboundFramesDiscarded() uint64 {
	return sub.muxer.reader.OutboundFramesDiscarded()
}

func (sub *sharedSubscriber) fail(err error) {
	select {
	case sub.errCh <- err:
	default:
	}
}

func (sub *sharedSubscriber) Close() {
	sub.closeOnce.Do(func() {
		if sub.untrack != nil {
			sub.untrack()
		}
		m := sub.muxer
		s := m.server

		s.muxersMu.Lock()
		m.mu.Lock()
		delete(m.subs, sub)
		empty := len(m.subs) == 0
		if empty {
			m.dead = true
			if s.muxers[m.strm] == m {
				delete(s.muxers, m.strm)
			}
		}
		m.mu.Unlock()
		s.muxersMu.Unlock()

		if empty {
			m.removeReader()
		}
	})
}

func (m *sharedMuxer) removeReader() {
	m.removeOnce.Do(func() {
		m.strm.RemoveReader(m.reader)
	})
}

// sharedMuxer runs a single MPEG-TS muxer per Stream and fans out the
// resulting immutable TS byte slices directly to each subscriber's non-blocking
// SRT connection.
type sharedMuxer struct {
	server   *Server
	strm     *stream.Stream
	reader   *stream.Reader
	formats  []format.Format
	hasVideo bool
	tables   []byte
	writer   sliceWriter

	mu         sync.Mutex
	subs       map[*sharedSubscriber]struct{}
	snap       []*sharedSubscriber
	dead       bool
	removeOnce sync.Once
}

// Log implements logger.Writer.
func (m *sharedMuxer) Log(level logger.Level, format string, args ...any) {
	m.server.Log(level, "[shared-mpegts] "+format, args...)
}

func (m *sharedMuxer) flushUnit(isVideo, randomAccess bool) error {
	data := m.writer.buf
	if len(data) == 0 {
		return nil
	}

	m.mu.Lock()
	m.snap = m.snap[:0]
	for sub := range m.subs {
		m.snap = append(m.snap, sub)
	}
	subs := m.snap
	m.mu.Unlock()

	now := time.Now()
	for _, sub := range subs {
		if sub.failed {
			continue
		}
		if sub.waitingKey {
			if !isVideo || !randomAccess {
				continue
			}
			sub.waitingKey = false
		}
		if sub.writeTimeout > 0 && now.Sub(sub.lastDeadline) >= time.Second {
			_ = sub.sconn.SetWriteDeadline(now.Add(sub.writeTimeout))
			sub.lastDeadline = now
		}
		if sub.needTables {
			if len(m.tables) != 0 {
				if _, err := sub.sconn.Write(m.tables); err != nil {
					sub.failed = true
					sub.fail(err)
					continue
				}
			}
			sub.needTables = false
		}
		if _, err := sub.sconn.Write(data); err != nil {
			sub.failed = true
			sub.fail(err)
		}
	}

	m.writer.reset()
	return nil
}

func (s *Server) subscribeSharedMuxer(
	strm *stream.Stream,
	sconn srt.Conn,
	writeTimeout time.Duration,
) (*sharedSubscriber, error) {
	s.muxersMu.Lock()
	defer s.muxersMu.Unlock()

	m := s.muxers[strm]
	if m == nil {
		m = &sharedMuxer{
			server: s,
			strm:   strm,
			subs:   make(map[*sharedSubscriber]struct{}),
		}
		m.reader = &stream.Reader{
			FrameVideo:        true,
			SkipOutboundBytes: true,
			CameraSource:      strm.CameraSource,
			Parent:            m,
		}
		hasVideo, writeTables, err := mpegts.FromStreamShared(strm.OrigDesc, m.reader, &m.writer, m.flushUnit)
		if err != nil {
			return nil, err
		}
		m.hasVideo = hasVideo
		m.formats = m.reader.Formats()
		if !hasVideo {
			if err = writeTables(); err != nil {
				return nil, err
			}
			m.tables = append([]byte(nil), m.writer.buf...)
			m.writer.reset()
		}

		sub := &sharedSubscriber{
			muxer:        m,
			sconn:        sconn,
			writeTimeout: writeTimeout,
			waitingKey:   m.hasVideo,
			needTables:   !m.hasVideo,
			errCh:        make(chan error, 1),
		}
		m.subs[sub] = struct{}{}
		s.muxers[strm] = m

		sub.untrack = strm.TrackMuxerViewer(m.reader)
		strm.AddReader(m.reader)

		go func() {
			readErr := <-m.reader.Error()
			if readErr == nil {
				return
			}
			s.muxersMu.Lock()
			m.mu.Lock()
			m.dead = true
			if s.muxers[m.strm] == m {
				delete(s.muxers, m.strm)
			}
			for active := range m.subs {
				active.fail(readErr)
			}
			m.mu.Unlock()
			s.muxersMu.Unlock()
			m.removeReader()
		}()

		return sub, nil
	}

	sub := &sharedSubscriber{
		muxer:        m,
		sconn:        sconn,
		writeTimeout: writeTimeout,
		waitingKey:   m.hasVideo,
		needTables:   !m.hasVideo,
		errCh:        make(chan error, 1),
	}
	m.mu.Lock()
	m.subs[sub] = struct{}{}
	m.mu.Unlock()

	sub.untrack = strm.TrackMuxerViewer(m.reader)
	return sub, nil
}
