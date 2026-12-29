package stream

import (
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"

	"github.com/bluenviron/mediamtx/internal/conf"
	"github.com/bluenviron/mediamtx/internal/unit"
)

const (
	// Bound metadata even on a stream of tiny packets with a frozen clock.
	maxGOPCacheUnits = 16384
	gopMaxGap        = 5 * time.Second
	gopReorderWindow = 500 * time.Millisecond
)

type gopEntry struct {
	format *streamFormat
	unit   *unit.Unit
	size   uint64
}

type cachedGOP struct {
	start   time.Duration
	size    uint64
	entries []gopEntry
}

type gopClock struct {
	pts time.Duration
	ntp time.Time
}

// Writers on different tracks can hold Stream.mutex for reading concurrently.
// Subscription and reconfiguration hold it exclusively and see a complete prefix.
type gopCache struct {
	mutex       sync.Mutex
	videoMedia  *description.Media
	video       *streamFormat
	maxDuration time.Duration
	maxSize     uint64
	fastSend    time.Duration

	clocks    map[*streamFormat]gopClock
	lastVideo time.Time
	groups    []cachedGOP
	size      uint64
	count     int
}

// ConfigureGOPCache applies path settings without interrupting existing readers.
func (s *Stream) ConfigureGOPCache(p *conf.Path) {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	if !p.GOPCache && s.gopCache == nil {
		return
	}
	if p.GOPCache && s.gopCache == nil {
		c := &gopCache{clocks: make(map[*streamFormat]gopClock)}
		for _, sm := range s.medias {
			for _, sf := range sm.formats {
				if sf.video {
					// Different video tracks need independent random access points.
					if c.video != nil {
						return
					}
					switch sf.origFormat.(type) {
					case *format.H264, *format.H265:
						c.videoMedia, c.video = sm.origMedia, sf
					default:
						return
					}
				}
			}
		}
		if c.video == nil {
			return
		}
		s.gopCache = c
	}
	if p.GOPCache {
		c := s.gopCache
		c.maxDuration = time.Duration(p.GOPCacheMaxDuration)
		c.maxSize = uint64(p.GOPCacheMaxSize)
		c.fastSend = time.Duration(p.GOPCacheFastSend)
		c.trim()
	} else {
		s.gopCache = nil
	}

	for _, sm := range s.medias {
		if sm.origMedia.Type == description.MediaTypeVideo || sm.origMedia.Type == description.MediaTypeAudio {
			for _, sf := range sm.formats {
				sf.gopCache = s.gopCache
			}
		}
	}
}

// GOPCacheEnabled reports whether the stream can serve cached GOPs.
func (s *Stream) GOPCacheEnabled() bool {
	s.mutex.RLock()
	defer s.mutex.RUnlock()
	return s.gopCache != nil
}

func (c *gopCache) reset() {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	c.clear()
}

func (c *gopCache) clear() {
	c.groups = nil
	c.size = 0
	c.count = 0
	c.lastVideo = time.Time{}
	clear(c.clocks)
}

func (c *gopCache) trim() {
	for len(c.groups) != 0 && (c.size > c.maxSize || c.count > maxGOPCacheUnits ||
		c.clocks[c.video].pts-c.groups[0].start > c.maxDuration) {
		c.size -= c.groups[0].size
		c.count -= len(c.groups[0].entries)
		c.groups[0] = cachedGOP{}
		c.groups = c.groups[1:]
	}
}

func ptsJump(prev, pts time.Duration) bool {
	// Video arrives in decode order. B-frames can have a lower PTS than the
	// preceding reference frame. RTP wrap is already unwrapped into int64 PTS.
	return (pts == 0 && prev > 0) || pts < prev-gopReorderWindow || pts > prev+gopMaxGap
}

func (t gopClock) discontinuity(pts time.Duration, ntp time.Time) bool {
	if ptsJump(t.pts, pts) {
		return true
	}
	if !ntp.IsZero() && !t.ntp.IsZero() {
		diff := ntp.Sub(t.ntp)
		return diff < -gopReorderWindow || diff > gopMaxGap
	}
	return false
}

func randomAccess(u *unit.Unit) bool {
	switch au := u.Payload.(type) {
	case unit.PayloadH264:
		return h264.IsRandomAccess(au)
	case unit.PayloadH265:
		return h265.IsRandomAccess(au)
	}
	return false
}

func (c *gopCache) write(sf *streamFormat, u *unit.Unit, size uint64) {
	if sf.origFormat.ClockRate() <= 0 || (u.NilPayload() && (sf.video || size == 0)) {
		return
	}

	pts := multiplyAndDivide2(time.Duration(u.PTS), time.Second, time.Duration(sf.origFormat.ClockRate()))
	key := sf.video && randomAccess(u)
	mediaSize := size
	if sf.video {
		// In RTP pass-through mode the decoded access unit can be much
		// larger than the single packet that completed it.
		var au [][]byte
		switch v := u.Payload.(type) {
		case unit.PayloadH264:
			au = v
		case unit.PayloadH265:
			au = v
		}
		var n uint64
		for _, nalu := range au {
			n += uint64(len(nalu))
		}
		mediaSize = max(mediaSize, n)
	}

	c.mutex.Lock()
	defer c.mutex.Unlock()

	now := time.Now()
	prev, ok := c.clocks[sf]
	if (ok && prev.discontinuity(pts, u.NTP)) ||
		(!c.lastVideo.IsZero() && now.Sub(c.lastVideo) > c.maxDuration) {
		c.clear()
		ok = false
	}
	if key {
		// The remuxer only prepends parameter sets when all are available.
		switch f := sf.outFormat.(type) {
		case *format.H264:
			if f.SPS == nil || f.PPS == nil {
				c.clear()
				return
			}
		case *format.H265:
			if f.VPS == nil || f.SPS == nil || f.PPS == nil {
				c.clear()
				return
			}
		}
		c.groups = append(c.groups, cachedGOP{start: pts})
	}
	if len(c.groups) == 0 {
		return
	}
	if sf.video {
		c.lastVideo = now
	} else if !ok && (pts < c.groups[0].start-gopReorderWindow || pts > c.clocks[c.video].pts+gopReorderWindow) {
		// A delayed audio packet from before a video reset can still arrive.
		return
	}
	if !ok || pts >= prev.pts {
		c.clocks[sf] = gopClock{pts: pts, ntp: u.NTP}
	}

	g := &c.groups[len(c.groups)-1]
	g.entries = append(g.entries, gopEntry{format: sf, unit: u, size: mediaSize})
	g.size += mediaSize
	c.size += mediaSize
	c.count++
	c.trim()
}

func fastSendDuration(rawQuery string, fallback time.Duration) time.Duration {
	q, _ := url.ParseQuery(rawQuery)
	v := q.Get("fastsend")
	if v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			d, err = time.ParseDuration(v + "s")
		}
		if err == nil && d >= 0 {
			return d
		}
	}
	return fallback
}

// Called with Stream.mutex held exclusively. Only the group descriptors need
// copying. Writers append to the tail and never overwrite published entries.
func (c *gopCache) snapshot(duration time.Duration) []cachedGOP {
	if len(c.groups) == 0 || time.Since(c.lastVideo) > c.maxDuration {
		return nil
	}
	start := len(c.groups) - 1
	target := c.clocks[c.video].pts - min(duration, c.maxDuration)
	for start > 0 && c.groups[start].start > target {
		start--
	}
	return slices.Clone(c.groups[start:])
}

// Replay on the reader goroutine, never under the stream lock.
func (r *Reader) replay(groups []cachedGOP, callbacks map[*streamFormat]OnDataFunc) error {
	converters := make(map[*streamFormat]AudioTranscoder)
	defer func() {
		for _, converter := range converters {
			converter.Close()
		}
	}()

	for _, g := range groups {
		for _, entry := range g.entries {
			select {
			case <-r.done:
				return nil
			default:
			}
			sf := entry.format
			cb := callbacks[sf]
			if cb == nil {
				continue
			}
			if !r.SkipOutboundBytes {
				sf.outboundBytes.Add(entry.size)
			}
			if conversion, ok := r.audioTranscoders[sf.origFormat]; ok {
				// Never feed old input into the shared live encoder.
				converter := converters[sf]
				if converter == nil {
					converter = conversion.create()
					converters[sf] = converter
				}
				units, err := converter.Transcode(entry.unit)
				if err != nil {
					return err
				}
				for _, u := range units {
					if err = cb(u); err != nil {
						return err
					}
				}
			} else if err := cb(entry.unit); err != nil {
				return err
			}
		}
	}
	return nil
}
