package core

import (
	"context"
	"os"
	"sync"
	"time"

	"github.com/bluenviron/mediamtx/internal/conf"
	"github.com/bluenviron/mediamtx/internal/defs"
)

// The receiver owns the counters across track changes and recorder restarts.
type recordingStats struct {
	mu           sync.Mutex
	closed       defs.APIGB28181Recording
	partDuration time.Duration
	partBytes    int64
}

func (s *recordingStats) progress(d time.Duration, size int64) {
	s.mu.Lock()
	s.partDuration, s.partBytes = d, size
	s.mu.Unlock()
}

func (s *recordingStats) complete(path string, d time.Duration) {
	info, err := os.Stat(path)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.partDuration, s.partBytes = 0, 0
	if err != nil || info.Size() == 0 {
		return
	}
	s.closed.SegmentCount++
	s.closed.RecordedBytes += info.Size()
	s.closed.RecordedDuration += d.Seconds()
	s.closed.LastSegment = path
}

func (s *recordingStats) snapshot(final bool) defs.APIGB28181Recording {
	s.mu.Lock()
	defer s.mu.Unlock()
	item := s.closed
	item.Finalized = final
	if !final {
		item.RecordedDuration += s.partDuration.Seconds()
		item.RecordedBytes += s.partBytes
	}
	return item
}

// GB28181Recording returns live and recently finalized media counters by receiver ID.
func (pm *pathManager) GB28181Recording(ctx context.Context, id string) (defs.APIGB28181Recording, error) {
	var item defs.APIGB28181Recording
	err := pm.receiverDo(ctx, func() error {
		for _, s := range pm.gbSessions {
			if s.id == id && s.recording != nil {
				item = s.recording.snapshot(false)
				return nil
			}
		}
		for i := range pm.closedRecordings {
			if pm.closedRecordings[i].ID == id {
				item = pm.closedRecordings[i]
				return nil
			}
		}
		return conf.ErrPathNotFound
	})
	return item, err
}
