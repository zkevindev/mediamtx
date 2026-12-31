package rtmp

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"strconv"
	"time"

	"github.com/bluenviron/gortmplib"
	"github.com/bluenviron/gortmplib/pkg/codecs"
	"github.com/bluenviron/gortmplib/pkg/message"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"

	"github.com/bluenviron/mediamtx/internal/stream"
	"github.com/bluenviron/mediamtx/internal/unit"
)

var errNoSupportedCodecsTo = errors.New(
	"the stream doesn't contain any supported codec, which are currently " +
		"AV1, VP9, H265, H264, Opus, FLAC, MPEG-4 Audio (AAC), MPEG-1/2 Audio (MP3), AC-3, G711, LPCM")

func multiplyAndDivide(v, m, d int64) int64 {
	secs := v / d
	dec := v % d
	return (secs*m + dec*m/d)
}

func durationToTimestamp(d time.Duration, clockRate int) int64 {
	return multiplyAndDivide(int64(d), int64(clockRate), int64(time.Second))
}

func fourCCToString(c message.FourCC) string {
	var buf [4]byte
	binary.BigEndian.PutUint32(buf[:], uint32(c))
	return string(buf[:])
}

// The upstream reader only exposes NALUs. A local reader can additionally
// preserve an immutable length-prefixed view for live distribution.
type avccReader interface {
	OnDataH264WithAVCC(*gortmplib.Track, func(time.Duration, time.Duration, [][]byte, []byte))
	OnDataH265WithAVCC(*gortmplib.Track, func(time.Duration, time.Duration, [][]byte, []byte))
}

func onVideoData(r *gortmplib.Reader, track *gortmplib.Track, cb func(time.Duration, time.Duration, [][]byte, []byte)) {
	_, hevc := track.Codec.(*codecs.H265)
	if fast, ok := any(r).(avccReader); ok {
		if hevc {
			fast.OnDataH265WithAVCC(track, cb)
		} else {
			fast.OnDataH264WithAVCC(track, cb)
		}
		return
	}
	legacy := func(pts, dts time.Duration, au [][]byte) { cb(pts, dts, au, nil) }
	if hevc {
		r.OnDataH265(track, legacy)
	} else {
		r.OnDataH264(track, legacy)
	}
}

// ToStream maps a RTMP stream to a MediaMTX stream.
func ToStream(
	r *gortmplib.Reader,
	subStream **stream.SubStream,
) ([]*description.Media, error) {
	var medias []*description.Media

	for _, track := range r.Tracks() {
		switch codec := track.Codec.(type) {
		case *codecs.AV1:
			forma := &format.AV1{
				PayloadTyp: 96,
			}
			medi := &description.Media{
				Type:    description.MediaTypeVideo,
				Formats: []format.Format{forma},
			}
			medias = append(medias, medi)

			r.OnDataAV1(track, func(pts time.Duration, tu [][]byte) {
				(*subStream).WriteUnit(medi, forma, &unit.Unit{
					PTS:     durationToTimestamp(pts, forma.ClockRate()),
					Payload: unit.PayloadAV1(tu),
				})
			})

		case *codecs.VP9:
			forma := &format.VP9{
				PayloadTyp: 96,
			}
			medi := &description.Media{
				Type:    description.MediaTypeVideo,
				Formats: []format.Format{forma},
			}
			medias = append(medias, medi)

			r.OnDataVP9(track, func(pts time.Duration, frame []byte) {
				(*subStream).WriteUnit(medi, forma, &unit.Unit{
					PTS:     durationToTimestamp(pts, forma.ClockRate()),
					Payload: unit.PayloadVP9(frame),
				})
			})

		case *codecs.H265:
			forma := &format.H265{
				PayloadTyp: 96,
				VPS:        codec.VPS,
				SPS:        codec.SPS,
				PPS:        codec.PPS,
			}
			medi := &description.Media{
				Type:    description.MediaTypeVideo,
				Formats: []format.Format{forma},
			}
			medias = append(medias, medi)

			onVideoData(r, track, func(pts time.Duration, _ time.Duration, au [][]byte, avcc []byte) {
				u := &unit.Unit{
					PTS:     durationToTimestamp(pts, forma.ClockRate()),
					Payload: unit.PayloadH265(au),
				}
				u.SetSourceAVCC(avcc)
				(*subStream).WriteUnit(medi, forma, u)
			})

		case *codecs.H264:
			forma := &format.H264{
				PayloadTyp:        96,
				SPS:               codec.SPS,
				PPS:               codec.PPS,
				PacketizationMode: 1,
			}
			medi := &description.Media{
				Type:    description.MediaTypeVideo,
				Formats: []format.Format{forma},
			}
			medias = append(medias, medi)

			onVideoData(r, track, func(pts time.Duration, _ time.Duration, au [][]byte, avcc []byte) {
				u := &unit.Unit{
					PTS:     durationToTimestamp(pts, forma.ClockRate()),
					Payload: unit.PayloadH264(au),
				}
				u.SetSourceAVCC(avcc)
				(*subStream).WriteUnit(medi, forma, u)
			})

		case *codecs.Opus:
			channelCount := 2
			if codec.IDHeader != nil {
				channelCount = int(codec.IDHeader.ChannelCount)
			}
			forma := &format.Opus{
				PayloadTyp:   96,
				ChannelCount: channelCount,
			}
			medi := &description.Media{
				Type:    description.MediaTypeAudio,
				Formats: []format.Format{forma},
			}
			medias = append(medias, medi)

			r.OnDataOpus(track, func(pts time.Duration, packet []byte) {
				(*subStream).WriteUnit(medi, forma, &unit.Unit{
					PTS:     durationToTimestamp(pts, forma.ClockRate()),
					Payload: unit.PayloadOpus{packet},
				})
			})

		case *codecs.FLAC:
			enc, err := codec.StreamInfo.Marshal()
			if err != nil {
				return nil, err
			}

			sampleRate := int(codec.StreamInfo.SampleRate)
			forma := &format.Generic{
				PayloadTyp: 96,
				RTPMa:      "flac/" + strconv.Itoa(sampleRate),
				ClockRat:   sampleRate,
				FMT: map[string]string{
					"streaminfo": hex.EncodeToString(enc),
				},
			}
			medi := &description.Media{
				Type:    description.MediaTypeApplication,
				Formats: []format.Format{forma},
			}
			medias = append(medias, medi)

			r.OnDataFLAC(track, func(pts time.Duration, frame []byte) {
				(*subStream).WriteUnit(medi, forma, &unit.Unit{
					PTS:     durationToTimestamp(pts, sampleRate),
					Payload: unit.PayloadFLAC(frame),
				})
			})

		case *codecs.MPEG4Audio:
			forma := &format.MPEG4Audio{
				PayloadTyp:       96,
				Config:           codec.Config,
				SizeLength:       13,
				IndexLength:      3,
				IndexDeltaLength: 3,
			}
			medi := &description.Media{
				Type:    description.MediaTypeAudio,
				Formats: []format.Format{forma},
			}
			medias = append(medias, medi)

			r.OnDataMPEG4Audio(track, func(pts time.Duration, au []byte) {
				(*subStream).WriteUnit(medi, forma, &unit.Unit{
					PTS:     durationToTimestamp(pts, forma.ClockRate()),
					Payload: unit.PayloadMPEG4Audio{au},
				})
			})

		case *codecs.MPEG1Audio:
			forma := &format.MPEG1Audio{}
			medi := &description.Media{
				Type:    description.MediaTypeAudio,
				Formats: []format.Format{forma},
			}
			medias = append(medias, medi)

			r.OnDataMPEG1Audio(track, func(pts time.Duration, frame []byte) {
				(*subStream).WriteUnit(medi, forma, &unit.Unit{
					PTS:     durationToTimestamp(pts, forma.ClockRate()),
					Payload: unit.PayloadMPEG1Audio{frame},
				})
			})

		case *codecs.AC3:
			forma := &format.AC3{
				PayloadTyp:   96,
				SampleRate:   codec.SampleRate,
				ChannelCount: codec.ChannelCount,
			}
			medi := &description.Media{
				Type:    description.MediaTypeAudio,
				Formats: []format.Format{forma},
			}
			medias = append(medias, medi)

			r.OnDataAC3(track, func(pts time.Duration, frame []byte) {
				(*subStream).WriteUnit(medi, forma, &unit.Unit{
					PTS:     durationToTimestamp(pts, forma.ClockRate()),
					Payload: unit.PayloadAC3{frame},
				})
			})

		case *codecs.G711:
			forma := &format.G711{
				PayloadTyp: func() uint8 {
					switch {
					case codec.ChannelCount == 1 && codec.MULaw:
						return 0
					case codec.ChannelCount == 1 && !codec.MULaw:
						return 8
					default:
						return 96
					}
				}(),
				MULaw:        codec.MULaw,
				SampleRate:   8000,
				ChannelCount: codec.ChannelCount,
			}
			medi := &description.Media{
				Type:    description.MediaTypeAudio,
				Formats: []format.Format{forma},
			}
			medias = append(medias, medi)

			r.OnDataG711(track, func(pts time.Duration, samples []byte) {
				(*subStream).WriteUnit(medi, forma, &unit.Unit{
					PTS:     durationToTimestamp(pts, forma.ClockRate()),
					Payload: unit.PayloadG711(samples),
				})
			})

		case *codecs.LPCM:
			forma := &format.LPCM{
				PayloadTyp:   96,
				BitDepth:     codec.BitDepth,
				SampleRate:   codec.SampleRate,
				ChannelCount: codec.ChannelCount,
			}
			medi := &description.Media{
				Type:    description.MediaTypeAudio,
				Formats: []format.Format{forma},
			}
			medias = append(medias, medi)

			r.OnDataLPCM(track, func(pts time.Duration, samples []byte) {
				(*subStream).WriteUnit(medi, forma, &unit.Unit{
					PTS:     durationToTimestamp(pts, forma.ClockRate()),
					Payload: unit.PayloadLPCM(samples),
				})
			})
		}
	}

	if len(medias) == 0 {
		return nil, errNoSupportedCodecsTo
	}

	return medias, nil
}
