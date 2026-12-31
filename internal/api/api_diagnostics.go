package api

import (
	"net/http"
	"slices"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/bluenviron/mediamtx/internal/conf"
	"github.com/bluenviron/mediamtx/internal/defs"
	"github.com/bluenviron/mediamtx/internal/formatlabel"
)

type packetSample struct {
	count, lost, reordered, late, drops, errors, invalid, repairs uint64
	transport                                                     string
	waiting                                                       bool
}

func packetStats(p *defs.APIPath) *packetSample {
	if p.Source != nil {
		if g := p.Source.GB28181; g != nil {
			return &packetSample{
				count: g.InboundRTPPackets, lost: g.InboundRTPPacketsLost, reordered: g.InboundRTPPacketsReordered,
				late: g.InboundRTPPacketsLate, drops: g.QueueDrops, errors: g.DecodeErrors, invalid: g.InboundRTPPacketsInError,
				transport: g.Transport, waiting: g.WaitingKeyFrame, repairs: g.TimestampRepairs,
			}
		}
		if j := p.Source.JT1078; j != nil {
			return &packetSample{
				count: j.InboundPackets, lost: j.MissingPackets, reordered: j.ReorderedPackets, late: j.LatePackets,
				drops: j.QueueDrops, errors: j.DecodeErrors, transport: j.Transport, waiting: j.WaitingKeyFrame,
			}
		}
	}
	return nil
}

func pathDiagnostics(a, b *defs.APIPath, elapsed time.Duration) defs.APIPathDiagnostics {
	d := defs.APIPathDiagnostics{
		Name:          b.Name,
		Online:        b.Online,
		Readers:       b.ReaderCount,
		SampleSeconds: elapsed.Seconds(),
		Status:        "healthy",
		Issues:        []string{},
		Codecs:        []string{},
	}
	if b.Source != nil {
		d.Source = string(b.Source.Type)
	}
	video := false
	for _, c := range b.Tracks {
		d.Codecs = append(d.Codecs, string(c))
		switch c {
		case formatlabel.AV1, formatlabel.VP9, formatlabel.VP8, formatlabel.H265, formatlabel.H264,
			formatlabel.MPEG4Video, formatlabel.MPEG1Video, formatlabel.MJPEG:
			video = true
		}
	}
	first, last := packetStats(a), packetStats(b)
	// Never subtract unsigned counters across discontinuities.
	changed := a.Online != b.Online || (a.OnlineTime == nil) != (b.OnlineTime == nil) ||
		(a.OnlineTime != nil && !a.OnlineTime.Equal(*b.OnlineTime)) ||
		(a.Source == nil) != (b.Source == nil) ||
		(a.Source != nil && (a.Source.ID != b.Source.ID || a.Source.Type != b.Source.Type)) ||
		!slices.Equal(a.Tracks, b.Tracks) || (first == nil) != (last == nil)
	delta := func(x, y uint64) uint64 {
		if y < x {
			changed = true
			return 0
		}
		return y - x
	}
	in, out := delta(a.InboundBytes, b.InboundBytes), delta(a.OutboundBytes, b.OutboundBytes)
	frames := delta(a.InboundVideoFrames, b.InboundVideoFrames)
	frameErrors := delta(a.InboundFramesInError, b.InboundFramesInError)
	var diff packetSample
	if first != nil && last != nil {
		diff = packetSample{
			count: delta(first.count, last.count), lost: delta(first.lost, last.lost),
			late: delta(first.late, last.late), reordered: delta(first.reordered, last.reordered),
			invalid: delta(first.invalid, last.invalid), errors: delta(first.errors, last.errors),
			drops: delta(first.drops, last.drops), repairs: delta(first.repairs, last.repairs),
		}
	}
	if changed || elapsed <= 0 {
		d.Status = "sampling"
		d.Issues = append(d.Issues, "sourceChanged")
		return d
	}
	d.Bitrate = float64(in) * 8 / d.SampleSeconds
	d.OutboundBitrate = float64(out) * 8 / d.SampleSeconds
	d.FrameErrors = frameErrors
	if video {
		d.FPS = new(float64(frames) / d.SampleSeconds)
	}
	issue := func(test bool, name string) {
		if test {
			d.Issues = append(d.Issues, name)
		}
	}
	if last != nil {
		d.Packets = &diff.count
		d.Transport, d.WaitingKeyFrame = last.transport, last.waiting
		d.Lost, d.Reordered, d.Late = diff.lost, diff.reordered, diff.late
		d.DecodeErrors, d.QueueDrops = diff.errors, diff.drops
		d.InvalidPackets, d.TimestampRepairs = diff.invalid, diff.repairs
		if total := float64(diff.count) + float64(diff.lost); total > 0 {
			d.PacketLossRate = new(float64(diff.lost) / total)
		}
		if g := b.Source.GB28181; g != nil {
			d.JitterMS, d.GOPDuration, d.AudioVideoOffsetMS = g.JitterMS, g.GOPDuration, g.AudioVideoOffsetMS
		}
		issue(diff.count == 0, "noPackets")
		issue(diff.count != 0 && !b.Online && !last.waiting, "packetsWithoutStream")
		issue(last.waiting, "waitingKeyFrame")
		issue(diff.lost != 0, "packetLoss")
		issue(diff.drops != 0, "queueDrops")
		issue(diff.errors != 0, "decodeErrors")
		issue(diff.invalid != 0, "invalidPackets")
		issue(diff.repairs != 0, "timestampRepaired")
	}
	issue(b.Online && in == 0, "noInboundBytes")
	issue(b.Online && video && frames == 0, "noVideoFrames")
	issue(frameErrors != 0, "frameErrors")
	if !b.Online {
		d.Status = "offline"
	} else if len(d.Issues) > 0 {
		d.Status = "degraded"
	}
	return d
}

func (a *API) onPathDiagnostics(ctx *gin.Context) {
	name, ok := paramName(ctx)
	if !ok || conf.IsValidPathName(name) != nil {
		ctx.Status(http.StatusBadRequest)
		return
	}
	first, err := a.PathManager.APIPathsGet(name)
	if err != nil {
		a.writeConfigWriteError(ctx, err)
		return
	}
	start := time.Now()
	select {
	case <-ctx.Request.Context().Done():
		return
	case <-time.After(time.Second):
	}
	last, err := a.PathManager.APIPathsGet(name)
	if err != nil {
		a.writeConfigWriteError(ctx, err)
		return
	}
	ctx.Header("Cache-Control", "no-store")
	ctx.JSON(http.StatusOK, pathDiagnostics(first, last, time.Since(start)))
}
