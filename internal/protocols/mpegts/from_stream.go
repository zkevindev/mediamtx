package mpegts

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/mpeg4audio"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/mpeg4video"
	mcmpegts "github.com/bluenviron/mediacommon/v2/pkg/formats/mpegts"
	tscodecs "github.com/bluenviron/mediacommon/v2/pkg/formats/mpegts/codecs"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mpegts/substructs"
	srt "github.com/datarhei/gosrt"

	"github.com/bluenviron/mediamtx/internal/formatlabel"
	"github.com/bluenviron/mediamtx/internal/logger"
	"github.com/bluenviron/mediamtx/internal/protocols/audiotranscode"
	"github.com/bluenviron/mediamtx/internal/stream"
	"github.com/bluenviron/mediamtx/internal/unit"
)

func multiplyAndDivide(v, m, d int64) int64 {
	secs := v / d
	dec := v % d
	return (secs*m + dec*m/d)
}

// FromStream maps a MediaMTX stream to a MPEG-TS writer.
func FromStream(
	desc *description.Session,
	r *stream.Reader,
	bw *bufio.Writer,
	sconn srt.Conn,
	writeTimeout time.Duration,
) error {
	_, _, err := fromStream(
		desc,
		r,
		bw,
		false,
		func() { sconn.SetWriteDeadline(time.Now().Add(writeTimeout)) },
		func(_, _ bool) error { return bw.Flush() },
	)
	return err
}

// FromStreamShared maps a MediaMTX stream to a shared MPEG-TS writer.
// When the stream has video, audio waits for the first video frame so video
// becomes the PCR leading track and PAT/PMT are emitted at every keyframe.
func FromStreamShared(
	desc *description.Session,
	r *stream.Reader,
	dst io.Writer,
	onUnit func(isVideo, randomAccess bool) error,
) (bool, func() error, error) {
	return fromStream(desc, r, dst, true, nil, onUnit)
}

func fromStream(
	desc *description.Session,
	r *stream.Reader,
	dst io.Writer,
	waitVideo bool,
	beforeWrite func(),
	afterWrite func(isVideo, randomAccess bool) error,
) (bool, func() error, error) {
	var w *mcmpegts.Writer
	var tracks []*mcmpegts.Track
	hasVideo := false
	videoStarted := false

	addTrack := func(
		media *description.Media,
		forma format.Format,
		track *mcmpegts.Track,
		onData stream.OnDataFunc,
	) {
		track.Language = languageToMPEGTS(media.Language)
		tracks = append(tracks, track)
		r.OnData(media, forma, onData)
	}

	for _, media := range desc.Medias {
		for _, forma := range media.Formats {
			clockRate := forma.ClockRate()

			switch forma := forma.(type) {
			case *format.H265: //nolint:dupl
				hasVideo = true
				track := &mcmpegts.Track{Codec: &tscodecs.H265{}}

				var dtsExtractor *h265.DTSExtractor

				addTrack(
					media,
					forma,
					track,
					func(u *unit.Unit) error {
						if u.NilPayload() {
							return nil
						}

						au := u.Payload.(unit.PayloadH265)
						randomAccess := h265.IsRandomAccess(au)
						if dtsExtractor == nil {
							if !randomAccess {
								return nil
							}

							dtsExtractor = &h265.DTSExtractor{}
							dtsExtractor.Initialize()
						}

						dts, err := dtsExtractor.Extract(au, u.PTS)
						if err != nil {
							return err
						}

						if beforeWrite != nil {
							beforeWrite()
						}
						err = (*w).WriteH265(
							track,
							u.PTS, // no conversion is needed since clock rate is 90khz in both MPEG-TS and RTSP
							dts,
							au)
						if err != nil {
							return err
						}
						videoStarted = true
						return afterWrite(true, randomAccess)
					})

			case *format.H264: //nolint:dupl
				hasVideo = true
				track := &mcmpegts.Track{Codec: &tscodecs.H264{}}

				var dtsExtractor *h264.DTSExtractor

				addTrack(
					media,
					forma,
					track,
					func(u *unit.Unit) error {
						if u.NilPayload() {
							return nil
						}

						au := u.Payload.(unit.PayloadH264)
						randomAccess := h264.IsRandomAccess(au)
						if dtsExtractor == nil {
							if !randomAccess {
								return nil
							}

							dtsExtractor = &h264.DTSExtractor{}
							dtsExtractor.Initialize()
						}

						dts, err := dtsExtractor.Extract(au, u.PTS)
						if err != nil {
							return err
						}

						if beforeWrite != nil {
							beforeWrite()
						}
						err = (*w).WriteH264(
							track,
							u.PTS, // no conversion is needed since clock rate is 90khz in both MPEG-TS and RTSP
							dts,
							au)
						if err != nil {
							return err
						}
						videoStarted = true
						return afterWrite(true, randomAccess)
					})

			case *format.MPEG4Video:
				hasVideo = true
				track := &mcmpegts.Track{Codec: &tscodecs.MPEG4Video{}}

				firstReceived := false
				var lastPTS int64

				addTrack(
					media,
					forma,
					track,
					func(u *unit.Unit) error {
						if u.NilPayload() {
							return nil
						}

						if !firstReceived {
							firstReceived = true
						} else if u.PTS < lastPTS {
							return fmt.Errorf("MPEG-4 Video streams with B-frames are not supported (yet)")
						}
						lastPTS = u.PTS

						frame := u.Payload.(unit.PayloadMPEG4Video)
						randomAccess := bytes.Contains(frame, []byte{0, 0, 1, byte(mpeg4video.GroupOfVOPStartCode)})

						if beforeWrite != nil {
							beforeWrite()
						}
						err := (*w).WriteMPEG4Video(
							track,
							u.PTS, // no conversion is needed since clock rate is 90khz in both MPEG-TS and RTSP
							frame)
						if err != nil {
							return err
						}
						videoStarted = true
						return afterWrite(true, randomAccess)
					})

			case *format.MPEG1Video:
				hasVideo = true
				track := &mcmpegts.Track{Codec: &tscodecs.MPEG1Video{}}

				firstReceived := false
				var lastPTS int64

				addTrack(
					media,
					forma,
					track,
					func(u *unit.Unit) error {
						if u.NilPayload() {
							return nil
						}

						if !firstReceived {
							firstReceived = true
						} else if u.PTS < lastPTS {
							return fmt.Errorf("MPEG-1/2 Video streams with B-frames are not supported (yet)")
						}
						lastPTS = u.PTS

						frame := u.Payload.(unit.PayloadMPEG1Video)
						randomAccess := bytes.Contains(frame, []byte{0, 0, 1, 0xB8})

						if beforeWrite != nil {
							beforeWrite()
						}
						err := (*w).WriteMPEG1Video(
							track,
							u.PTS, // no conversion is needed since clock rate is 90khz in both MPEG-TS and RTSP
							frame)
						if err != nil {
							return err
						}
						videoStarted = true
						return afterWrite(true, randomAccess)
					})

			case *format.Opus:
				track := &mcmpegts.Track{Codec: &tscodecs.Opus{
					Desc: &substructs.OpusAudioDescriptor{
						ChannelConfigCode: uint8(forma.ChannelCount),
					},
				}}

				addTrack(
					media,
					forma,
					track,
					func(u *unit.Unit) error {
						if u.NilPayload() || (waitVideo && hasVideo && !videoStarted) {
							return nil
						}

						if beforeWrite != nil {
							beforeWrite()
						}
						err := (*w).WriteOpus(
							track,
							multiplyAndDivide(u.PTS, 90000, int64(clockRate)),
							u.Payload.(unit.PayloadOpus))
						if err != nil {
							return err
						}
						return afterWrite(false, false)
					})

			case *format.KLV:
				track := &mcmpegts.Track{
					Codec: &tscodecs.KLV{
						Synchronous: true,
					},
				}

				addTrack(
					media,
					forma,
					track,
					func(u *unit.Unit) error {
						if u.NilPayload() || (waitVideo && hasVideo && !videoStarted) {
							return nil
						}

						if beforeWrite != nil {
							beforeWrite()
						}
						err := (*w).WriteKLV(track, multiplyAndDivide(u.PTS, 90000, 90000), u.Payload.(unit.PayloadKLV))
						if err != nil {
							return err
						}
						return afterWrite(false, false)
					})

			case *format.MPEG4Audio, *format.G711:
				aac := audiotranscode.SetupAAC(r, forma)
				if aac == nil {
					continue
				}
				track := &mcmpegts.Track{Codec: &tscodecs.MPEG4Audio{
					Config: *aac.Config,
				}}

				addTrack(
					media,
					forma,
					track,
					func(u *unit.Unit) error {
						if u.NilPayload() || (waitVideo && hasVideo && !videoStarted) {
							return nil
						}

						if beforeWrite != nil {
							beforeWrite()
						}
						err := (*w).WriteMPEG4Audio(
							track,
							multiplyAndDivide(u.PTS, 90000, int64(clockRate)),
							u.Payload.(unit.PayloadMPEG4Audio))
						if err != nil {
							return err
						}
						return afterWrite(false, false)
					})

			case *format.MPEG4AudioLATM:
				track := &mcmpegts.Track{Codec: &tscodecs.MPEG4AudioLATM{}}

				if !forma.CPresent {
					addTrack(
						media,
						forma,
						track,
						func(u *unit.Unit) error {
							if u.NilPayload() || (waitVideo && hasVideo && !videoStarted) {
								return nil
							}

							var elIn mpeg4audio.AudioMuxElement
							elIn.MuxConfigPresent = false
							elIn.StreamMuxConfig = forma.StreamMuxConfig
							err := elIn.Unmarshal(u.Payload.(unit.PayloadMPEG4AudioLATM))
							if err != nil {
								return err
							}

							var elOut mpeg4audio.AudioMuxElement
							elOut.MuxConfigPresent = true
							elOut.StreamMuxConfig = forma.StreamMuxConfig
							elOut.UseSameStreamMux = false
							elOut.Payloads = elIn.Payloads
							buf, err := elOut.Marshal()
							if err != nil {
								return err
							}

							if beforeWrite != nil {
								beforeWrite()
							}
							err = (*w).WriteMPEG4AudioLATM(
								track,
								multiplyAndDivide(u.PTS, 90000, int64(clockRate)),
								[][]byte{buf})
							if err != nil {
								return err
							}
							return afterWrite(false, false)
						})
				} else {
					addTrack(
						media,
						forma,
						track,
						func(u *unit.Unit) error {
							if u.NilPayload() || (waitVideo && hasVideo && !videoStarted) {
								return nil
							}

							if beforeWrite != nil {
								beforeWrite()
							}
							err := (*w).WriteMPEG4AudioLATM(
								track,
								multiplyAndDivide(u.PTS, 90000, int64(clockRate)),
								[][]byte{u.Payload.(unit.PayloadMPEG4AudioLATM)})
							if err != nil {
								return err
							}
							return afterWrite(false, false)
						})
				}

			case *format.MPEG1Audio:
				track := &mcmpegts.Track{Codec: &tscodecs.MPEG1Audio{}}

				addTrack(
					media,
					forma,
					track,
					func(u *unit.Unit) error {
						if u.NilPayload() || (waitVideo && hasVideo && !videoStarted) {
							return nil
						}

						if beforeWrite != nil {
							beforeWrite()
						}
						err := (*w).WriteMPEG1Audio(
							track,
							u.PTS, // no conversion is needed since clock rate is 90khz in both MPEG-TS and RTSP
							u.Payload.(unit.PayloadMPEG1Audio))
						if err != nil {
							return err
						}
						return afterWrite(false, false)
					})

			case *format.AC3:
				track := &mcmpegts.Track{Codec: &tscodecs.AC3{}}

				addTrack(
					media,
					forma,
					track,
					func(u *unit.Unit) error {
						if u.NilPayload() || (waitVideo && hasVideo && !videoStarted) {
							return nil
						}

						if beforeWrite != nil {
							beforeWrite()
						}
						err := (*w).WriteAC32(
							track,
							multiplyAndDivide(u.PTS, 90000, int64(clockRate)),
							u.Payload.(unit.PayloadAC3))
						if err != nil {
							return err
						}

						return afterWrite(false, false)
					})
			}
		}
	}

	if len(tracks) == 0 {
		return false, nil, errNoSupportedCodecs
	}

	setuppedFormats := r.Formats()

	n := 1
	for _, medi := range desc.Medias {
		for _, forma := range medi.Formats {
			if !slices.Contains(setuppedFormats, forma) {
				r.Parent.Log(logger.Warn, "skipping track %d (%s)", n, formatlabel.FormatToLabel(forma))
			}
			n++
		}
	}

	w = &mcmpegts.Writer{W: dst, Tracks: tracks}
	if err := w.Initialize(); err != nil {
		return false, nil, err
	}
	return hasVideo, func() error {
		_, err := w.WriteTables()
		return err
	}, nil
}
