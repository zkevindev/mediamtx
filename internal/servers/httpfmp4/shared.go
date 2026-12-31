package httpfmp4

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/bluenviron/gohlslib/v2/pkg/codecparams"
	hlscodecs "github.com/bluenviron/gohlslib/v2/pkg/codecs"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/mpeg4audio"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mp4/codecs"
	"github.com/bluenviron/mediacommon/v2/pkg/seekablebuffer"

	"github.com/bluenviron/mediamtx/internal/logger"
	"github.com/bluenviron/mediamtx/internal/protocols/audiotranscode"
	"github.com/bluenviron/mediamtx/internal/servers/httplive"
	"github.com/bluenviron/mediamtx/internal/stream"
	"github.com/bluenviron/mediamtx/internal/unit"
)

var (
	sharedHubsMu sync.Mutex
	sharedHubs   = make(map[*stream.Stream]*sharedHub)
)

type sharedChunk struct {
	contentType string
	init        []byte
	data        []byte
}

type sharedSubscriber struct {
	hub        *sharedHub
	ch         chan sharedChunk
	errCh      chan error
	waitingKey bool
	needInit   bool
	dropped    atomic.Uint64
	untrack    func()
	closeOnce  sync.Once
}

func (sub *sharedSubscriber) Formats() []format.Format {
	return sub.hub.formats
}

func (sub *sharedSubscriber) HEVCMode() string {
	return ""
}

func (sub *sharedSubscriber) Dropped() uint64 {
	return sub.dropped.Load() + sub.hub.reader.OutboundFramesDiscarded()
}

func (sub *sharedSubscriber) fail(err error) {
	select {
	case sub.errCh <- err:
	default:
	}
}

func (sub *sharedSubscriber) Serve(ctx context.Context, w http.ResponseWriter) error {
	rc := http.NewResponseController(w)
	headersSent := false
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-sub.errCh:
			return err
		case chunk := <-sub.ch:
			if !headersSent && chunk.contentType != "" {
				w.Header().Set("Content-Type", chunk.contentType)
				headersSent = true
			}
			if len(chunk.init) != 0 {
				if _, err := w.Write(chunk.init); err != nil {
					return err
				}
			}
			if len(chunk.data) != 0 {
				if _, err := w.Write(chunk.data); err != nil {
					return err
				}
			}
			if err := rc.Flush(); err != nil {
				return err
			}
		}
	}
}

func (sub *sharedSubscriber) Close() {
	sub.closeOnce.Do(func() {
		if sub.untrack != nil {
			sub.untrack()
		}
		h := sub.hub
		sharedHubsMu.Lock()
		h.mu.Lock()
		delete(h.subs, sub)
		empty := len(h.subs) == 0
		if empty && sharedHubs[h.strm] == h {
			delete(sharedHubs, h.strm)
		}
		h.mu.Unlock()
		sharedHubsMu.Unlock()

		if empty {
			h.removeReader()
		}
	})
}

func (h *sharedHub) removeReader() {
	h.removeOnce.Do(func() {
		h.strm.RemoveReader(h.reader)
	})
}

// sharedHub builds fMP4 init segments and fragments once per Stream and
// broadcasts immutable fragment slices to all live HTTP-fMP4 viewers.
type sharedHub struct {
	strm         *stream.Stream
	parent       logger.Writer
	reader       *stream.Reader
	formats      []format.Format
	video, audio *track
	extract      func([][]byte, int64) (int64, error)
	started      bool
	sequence     uint32
	size         int
	partHasKey   bool
	contentType  string
	initBytes    []byte
	buf          seekablebuffer.Buffer

	mu         sync.Mutex
	subs       map[*sharedSubscriber]struct{}
	removeOnce sync.Once
}

func (h *sharedHub) Log(level logger.Level, msg string, args ...any) {
	if h.parent != nil {
		h.parent.Log(level, "[shared-fmp4] "+msg, args...)
	}
}

func (h *sharedHub) buildInit() error {
	var init fmp4.Init
	var params []string
	mime := "audio/mp4"
	if h.video != nil {
		mime = "video/mp4"
		init.Tracks = append(init.Tracks, h.video.init)
		switch c := h.video.init.Codec.(type) {
		case *codecs.H264:
			params = append(params, codecparams.Marshal(&hlscodecs.H264{SPS: c.SPS}))
		case *codecs.H265:
			params = append(params, codecparams.Marshal(&hlscodecs.H265{SPS: c.SPS}))
		}
	}
	if h.audio != nil {
		init.Tracks = append(init.Tracks, h.audio.init)
		c := h.audio.init.Codec.(*codecs.MPEG4Audio)
		params = append(params, codecparams.Marshal(&hlscodecs.MPEG4Audio{Config: c.Config}))
	}
	h.buf.Reset()
	if err := init.Marshal(&h.buf); err != nil {
		return err
	}
	h.contentType = mime + `; codecs="` + strings.Join(params, ",") + `"`
	h.initBytes = append([]byte(nil), h.buf.Bytes()...)
	return nil
}

func (h *sharedHub) broadcastInit() {
	ct := h.contentType
	init := h.initBytes
	h.mu.Lock()
	for sub := range h.subs {
		sub.needInit = true
		if sub.waitingKey {
			continue
		}
		select {
		case sub.ch <- sharedChunk{contentType: ct, init: init}:
			sub.needInit = false
		default:
			sub.dropped.Add(1)
			if h.video != nil {
				sub.waitingKey = true
			}
		}
	}
	h.mu.Unlock()
}

func (h *sharedHub) flush() error {
	var tracks [2]*fmp4.PartTrack
	part := fmp4.Part{SequenceNumber: h.sequence + 1, Tracks: tracks[:0]}
	for _, t := range []*track{h.video, h.audio} {
		if t != nil && t.part != nil {
			part.Tracks = append(part.Tracks, t.part)
			t.part = nil
		}
	}
	if len(part.Tracks) == 0 {
		return nil
	}
	h.sequence++
	size := h.size
	h.size = 0
	isKeyPart := h.partHasKey
	h.partHasKey = false

	var data []byte
	if size > math.MaxInt32/2 {
		h.buf.Reset()
		if err := part.Marshal(&h.buf); err != nil {
			return err
		}
		data = append([]byte(nil), h.buf.Bytes()...)
	} else {
		data = appendFragment(nil, part, size)
	}

	ct := h.contentType
	init := h.initBytes
	h.mu.Lock()
	for sub := range h.subs {
		if sub.waitingKey && !isKeyPart {
			continue
		}
		chunk := sharedChunk{data: data}
		if sub.needInit {
			chunk.contentType = ct
			chunk.init = init
		}
		select {
		case sub.ch <- chunk:
			sub.waitingKey = false
			sub.needInit = false
		default:
			sub.dropped.Add(1)
			if h.video != nil {
				sub.waitingKey = true
			}
		}
	}
	h.mu.Unlock()
	return nil
}

func (h *sharedHub) push(t *track, dts int64, sample *fmp4.Sample) error {
	dts -= t.origin
	if dts < 0 {
		return nil
	}
	if t.pending != nil {
		delta := dts - t.lastDTS
		if delta <= 0 || delta > math.MaxUint32 {
			return fmt.Errorf("invalid track %d sample duration: %d", t.init.ID, delta)
		}
		// Flush before a video sync sample so every keyframe starts a clean
		// fragment boundary for late-joining viewers.
		if t == h.video && !t.pending.IsNonSyncSample && (t.part != nil || (h.audio != nil && h.audio.part != nil)) {
			if err := h.flush(); err != nil {
				return err
			}
		}
		t.pending.Duration = uint32(delta)
		if t.part == nil {
			t.part = &fmp4.PartTrack{ID: t.init.ID, BaseTime: uint64(t.lastDTS)}
			if t == h.video && !t.pending.IsNonSyncSample {
				h.partHasKey = true
			}
		}
		t.part.Samples = append(t.part.Samples, t.pending)
		h.size += len(t.pending.Payload)
		if (h.sequence == 0 && t == h.video) ||
			(h.partHasKey && t == h.video && len(t.part.Samples) == 1) ||
			(uint64(dts)-t.part.BaseTime)*1000 >= uint64(t.init.TimeScale)*150 ||
			h.size >= 4<<20 {
			if err := h.flush(); err != nil {
				return err
			}
		}
	}
	t.lastDTS, t.pending = dts, sample
	return nil
}

func (h *sharedHub) writeVideo(u *unit.Unit) error {
	if u.NilPayload() {
		return nil
	}
	au, key, skip, config, ok := parseVideoUnit(h.video.init.Codec, u)
	if !ok || (!h.started && !key) {
		return nil
	}
	var dts int64
	if u.HasVideoMeta {
		dts = u.DTS
	} else {
		var err error
		dts, err = h.extract(au, u.PTS)
		if err != nil {
			return err
		}
	}
	payload, err := u.AVCC(skip)
	if err != nil {
		return err
	}
	if !h.started {
		h.video.origin = dts
		if h.audio != nil {
			rate := int64(h.audio.init.TimeScale)
			h.audio.origin = dts/90000*rate + dts%90000*rate/90000
		}
	}
	err = h.push(h.video, dts, &fmp4.Sample{Payload: payload, IsNonSyncSample: !key, PTSOffset: int32(u.PTS - dts)})
	if err != nil {
		return err
	}
	if config != nil {
		if err = h.flush(); err != nil {
			return err
		}
		h.video.init.Codec = config
		if err = h.buildInit(); err != nil {
			return err
		}
		h.started = true
		h.broadcastInit()
	}
	return nil
}

func (h *sharedHub) writeAudio(u *unit.Unit) error {
	if u.NilPayload() || (h.video != nil && !h.started) {
		return nil
	}
	if !h.started {
		h.audio.origin = u.PTS
		h.started = true
	}
	for i, au := range u.Payload.(unit.PayloadMPEG4Audio) {
		pts := u.PTS + int64(i)*mpeg4audio.SamplesPerAccessUnit
		if err := h.push(h.audio, pts, &fmp4.Sample{Payload: au}); err != nil {
			return err
		}
	}
	return nil
}

func subscribeShared(strm *stream.Stream, parent logger.Writer) (httplive.SharedStream, error) {
	sharedHubsMu.Lock()
	defer sharedHubsMu.Unlock()

	h := sharedHubs[strm]
	if h == nil {
		h = &sharedHub{
			strm:   strm,
			parent: parent,
			subs:   make(map[*sharedSubscriber]struct{}),
		}
		h.reader = &stream.Reader{
			CameraSource:      strm.CameraSource,
			SkipOutboundBytes: true,
			AVCCVideo:         true,
			Parent:            h,
		}

		desc := strm.OrigDesc
		var avc *format.H264
		var hevc *format.H265
		if media := desc.FindFormat(&avc); media != nil {
			d := &h264.DTSExtractor{}
			d.Initialize()
			h.extract = d.Extract
			h.reader.OnData(media, avc, h.writeVideo)
		} else if media = desc.FindFormat(&hevc); media != nil {
			d := &h265.DTSExtractor{}
			d.Initialize()
			h.extract = d.Extract
			h.reader.OnData(media, hevc, h.writeVideo)
		}
		if h.extract != nil {
			h.video = &track{init: &fmp4.InitTrack{ID: 1, TimeScale: 90000}}
		}
		if aac := audiotranscode.FindAAC(desc, h.reader, h.writeAudio); aac != nil {
			if aac.Config == nil || aac.ClockRate() <= 0 {
				return nil, fmt.Errorf("invalid AAC configuration")
			}
			h.audio = &track{init: &fmp4.InitTrack{
				ID: 2, TimeScale: uint32(aac.ClockRate()), Codec: &codecs.MPEG4Audio{Config: *aac.Config},
			}}
		}
		if h.audio == nil && h.video == nil {
			return nil, fmt.Errorf("HTTP-fMP4 requires H264, H265 or AAC")
		}
		h.formats = h.reader.OutputFormats()
		if h.video == nil {
			if err := h.buildInit(); err != nil {
				return nil, err
			}
		}

		sub := &sharedSubscriber{
			hub:        h,
			ch:         make(chan sharedChunk, 16),
			errCh:      make(chan error, 1),
			waitingKey: h.video != nil,
			needInit:   h.video != nil,
		}
		if h.video == nil {
			sub.ch <- sharedChunk{contentType: h.contentType, init: h.initBytes}
		}
		h.subs[sub] = struct{}{}
		sharedHubs[strm] = h
		sub.untrack = strm.TrackMuxerViewer(h.reader)
		strm.AddReader(h.reader)

		go func() {
			err := <-h.reader.Error()
			if err == nil {
				return
			}
			sharedHubsMu.Lock()
			h.mu.Lock()
			if sharedHubs[h.strm] == h {
				delete(sharedHubs, h.strm)
			}
			for active := range h.subs {
				active.fail(err)
			}
			h.mu.Unlock()
			sharedHubsMu.Unlock()
			h.removeReader()
		}()

		return sub, nil
	}

	sub := &sharedSubscriber{
		hub:        h,
		ch:         make(chan sharedChunk, 16),
		errCh:      make(chan error, 1),
		waitingKey: h.video != nil,
		needInit:   h.video != nil,
	}
	if h.video == nil {
		sub.ch <- sharedChunk{contentType: h.contentType, init: h.initBytes}
	}
	h.mu.Lock()
	h.subs[sub] = struct{}{}
	h.mu.Unlock()
	sub.untrack = strm.TrackMuxerViewer(h.reader)
	return sub, nil
}
