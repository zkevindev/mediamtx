package core

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"

	"github.com/bluenviron/mediamtx/internal/defs"
	"github.com/bluenviron/mediamtx/internal/logger"
	"github.com/bluenviron/mediamtx/internal/stream"
	"github.com/bluenviron/mediamtx/internal/unit"
)

type snapshotReader struct {
	logger.Writer
	cancel context.CancelFunc
}

func (s *snapshotReader) Close() { s.cancel() }
func (*snapshotReader) APIReaderDescribe() *defs.APIPathReader {
	return &defs.APIPathReader{Type: defs.APIPathReaderTypeHidden}
}

// Read one random access unit internally. FFmpeg receives no credentials,
// filenames, network URLs or user-provided options.
func (pm *pathManager) snapshotJPEG(parent context.Context, access defs.PathAccessRequest) ([]byte, error) {
	select {
	case pm.snapshotSlots <- struct{}{}:
		defer func() { <-pm.snapshotSlots }()
	default:
		return nil, fmt.Errorf("snapshot capacity reached")
	}
	ctx, cancel := context.WithTimeout(parent, 6*time.Second)
	defer cancel()
	author := &snapshotReader{Writer: pm, cancel: cancel}
	res, err := pm.AddReader(defs.PathAddReaderReq{Author: author, AccessRequest: access})
	if err != nil {
		return nil, err
	}
	defer res.Path.RemoveReader(defs.PathRemoveReaderReq{Author: author})
	sel, err := selectGBSenderTracks(res.Stream.OrigDesc, true, false)
	if err != nil {
		return nil, err
	}
	r := &stream.Reader{Parent: author}
	frames := make(chan []byte, 1)
	codec := "h264"
	send := func(au h264.AnnexB) error {
		frame, e := au.Marshal()
		if e == nil {
			select {
			case frames <- frame:
			default:
			}
		}
		return e
	}
	switch {
	case sel.videoH264 != nil:
		f := sel.videoH264
		sps, pps := f.SPS, f.PPS
		r.OnData(sel.videoMedia, f, func(u *unit.Unit) error {
			if !u.NilPayload() {
				au := u.Payload.(unit.PayloadH264)
				if h264.IsRandomAccess(au) {
					return send(ensureH264Params(au, &sps, &pps))
				}
			}
			return nil
		})
	case sel.videoH265 != nil:
		codec = "hevc"
		f := sel.videoH265
		vps, sps, pps := f.VPS, f.SPS, f.PPS
		r.OnData(sel.videoMedia, f, func(u *unit.Unit) error {
			if !u.NilPayload() {
				au := u.Payload.(unit.PayloadH265)
				if h265.IsRandomAccess(au) {
					return send(ensureH265Params(au, &vps, &sps, &pps))
				}
			}
			return nil
		})
	default:
		return nil, fmt.Errorf("expected H264 or H265")
	}
	res.Stream.AddReader(r)
	defer res.Stream.RemoveReader(r)
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case readErr := <-r.Error():
		return nil, readErr
	case frame := <-frames:
		cmd := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-v", "error",
			"-threads", "1", "-f", codec, "-i", "pipe:0", "-frames:v", "1",
			"-c:v", "mjpeg", "-threads", "1", "-f", "image2pipe", "pipe:1")
		cmd.Stdin = bytes.NewReader(frame)
		data, e := cmd.Output()
		if e != nil || len(data) == 0 {
			return nil, fmt.Errorf("unable to decode snapshot with FFmpeg")
		}
		return data, nil
	}
}
