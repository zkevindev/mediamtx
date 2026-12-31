// Package stream contains the Stream object.
package stream

import (
	"os"
	"reflect"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/mpeg4audio"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mp4/codecs"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/pmp4"
	"github.com/pion/rtp"

	"github.com/bluenviron/mediamtx/internal/conf"
	"github.com/bluenviron/mediamtx/internal/errordumper"
	"github.com/bluenviron/mediamtx/internal/logger"
)

const (
	rtpHeaderSize   = 12
	srtpAuthTagSize = 10
)

func rtspRTPMaxUnencryptedPacketSize(udpMaxPayloadSize int, rtspEncryption conf.Encryption) int {
	if rtspEncryption == conf.EncryptionOptional || rtspEncryption == conf.EncryptionStrict {
		return udpMaxPayloadSize - srtpAuthTagSize
	}
	return udpMaxPayloadSize
}

func rtspRTPMaxPayloadSize(udpMaxPayloadSize int, rtspEncryption conf.Encryption) int {
	return rtspRTPMaxUnencryptedPacketSize(udpMaxPayloadSize, rtspEncryption) - rtpHeaderSize
}

func mediasFromAlwaysAvailableFile(alwaysAvailableFile string) ([]*description.Media, error) {
	f, err := os.Open(alwaysAvailableFile)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var presentation pmp4.Presentation
	err = presentation.Unmarshal(f)
	if err != nil {
		return nil, err
	}

	var medias []*description.Media

	for _, track := range presentation.Tracks {
		switch codec := track.Codec.(type) {
		case *codecs.AV1:
			medias = append(medias, &description.Media{
				Type: description.MediaTypeVideo,
				Formats: []format.Format{&format.AV1{
					PayloadTyp: 96,
				}},
			})

		case *codecs.VP9:
			medias = append(medias, &description.Media{
				Type: description.MediaTypeVideo,
				Formats: []format.Format{&format.VP9{
					PayloadTyp: 96,
				}},
			})

		case *codecs.H265:
			medias = append(medias, &description.Media{
				Type: description.MediaTypeVideo,
				Formats: []format.Format{&format.H265{
					PayloadTyp: 96,
					VPS:        codec.VPS,
					SPS:        codec.SPS,
					PPS:        codec.PPS,
				}},
			})

		case *codecs.H264:
			medias = append(medias, &description.Media{
				Type: description.MediaTypeVideo,
				Formats: []format.Format{&format.H264{
					PayloadTyp:        96,
					PacketizationMode: 1,
					SPS:               codec.SPS,
					PPS:               codec.PPS,
				}},
			})

		case *codecs.Opus:
			medias = append(medias, &description.Media{
				Type: description.MediaTypeAudio,
				Formats: []format.Format{&format.Opus{
					PayloadTyp:   96,
					ChannelCount: codec.ChannelCount,
				}},
			})

		case *codecs.MPEG4Audio:
			medias = append(medias, &description.Media{
				Type: description.MediaTypeAudio,
				Formats: []format.Format{&format.MPEG4Audio{
					PayloadTyp:       96,
					SizeLength:       13,
					IndexLength:      3,
					IndexDeltaLength: 3,
					Config: &mpeg4audio.AudioSpecificConfig{
						Type:          codec.Config.Type,
						SampleRate:    codec.Config.SampleRate,
						ChannelConfig: codec.Config.ChannelConfig,
						ChannelCount:  codec.Config.ChannelCount, //nolint:staticcheck
					},
				}},
			})

		case *codecs.LPCM:
			medias = append(medias, &description.Media{
				Type: description.MediaTypeAudio,
				Formats: []format.Format{&format.LPCM{
					PayloadTyp:   96,
					BitDepth:     codec.BitDepth,
					SampleRate:   codec.SampleRate,
					ChannelCount: codec.ChannelCount,
				}},
			})
		}
	}

	return medias, nil
}

func mediasFromAlwaysAvailableTracks(alwaysAvailableTracks []conf.AlwaysAvailableTrack) []*description.Media {
	var medias []*description.Media

	for _, track := range alwaysAvailableTracks {
		switch track.Codec {
		case conf.CodecAV1:
			medias = append(medias, &description.Media{
				Type: description.MediaTypeVideo,
				Formats: []format.Format{&format.AV1{
					PayloadTyp: 96,
				}},
			})

		case conf.CodecVP9:
			medias = append(medias, &description.Media{
				Type: description.MediaTypeVideo,
				Formats: []format.Format{&format.VP9{
					PayloadTyp: 96,
				}},
			})

		case conf.CodecH265:
			medias = append(medias, &description.Media{
				Type: description.MediaTypeVideo,
				Formats: []format.Format{&format.H265{
					PayloadTyp: 96,
					VPS:        offlineH265VPS,
					SPS:        offlineH265SPS,
					PPS:        offlineH265PPS,
				}},
			})

		case conf.CodecH264:
			medias = append(medias, &description.Media{
				Type: description.MediaTypeVideo,
				Formats: []format.Format{&format.H264{
					PayloadTyp:        96,
					PacketizationMode: 1,
					SPS:               offlineH264SPS,
					PPS:               offlineH264PPS,
				}},
			})

		case conf.CodecOpus:
			medias = append(medias, &description.Media{
				Type: description.MediaTypeAudio,
				Formats: []format.Format{&format.Opus{
					PayloadTyp:   96,
					ChannelCount: 2,
				}},
			})

		case conf.CodecMPEG4Audio:
			channelConfig := uint8(track.ChannelCount)

			// channel configuration 7 stands for 8 channels
			if track.ChannelCount == 8 {
				channelConfig = 7
			}

			medias = append(medias, &description.Media{
				Type: description.MediaTypeAudio,
				Formats: []format.Format{&format.MPEG4Audio{
					PayloadTyp:       96,
					SizeLength:       13,
					IndexLength:      3,
					IndexDeltaLength: 3,
					Config: &mpeg4audio.AudioSpecificConfig{
						Type:          mpeg4audio.ObjectTypeAACLC,
						SampleRate:    track.SampleRate,
						ChannelConfig: channelConfig,
						ChannelCount:  track.ChannelCount, //nolint:staticcheck
					},
				}},
			})

		case conf.CodecG711:
			medias = append(medias, &description.Media{
				Type: description.MediaTypeAudio,
				Formats: []format.Format{&format.G711{
					PayloadTyp: func() uint8 {
						switch {
						case track.ChannelCount == 1 && track.MULaw:
							return 0
						case track.ChannelCount == 1 && !track.MULaw:
							return 8
						default:
							return 96
						}
					}(),
					MULaw:        track.MULaw,
					SampleRate:   track.SampleRate,
					ChannelCount: track.ChannelCount,
				}},
			})

		case conf.CodecLPCM:
			medias = append(medias, &description.Media{
				Type: description.MediaTypeAudio,
				Formats: []format.Format{&format.LPCM{
					PayloadTyp:   96,
					BitDepth:     16,
					SampleRate:   track.SampleRate,
					ChannelCount: track.ChannelCount,
				}},
			})
		}
	}

	return medias
}

func buildOfflineDesc(
	alwaysAvailableTracks []conf.AlwaysAvailableTrack,
	alwaysAvailableFile string,
) (*description.Session, error) {
	out := &description.Session{}

	if alwaysAvailableFile != "" {
		var err error
		out.Medias, err = mediasFromAlwaysAvailableFile(alwaysAvailableFile)
		if err != nil {
			return nil, err
		}
	} else {
		out.Medias = mediasFromAlwaysAvailableTracks(alwaysAvailableTracks)
	}

	return out, nil
}

func cloneFormatShallow(forma format.Format) format.Format {
	v := reflect.New(reflect.TypeOf(forma).Elem())
	v.Elem().Set(reflect.ValueOf(forma).Elem())
	return v.Interface().(format.Format)
}

func cloneDesc(desc *description.Session) *description.Session {
	out := &description.Session{
		Title:  desc.Title,
		Medias: make([]*description.Media, len(desc.Medias)),
	}

	for i, media := range desc.Medias {
		formats := make([]format.Format, len(media.Formats))

		for j, forma := range media.Formats {
			formats[j] = cloneFormatShallow(forma)
		}

		out.Medias[i] = &description.Media{
			Type:     media.Type,
			ID:       media.ID,
			Language: media.Language,
			Formats:  formats,
		}
	}

	return out
}

// Stream is a media stream.
// It stores tracks, readers and allows to write data to readers, remuxing it when needed.
type Stream struct {
	CameraSource          bool
	OrigDesc              *description.Session
	AlwaysAvailable       bool
	AlwaysAvailableTracks []conf.AlwaysAvailableTrack
	AlwaysAvailableFile   string
	WriteQueueSize        int
	UDPMaxPayloadSize     int
	RTSPEncryption        conf.Encryption
	ReplaceNTP            bool
	Parent                logger.Writer

	outDescMutex sync.RWMutex
	outDesc      *description.Session
	playbackDesc *description.Session

	offlineDesc          *description.Session
	mutex                sync.RWMutex
	subStream            *SubStream
	offlineSubStream     *offlineSubStream
	inboundBytes         atomic.Uint64
	outboundBytes        atomic.Uint64
	medias               map[*description.Media]*streamMedia
	gopCache             *gopCache
	rtspStream           *gortsplib.ServerStream
	rtspsStream          *gortsplib.ServerStream
	rtspPlaybackStream   *gortsplib.ServerStream
	rtspsPlaybackStream  *gortsplib.ServerStream
	readers              map[*Reader]struct{}
	inboundFramesInError *errordumper.Dumper

	rtspRTPMaxUnencryptedPacketSize int
	rtspRTPMaxPayloadSize           int
	hasReaders                      chan struct{}
}

// Initialize initializes a Stream.
func (s *Stream) Initialize() error {
	if s.AlwaysAvailable {
		if s.OrigDesc != nil {
			panic("should not happen")
		}
		if !s.ReplaceNTP {
			panic("should not happen")
		}

		var err error
		s.offlineDesc, err = buildOfflineDesc(s.AlwaysAvailableTracks, s.AlwaysAvailableFile)
		if err != nil {
			return err
		}

		s.OrigDesc = s.offlineDesc
	}

	s.rtspRTPMaxUnencryptedPacketSize = rtspRTPMaxUnencryptedPacketSize(s.UDPMaxPayloadSize, s.RTSPEncryption)
	s.rtspRTPMaxPayloadSize = rtspRTPMaxPayloadSize(s.UDPMaxPayloadSize, s.RTSPEncryption)

	s.medias = make(map[*description.Media]*streamMedia)
	s.readers = make(map[*Reader]struct{})
	s.hasReaders = make(chan struct{})

	s.inboundFramesInError = &errordumper.Dumper{
		OnReport: func(val uint64, last error) {
			if val == 1 {
				s.Parent.Log(logger.Warn, "processing error: %v", last)
			} else {
				s.Parent.Log(logger.Warn, "%d processing errors, last was: %v", val, last)
			}
		},
	}

	s.outDesc = &description.Session{
		Title:  s.OrigDesc.Title,
		Medias: make([]*description.Media, len(s.OrigDesc.Medias)),
	}

	for i, origMedia := range s.OrigDesc.Medias {
		sm := &streamMedia{
			origMedia:                       origMedia,
			alwaysAvailable:                 s.AlwaysAvailable,
			rtspRTPMaxUnencryptedPacketSize: s.rtspRTPMaxUnencryptedPacketSize,
			rtspRTPMaxPayloadSize:           s.rtspRTPMaxPayloadSize,
			replaceNTP:                      s.ReplaceNTP,
			inboundBytes:                    &s.inboundBytes,
			outboundBytes:                   &s.outboundBytes,
			writeRTSP:                       s.writeRTSP,
			updateOutDesc:                   s.updateOutDesc,
			inboundFramesInError:            s.inboundFramesInError,
			parent:                          s.Parent,
		}
		err := sm.initialize()
		if err != nil {
			return err
		}

		s.medias[origMedia] = sm
		s.outDesc.Medias[i] = sm.outMedia
	}

	if s.AlwaysAvailable {
		err := s.StartOfflineSubStream()
		if err != nil {
			return err
		}
	}

	s.inboundFramesInError.Start()
	return nil
}

// Close closes all resources of the stream.
func (s *Stream) Close() {
	if s.offlineSubStream != nil {
		s.offlineSubStream.close(false)
	}

	if s.CameraSource {
		s.closeSharedAudio()
	}
	s.inboundFramesInError.Stop()

	if s.rtspStream != nil {
		s.rtspStream.Close()
	}
	if s.rtspsStream != nil {
		s.rtspsStream.Close()
	}
	if s.rtspPlaybackStream != nil {
		s.rtspPlaybackStream.Close()
	}
	if s.rtspsPlaybackStream != nil {
		s.rtspsPlaybackStream.Close()
	}

	s.mutex.Lock()
	if s.gopCache != nil {
		s.gopCache.reset()
	}
	s.mutex.Unlock()
}

// StartOfflineSubStream starts the offline substream.
func (s *Stream) StartOfflineSubStream() error {
	if !s.AlwaysAvailable {
		panic("should not happen")
	}

	oss := &offlineSubStream{
		stream: s,
	}
	err := oss.initialize()
	if err != nil {
		return err
	}

	if s.offlineSubStream != nil {
		s.Parent.Log(logger.Info, "stream is offline")
	}

	s.offlineSubStream = oss

	return nil
}

// InboundVideoFrames counts video access units across all video tracks.
func (s *Stream) InboundVideoFrames() uint64 {
	var count uint64
	for _, media := range s.medias {
		for _, f := range media.formats {
			count += f.videoFrames.Load()
		}
	}
	return count
}

// InboundBytes returns received bytes.
func (s *Stream) InboundBytes() uint64 {
	return s.inboundBytes.Load()
}

// OutboundBytes returns sent bytes.
func (s *Stream) OutboundBytes() uint64 {
	outboundBytes := s.outboundBytes.Load()

	s.mutex.RLock()
	defer s.mutex.RUnlock()

	if s.rtspStream != nil {
		stats := s.rtspStream.Stats()
		outboundBytes += stats.OutboundBytes
	}
	if s.rtspsStream != nil {
		stats := s.rtspsStream.Stats()
		outboundBytes += stats.OutboundBytes
	}

	return outboundBytes
}

// InboundFramesInError returns the number of frames received with processing errors.
func (s *Stream) InboundFramesInError() uint64 {
	return s.inboundFramesInError.Get()
}

// RTSPStream returns the RTSP stream.
func (s *Stream) RTSPStream(server *gortsplib.Server) (*gortsplib.ServerStream, error) {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	if s.rtspStream == nil {
		strm := &gortsplib.ServerStream{
			Server: server,
			Desc:   s.outDesc,
		}
		err := strm.Initialize()
		if err != nil {
			return nil, err
		}

		s.rtspStream = strm
	}

	return s.rtspStream, nil
}

// RTSPSStream returns the RTSPS stream.
func (s *Stream) RTSPSStream(server *gortsplib.Server) (*gortsplib.ServerStream, error) {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	if s.rtspsStream == nil {
		strm := &gortsplib.ServerStream{
			Server: server,
			Desc:   s.outDesc,
		}
		err := strm.Initialize()
		if err != nil {
			return nil, err
		}

		s.rtspsStream = strm
	}

	return s.rtspsStream, nil
}

// RTSPPlaybackStream returns a shared descriptor-only RTSP ServerStream for
// private playback sessions (such as GOP-cache fastSend) that deliver packets
// directly on their own ServerSession instead of via the shared ServerStream.
func (s *Stream) RTSPPlaybackStream(server *gortsplib.Server) (*gortsplib.ServerStream, error) {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	if s.rtspPlaybackStream == nil {
		strm := &gortsplib.ServerStream{
			Server: server,
			Desc:   s.outDesc,
		}
		err := strm.Initialize()
		if err != nil {
			return nil, err
		}

		s.rtspPlaybackStream = strm
	}

	return s.rtspPlaybackStream, nil
}

// RTSPSPlaybackStream returns a shared descriptor-only RTSPS ServerStream for
// private playback sessions.
func (s *Stream) RTSPSPlaybackStream(server *gortsplib.Server) (*gortsplib.ServerStream, error) {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	if s.rtspsPlaybackStream == nil {
		strm := &gortsplib.ServerStream{
			Server: server,
			Desc:   s.outDesc,
		}
		err := strm.Initialize()
		if err != nil {
			return nil, err
		}

		s.rtspsPlaybackStream = strm
	}

	return s.rtspsPlaybackStream, nil
}

// HasGOPCache reports whether the stream currently has GOP cache enabled.
func (s *Stream) HasGOPCache() bool {
	s.mutex.RLock()
	defer s.mutex.RUnlock()
	return s.gopCache != nil
}

// TrackMuxerViewer accounts for one viewer of a shared muxer on the
// formats selected by its reader. Call the returned function on disconnect.
// The reader itself handles media delivery and must skip outbound accounting.
func (s *Stream) TrackMuxerViewer(r *Reader) func() {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	var selected []*streamFormat
	for media, formats := range r.onDatas {
		if sm := s.medias[media]; sm != nil {
			for forma := range formats {
				if sf := sm.formats[forma]; sf != nil {
					sf.muxerViewers++
					selected = append(selected, sf)
				}
			}
		}
	}

	return func() {
		s.mutex.Lock()
		defer s.mutex.Unlock()
		for _, sf := range selected {
			sf.muxerViewers--
		}
		selected = nil
	}
}

// AddReader adds a reader.
// Most RTSP sessions use the shared ServerStream instead.
func (s *Stream) AddReader(r *Reader) {
	s.addReader(r, false, "")
}

// AddLiveReader subscribes a playback client, including cached history when enabled.
func (s *Stream) AddLiveReader(r *Reader, rawQuery string) {
	s.addReader(r, true, rawQuery)
}

func (s *Stream) addReader(r *Reader, live bool, rawQuery string) {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	r.queueSize = s.WriteQueueSize
	s.readers[r] = struct{}{}

	var callbacks map[*streamFormat]OnDataFunc
	var timeline playbackTimeline
	c := s.gopCache
	cached := live && c != nil && r.onDatas[c.videoMedia][c.video.origFormat] != nil
	frames := (r.AVCCVideo || r.FrameVideo) && !r.SharedVideoRTP && r.BindPlayback == nil
	r.cbFmt0, r.cbFn0, r.cbFmt1, r.cbFn1, r.extraCallbacks = nil, nil, nil, nil, nil
	shared := frames || (cached && r.SharedVideoRTP && !r.AVCCVideo)
	if cached {
		callbacks = make(map[*streamFormat]OnDataFunc)
	}
	for origMedia, origFormats := range r.onDatas {
		sm := s.medias[origMedia]

		for origFormat, onData := range origFormats {
			sf := sm.formats[origFormat]
			if cached {
				onData = timeline.wrap(r, sf, onData)
			}
			if callbacks != nil {
				callbacks[sf] = onData
			}
			if shared {
				r.addLiveCallback(sf, onData)
			}
			sf.addReader(r, onData)
		}
	}

	var replay func() error
	r.replayGroups = nil
	if cached {
		d := fastSendDuration(rawQuery, s.gopCache.fastSend)
		if groups := s.gopCache.snapshot(d); len(groups) != 0 {
			r.replayGroups = groups
			replay = func() error { return r.replay(c, groups, callbacks) }
			if batch := r.BatchReplay; batch != nil && len(groups) > 1 {
				history := replay
				replay = func() error { return batch(history) }
			}
		}
	}
	r.start(replay)
	r.trackVideoReaders(1)

	select {
	case <-s.hasReaders:
	default:
		close(s.hasReaders)
	}
}

// RemoveReader removes a reader.
// Most RTSP sessions use the shared ServerStream instead.
func (s *Stream) RemoveReader(r *Reader) {
	s.mutex.Lock()

	r.stopBatching()
	r.trackVideoReaders(-1)
	for medi, formats := range r.onDatas {
		sm := s.medias[medi]

		for forma := range formats {
			sf := sm.formats[forma]
			sf.removeReader(r)
		}
	}

	delete(s.readers, r)

	s.mutex.Unlock()

	r.stop()
}

// WaitForReaders waits for the stream to have at least one reader.
func (s *Stream) WaitForReaders() {
	<-s.hasReaders
}

// OutDescCopy returns a copy of the output description.
func (s *Stream) OutDescCopy() *description.Session {
	s.outDescMutex.RLock()
	defer s.outDescMutex.RUnlock()

	return cloneDesc(s.outDesc)
}

// RTSPPlaybackDesc returns an immutable description snapshot for private
// PLAY sessions. Readers that change formats must instead use OutDescCopy.
func (s *Stream) RTSPPlaybackDesc() *description.Session {
	s.outDescMutex.Lock()
	defer s.outDescMutex.Unlock()
	if s.playbackDesc == nil {
		s.playbackDesc = cloneDesc(s.outDesc)
	}
	return s.playbackDesc
}

func (s *Stream) updateOutDesc(update func()) {
	s.outDescMutex.Lock()
	defer s.outDescMutex.Unlock()

	// A parameter-only unit can change the decoder configuration before
	// the next random access unit arrives.
	if s.gopCache != nil {
		s.gopCache.reset()
	}
	update()
	s.playbackDesc = nil

	if s.rtspStream != nil {
		s.rtspStream.ReloadDesc()
	}

	if s.rtspsStream != nil {
		s.rtspsStream.ReloadDesc()
	}

	if s.rtspPlaybackStream != nil {
		s.rtspPlaybackStream.ReloadDesc()
	}

	if s.rtspsPlaybackStream != nil {
		s.rtspsPlaybackStream.ReloadDesc()
	}
}

// A stock gortsplib build retains the per-packet fallback.
type streamVideoBatchWriter interface {
	TryWriteVideoBatch(*description.Media, []*rtp.Packet, time.Time) bool
}

func (s *Stream) writeRTSP(outMedia *description.Media, pkts []*rtp.Packet, ntp time.Time) {
	if s.rtspStream != nil {
		writer, ok := any(s.rtspStream).(streamVideoBatchWriter)
		if len(pkts) <= 1 || !ok || outMedia.Type != description.MediaTypeVideo ||
			!writer.TryWriteVideoBatch(outMedia, pkts, ntp) {
			for _, pkt := range pkts {
				err := s.rtspStream.WritePacketRTPWithNTP(outMedia, pkt, ntp)
				if err != nil {
					s.Parent.Log(logger.Error, "error writing packet to RTSP stream: %v", err)
				}
			}
		}
	}

	if s.rtspsStream != nil {
		for _, pkt := range pkts {
			err := s.rtspsStream.WritePacketRTPWithNTP(outMedia, pkt, ntp)
			if err != nil {
				s.Parent.Log(logger.Error, "error writing packet to RTSPS stream: %v", err)
			}
		}
	}
}
