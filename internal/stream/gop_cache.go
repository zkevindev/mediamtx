package stream

import (
	"bytes"
	"net/url"
	"slices"
	"sync"
	"sync/atomic"
	"time"
	"weak"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/pion/rtp"

	"github.com/bluenviron/mediamtx/internal/conf"
	"github.com/bluenviron/mediamtx/internal/unit"
)

const (
	// Bound metadata even on a stream of tiny packets with a frozen clock.
	maxGOPCacheUnits = 16384
	// Bound the live heap without allocating one mapping per frame.
	gopBlockSize     = 128 << 10
	gopMaxGap        = 5 * time.Second
	gopReorderWindow = 500 * time.Millisecond
)

type gopEntry struct {
	format *streamFormat
	unit   *unit.Unit
	size   uint64
	// For locally fragmented video, retain the AU once and reproduce the
	// same packet boundaries and header values only on replay.
	fragments *videoFragments
}

type videoFragments struct {
	ssrc, timestamp uint32
	seq             uint16
	mu              sync.Mutex
	last            weak.Pointer[unit.Unit]
	tail            *cachedTail
}

// A pass-through FU end packet duplicates the end of the decoded NALU.
// Keep its original RTP header and FU prefix, and reference the bytes that
// history already owns. Only a non-packetizing RTP replay needs a new copy.
type cachedTail struct {
	packet rtp.Packet
	prefix [3]byte
	n      int
}

func compactTail(u *unit.Unit) *cachedTail {
	if len(u.RTPPackets) != 1 {
		return nil
	}
	p := u.RTPPackets[0]
	if len(p.Payload) < 256 || p.Extension || p.Raw != nil { //nolint:staticcheck // Preserve legacy Raw data.
		return nil
	}
	var au [][]byte
	var n int
	switch payload := u.Payload.(type) {
	case unit.PayloadH264:
		if p.Payload[0]&31 != 28 || p.Payload[1]&0xc0 != 0x40 {
			return nil
		}
		au, n = payload, 2
	case unit.PayloadH265:
		if (p.Payload[0]>>1)&63 != 49 || p.Payload[2]&0xc0 != 0x40 {
			return nil
		}
		au, n = payload, 3
	default:
		return nil
	}
	if len(au) == 0 {
		return nil
	}
	last := au[len(au)-1]
	if !bytes.HasSuffix(last, p.Payload[n:]) {
		return nil
	}
	tail := &cachedTail{packet: *p, n: n}
	copy(tail.prefix[:], p.Payload[:n])
	tail.packet.Payload = last[len(last)-(len(p.Payload)-n):]
	return tail
}

func (e gopEntry) restore(r *Reader) (*unit.Unit, error) {
	if r.FragmentedVideo && r.enqueue != nil && e.unit.VideoFragments != nil {
		return e.unit, nil
	}
	if e.fragments == nil || r.AVCCVideo || (!r.SharedVideoRTP && len(e.unit.RTPPackets) != 0) {
		return e.unit, nil
	}

	h := e.fragments
	if !r.SharedVideoRTP && h.tail != nil {
		tail := h.tail
		p := tail.packet
		p.Payload = make([]byte, tail.n+len(tail.packet.Payload))
		copy(p.Payload, tail.prefix[:tail.n])
		copy(p.Payload[tail.n:], tail.packet.Payload)
		out := *e.unit
		out.RTPPackets = []*rtp.Packet{&p}
		return &out, nil
	}
	// Allow simultaneous RTSP joins to reuse packetization without pinning
	// a second copy of every AU for the entire history window.
	if r.SharedVideoRTP {
		h.mu.Lock()
		defer h.mu.Unlock()
		if u := h.last.Value(); u != nil {
			return u, nil
		}
	}
	enc, err := newRTPEncoder(e.format.outFormat, e.format.rtspRTPMaxPayloadSize, &h.ssrc, &h.seq)
	if err != nil {
		return nil, err
	}
	u := *e.unit
	u.VideoFragments = nil
	u.VideoPacketized = true
	u.RTPPackets, err = enc.encode(u.Payload)
	if err != nil {
		return nil, err
	}
	for _, p := range u.RTPPackets {
		p.Timestamp += h.timestamp
	}
	if r.SharedVideoRTP {
		h.last = weak.Make(&u)
	}
	return &u, nil
}

type cachedGOP struct {
	start time.Duration
	size  uint64
	// Both slices are append-only. Snapshots retain their own slice headers.
	sealed   []*sealedGOP
	entries  []gopEntry
	tailSize uint64
}

func (g *cachedGOP) sealTail() {
	if len(g.entries) == 0 {
		return
	}
	g.sealed = append(g.sealed, sealGOP(g.entries))
	g.entries = nil
	g.tailSize = 0
}

func (g *cachedGOP) entryCount() int {
	n := len(g.entries)
	for _, block := range g.sealed {
		n += len(block.entries)
	}
	return n
}

type gopClock struct {
	pts time.Duration
	ntp time.Time
}

// Writers on different tracks can hold Stream.mutex for reading concurrently.
// Subscription and reconfiguration hold it exclusively and see a complete prefix.
type gopCache struct {
	avccReplays atomic.Int32
	stream      *Stream
	videoOut    *description.Media
	mutex       sync.Mutex
	videoMedia  *description.Media
	video       *streamFormat
	maxDuration time.Duration
	maxSize     uint64
	maxGroups   int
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
		c := &gopCache{stream: s, clocks: make(map[*streamFormat]gopClock)}
		for _, sm := range s.medias {
			for _, sf := range sm.formats {
				if sf.video {
					// Different video tracks need independent random access points.
					if c.video != nil {
						return
					}
					switch sf.origFormat.(type) {
					case *format.H264, *format.H265:
						c.videoMedia, c.videoOut, c.video = sm.origMedia, sm.outMedia, sf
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
		c.maxGroups = p.GOPCacheMaxGroups
		c.fastSend = time.Duration(p.GOPCacheFastSend)
		c.trim()
	} else {
		if s.gopCache != nil {
			s.gopCache.reset()
		}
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
	releaseGroups(c.groups)
	c.groups = nil
	c.size = 0
	c.count = 0
	c.lastVideo = time.Time{}
	clear(c.clocks)
}

func (c *gopCache) trim() {
	for len(c.groups) != 0 && (c.size > c.maxSize || c.count > maxGOPCacheUnits ||
		(c.maxGroups > 0 && len(c.groups) > c.maxGroups) ||
		c.clocks[c.video].pts-c.groups[0].start > c.maxDuration) {
		c.size -= c.groups[0].size
		c.count -= c.groups[0].entryCount()
		releaseGroups(c.groups[:1])
		copy(c.groups, c.groups[1:])
		c.groups[len(c.groups)-1] = cachedGOP{}
		c.groups = c.groups[:len(c.groups)-1]
	}
	if len(c.groups) == 0 {
		c.groups = nil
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

func (c *gopCache) write(sf *streamFormat, u *unit.Unit, size uint64, fragments *videoFragments) {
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
		if c.maxGroups != 1 && len(c.groups) != 0 {
			c.groups[len(c.groups)-1].sealTail()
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
	entry := gopEntry{format: sf, unit: u, size: mediaSize, fragments: fragments}
	if f := u.VideoFragments; f != nil {
		entry.fragments = &videoFragments{ssrc: f.SSRC, timestamp: f.Timestamp, seq: f.Sequence}
	} else if fragments != nil {
		if tail := compactTail(u); tail != nil {
			fragments.tail = tail
			cached := *u
			cached.RTPPackets = nil
			entry.unit = &cached
		}
	} else if sf.video && u.VideoPacketized && len(u.RTPPackets) > 1 {
		p := u.RTPPackets[0]
		entry.fragments = &videoFragments{ssrc: p.SSRC, timestamp: p.Timestamp, seq: p.SequenceNumber}
		// Reuse a still-live immutable packet set for a simultaneous join.
		// The weak reference never keeps a second copy alive for the GOP.
		entry.fragments.last = weak.Make(u)
		cached := *u
		cached.RTPPackets = nil
		cached.VideoPacketized = false
		entry.unit = &cached
	}
	g.entries = append(g.entries, entry)
	g.size += mediaSize
	g.tailSize += mediaSize
	// A single GOP is evicted at the next keyframe. Compact completed
	// prefixes while it is still open, keeping one logical replay group.
	if c.maxGroups == 1 && sf.video && g.tailSize >= gopBlockSize && g.size <= c.maxSize {
		g.sealTail()
	}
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
	out := slices.Clone(c.groups[start:])
	for i := range out {
		for _, block := range out[i].sealed {
			block.retain()
		}
	}
	return out
}

// Give TCP readers a chance to drain their first frames when a crowd
// requests several GOPs at once. Account for time spent writing and never
// wait on another reader. The first frame is delivered before any pacing.
type replayPacer struct {
	active *atomic.Int32
	start  time.Time
	bytes  uint64
	sent   uint64
	timer  *time.Timer
}

func (p *replayPacer) wait(size uint64, done <-chan struct{}) bool {
	p.bytes += size
	if p.bytes < 32*1024 {
		return true
	}
	n := p.active.Load()
	// While clients are opening their decoders, the first few writes
	// compete with handshakes and the publisher for socket buffers.
	starting := p.sent < 192*1024 && n >= 8
	if !starting && n < 32 && p.bytes < 64*1024 {
		return true
	}
	if n >= 8 {
		// Increase the aggregate target after the initial burst. Bound
		// each wait even for large frames or very large audiences.
		rate, ceiling := time.Duration(512<<20), 16*time.Millisecond
		if starting {
			rate, ceiling = 32<<20, 64*time.Millisecond
		} else if n >= 32 {
			rate, ceiling = 256<<20, 32*time.Millisecond
		}
		delay := min(time.Duration(p.bytes)*time.Second/rate*time.Duration(n), ceiling)
		if left := delay - time.Since(p.start); left > 0 {
			if p.timer == nil {
				p.timer = time.NewTimer(left)
			} else {
				p.timer.Reset(left)
			}
			select {
			case <-done:
				p.timer.Stop()
				return false
			case <-p.timer.C:
			}
		}
	}
	p.sent += p.bytes
	p.bytes = 0
	p.start = time.Now()
	return true
}

// Replay on the reader goroutine, never under the stream lock.
func (r *Reader) replay(c *gopCache, groups []cachedGOP, callbacks map[*streamFormat]OnDataFunc) error {
	defer r.releaseReplayGroups()
	var pace replayPacer
	if r.AVCCVideo && len(groups) > 1 {
		pace.active = &c.avccReplays
		pace.active.Add(1)
		defer pace.active.Add(-1)
		pace.start = time.Now()
	}

	converters := make(map[*streamFormat]AudioTranscoder)
	defer func() {
		for _, converter := range converters {
			converter.Close()
		}
	}()

	replayBlock := func(sealed *sealedGOP, entries []gopEntry) error {
		n := len(entries)
		if sealed != nil {
			n = len(sealed.entries)
		}
		for i := range n {
			select {
			case <-r.done:
				return nil
			default:
			}
			var sf *streamFormat
			var entrySize uint64
			if sealed != nil {
				se := &sealed.entries[i]
				sf, entrySize = se.format, se.size
			} else {
				sf, entrySize = entries[i].format, entries[i].size
			}
			cb := callbacks[sf]
			if cb == nil {
				continue
			}
			if !r.SkipOutboundBytes {
				sf.outboundBytes.Add(entrySize)
			}
			if conversion, ok := r.audioTranscoders[sf.origFormat]; ok {
				// Never feed old input into the shared live encoder.
				converter := converters[sf]
				if converter == nil {
					converter = conversion.create()
					converters[sf] = converter
				}
				var src *unit.Unit
				var err error
				if sealed != nil {
					src, err = sealed.restore(i, r)
					if err != nil {
						return err
					}
				} else {
					src = entries[i].unit
				}
				units, err := converter.Transcode(src)
				if err != nil {
					return err
				}
				for _, u := range units {
					if err = cb(u); err != nil {
						return err
					}
				}
			} else {
				var u *unit.Unit
				var err error
				if sealed != nil {
					u, err = sealed.restore(i, r)
				} else {
					u, err = entries[i].restore(r)
				}
				if err != nil {
					return err
				}
				if err = cb(u); err != nil {
					return err
				}
			}
			if pace.active != nil && !pace.wait(entrySize, r.done) {
				return nil
			}
		}
		return nil
	}
	for _, g := range groups {
		for _, block := range g.sealed {
			if err := replayBlock(block, nil); err != nil {
				return err
			}
		}
		if err := replayBlock(nil, g.entries); err != nil {
			return err
		}
	}
	return nil
}
