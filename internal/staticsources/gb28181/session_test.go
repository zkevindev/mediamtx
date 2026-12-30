package gb28181

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/mpeg4audio"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/defs"
	"github.com/bluenviron/mediamtx/internal/protocols/gb28181"
	"github.com/bluenviron/mediamtx/internal/stream"
	"github.com/bluenviron/mediamtx/internal/test"
	"github.com/bluenviron/mediamtx/internal/unit"
)

type testParent struct {
	t     *testing.T
	units chan *unit.Unit
}

func (p *testParent) SetReady(req defs.PathSourceStaticSetReadyReq) defs.PathSourceStaticSetReadyRes {
	s := &stream.Stream{
		OrigDesc: req.Desc, WriteQueueSize: 64, UDPMaxPayloadSize: 1460,
		ReplaceNTP: req.ReplaceNTP, Parent: test.NilLogger,
	}
	require.NoError(p.t, s.Initialize())
	p.t.Cleanup(s.Close)
	ss := &stream.SubStream{Stream: s, UseRTPPackets: req.UseRTPPackets}
	require.NoError(p.t, ss.Initialize())
	reader := &stream.Reader{Parent: test.NilLogger}
	for _, media := range req.Desc.Medias {
		reader.OnData(media, media.Formats[0], func(u *unit.Unit) error {
			p.units <- u
			return nil
		})
	}
	s.AddReader(reader)
	p.t.Cleanup(func() { s.RemoveReader(reader) })
	return defs.PathSourceStaticSetReadyRes{SubStream: ss}
}

func (p *testParent) next() *unit.Unit {
	p.t.Helper()
	select {
	case u := <-p.units:
		require.NotEmpty(p.t, u.RTPPackets)
		require.False(p.t, u.NTP.IsZero())
		return u
	case <-time.After(2 * time.Second):
		p.t.Fatal("timed out waiting for media")
		return nil
	}
}

func TestSessionAAC(t *testing.T) {
	p := &testParent{t: t, units: make(chan *unit.Unit, 2)}
	s := &session{state: &videoState{}, setReady: p.SetReady, onError: func(err error) { t.Fatal(err) }}
	pack := gb28181.Pack{VideoType: gb28181.H265, AudioType: gb28181.AAC}
	pack.Video = gb28181.Frame{PTS: 90000, Data: []byte{0, 0, 1, 0x26, 1, 2}}
	require.NoError(t, s.write(pack))
	require.Nil(t, s.stream)

	adts, err := (mpeg4audio.ADTSPackets{
		{Type: 2, SampleRate: 16000, ChannelConfig: 1, AU: []byte{1, 2, 3}},
		{Type: 2, SampleRate: 16000, ChannelConfig: 1, AU: []byte{4, 5, 6}},
	}).Marshal()
	require.NoError(t, err)
	pack.Video = gb28181.Frame{}
	pack.Audio = []gb28181.Frame{{PTS: 180000, Data: adts}}
	require.NoError(t, s.write(pack))
	video := p.next()
	require.Equal(t, unit.PayloadH265{{0x26, 1, 2}}, video.Payload)
	require.Equal(t, int64(90000), video.PTS)
	audio := p.next()
	require.Equal(t, unit.PayloadMPEG4Audio{{1, 2, 3}, {4, 5, 6}}, audio.Payload)
	require.Equal(t, int64(32000), audio.PTS)
}

func TestSessionInitialAudioMapChange(t *testing.T) {
	p := &testParent{t: t, units: make(chan *unit.Unit, 2)}
	s := &session{state: &videoState{}, setReady: p.SetReady, onError: func(err error) { t.Fatal(err) }}
	require.NoError(t, s.write(gb28181.Pack{
		VideoType: gb28181.H264, AudioType: gb28181.PCMA,
		Video: gb28181.Frame{Data: []byte{0, 0, 1, 0x65, 1}},
	}))
	require.Nil(t, s.stream)

	adts, err := (mpeg4audio.ADTSPackets{
		{Type: 2, SampleRate: 8000, ChannelConfig: 1, AU: []byte{2, 3}},
	}).Marshal()
	require.NoError(t, err)
	require.NoError(t, s.write(gb28181.Pack{
		VideoType: gb28181.H264, AudioType: gb28181.AAC,
		Audio: []gb28181.Frame{{Data: adts}},
	}))
	require.False(t, s.state.waiting.Load())
	require.Equal(t, unit.PayloadH264{{0x65, 1}}, p.next().Payload)
	require.Equal(t, unit.PayloadMPEG4Audio{{2, 3}}, p.next().Payload)
}

func TestSessionG711(t *testing.T) {
	for _, typ := range []byte{gb28181.PCMA, gb28181.PCMU} {
		p := &testParent{t: t, units: make(chan *unit.Unit, 1)}
		s := &session{state: &videoState{}, setReady: p.SetReady, onError: func(err error) { t.Fatal(err) }}
		require.NoError(t, s.write(gb28181.Pack{
			AudioType: typ, Audio: []gb28181.Frame{{PTS: 90000, Data: []byte{1, 2, 3}}},
		}))
		audio := p.next()
		require.Equal(t, unit.PayloadG711{1, 2, 3}, audio.Payload)
		require.Equal(t, int64(8000), audio.PTS)
		require.Equal(t, typ == gb28181.PCMU, s.audio.Formats[0].(*format.G711).MULaw)
	}
}

func TestSessionAnnouncedAudioWithoutPES(t *testing.T) {
	for _, typ := range []byte{gb28181.PCMA, gb28181.PCMU, gb28181.AAC} {
		p := &testParent{t: t, units: make(chan *unit.Unit, 33)}
		s := &session{state: &videoState{}, setReady: p.SetReady, onError: func(err error) { t.Fatal(err) }}
		for i := range 33 {
			require.NoError(t, s.write(gb28181.Pack{
				VideoType: gb28181.H264, AudioType: typ,
				Video: gb28181.Frame{PTS: int64(i * 3600), Data: []byte{0, 0, 1, 0x65, 1}},
			}))
		}
		require.NotNil(t, s.video)
		require.Nil(t, s.audio)
		for i := range 33 {
			require.Equal(t, int64(i*3600), p.next().PTS)
		}
	}
}

func TestSessionLateAudio(t *testing.T) {
	p := &testParent{t: t, units: make(chan *unit.Unit, 64)}
	s := &session{state: &videoState{}, setReady: p.SetReady, onError: func(err error) { t.Fatal(err) }}
	pack := gb28181.Pack{
		VideoType: gb28181.H264, AudioType: gb28181.PCMA,
		Video: gb28181.Frame{Data: []byte{0, 0, 1, 0x65, 1}},
	}
	for i := range 33 {
		pack.Video.PTS = int64(i) * 3600
		require.NoError(t, s.write(pack))
	}
	previous := s.stream
	require.Nil(t, s.audio)
	pack.Audio = []gb28181.Frame{{Data: []byte{0xd5}}}
	require.NoError(t, s.write(pack))
	require.NotSame(t, previous, s.stream)
	require.NotNil(t, s.audio)
	previous = s.stream
	require.NoError(t, s.write(pack))
	require.Same(t, previous, s.stream)
}

func TestSessionWaitingRetainsParameterSets(t *testing.T) {
	s := &session{state: &videoState{}, videoType: gb28181.H264}
	s.discardVideo()
	u, err := s.videoUnit(gb28181.Frame{Data: []byte{
		0, 0, 1, 0x67, 1, 0, 0, 1, 0x68, 2, 0, 0, 1, 0x41, 3,
	}})
	require.NoError(t, err)
	require.Equal(t, unit.PayloadH264{{0x67, 1}, {0x68, 2}}, u.Payload)
	require.EqualValues(t, 1, s.state.skipped.Load())
	s.videoType = gb28181.H265
	u, err = s.videoUnit(gb28181.Frame{Data: []byte{
		0, 0, 1, 0x40, 1, 0, 0, 1, 0x42, 1, 0, 0, 1, 0x44, 1,
	}})
	require.NoError(t, err)
	require.Equal(t, unit.PayloadH265{{0x40, 1}, {0x42, 1}, {0x44, 1}}, u.Payload)
	require.EqualValues(t, 1, s.state.skipped.Load())
	require.True(t, s.state.waiting.Load())
}

func TestSessionDamagedVideoKeepsAudio(t *testing.T) {
	p := &testParent{t: t, units: make(chan *unit.Unit, 8)}
	errors := 0
	s := &session{state: &videoState{}, setReady: p.SetReady, onError: func(error) { errors++ }}
	send := func(data []byte, sample byte) {
		t.Helper()
		require.NoError(t, s.write(gb28181.Pack{
			VideoType: gb28181.H264, AudioType: gb28181.PCMA,
			Video: gb28181.Frame{Data: data}, Audio: []gb28181.Frame{{Data: []byte{sample}}},
		}))
	}
	key := []byte{0, 0, 1, 0x65, 1}
	send(key, 1)
	require.Equal(t, unit.PayloadH264{{0x65, 1}}, p.next().Payload)
	require.Equal(t, unit.PayloadG711{1}, p.next().Payload)
	send([]byte{1, 2, 3}, 2)
	send([]byte{0, 0, 1, 0x41, 1}, 3)
	require.Equal(t, unit.PayloadG711{2}, p.next().Payload)
	require.Equal(t, unit.PayloadG711{3}, p.next().Payload)
	require.True(t, s.state.waiting.Load())
	require.EqualValues(t, 1, s.state.skipped.Load())
	require.Equal(t, 1, errors)
	send(key, 4)
	require.Equal(t, unit.PayloadH264{{0x65, 1}}, p.next().Payload)
	require.Equal(t, unit.PayloadG711{4}, p.next().Payload)
	require.False(t, s.state.waiting.Load())
}

func TestSessionWaitingKeyFrame(t *testing.T) {
	p := &testParent{t: t, units: make(chan *unit.Unit, 16)}
	r := &videoState{}
	s := &session{state: r, setReady: p.SetReady, onError: func(err error) { t.Fatal(err) }}
	send := func(codec, nalu byte, waiting bool) {
		t.Helper()
		require.NoError(t, s.write(gb28181.Pack{
			VideoType: codec, Video: gb28181.Frame{Data: []byte{0, 0, 1, nalu, 1, 2}},
		}))
		require.Equal(t, waiting, r.waiting.Load())
	}
	send(gb28181.H264, 0x41, true)
	require.Nil(t, s.stream)
	require.EqualValues(t, 1, r.skipped.Load())
	send(gb28181.H264, 0x65, false)
	send(gb28181.H264, 0x41, false)
	send(gb28181.H265, 0x02, true)
	send(gb28181.H265, 0x40, true) // VPS alone is insufficient.
	require.EqualValues(t, 2, r.skipped.Load())
	send(gb28181.H265, 0x26, false)
	send(gb28181.H264, 0x65, false)
	require.NoError(t, s.write(gb28181.Pack{
		AudioType: gb28181.PCMA, Audio: []gb28181.Frame{{Data: []byte{1}}},
	}))
	require.False(t, r.waiting.Load())
}

func TestSessionSingleAVCC(t *testing.T) {
	for _, tc := range []struct {
		codec      byte
		data, want []byte
		shared     bool
	}{
		{gb28181.H264, []byte{0, 0, 0, 1, 0x41, 3}, []byte{0, 0, 0, 2, 0x41, 3}, true},
		{gb28181.H265, []byte{0, 0, 0, 1, 2, 1, 7}, []byte{0, 0, 0, 3, 2, 1, 7}, true},
		{gb28181.H264, []byte{0, 0, 1, 0x41, 2}, []byte{0, 0, 0, 2, 0x41, 2}, false},
		{gb28181.H265, []byte{0, 0, 0, 1, 2, 1, 0, 0, 1, 2, 3}, []byte{0, 0, 0, 2, 2, 1, 0, 0, 0, 2, 2, 3}, false},
	} {
		s := &session{state: &videoState{}, videoType: tc.codec}
		u, err := s.videoUnit(gb28181.Frame{Data: tc.data})
		require.NoError(t, err)
		require.Equal(t, tc.shared, u.HasSingleAVCC())
		data, err := u.AVCC(0)
		require.NoError(t, err)
		require.Equal(t, tc.want, data)
		if tc.shared {
			require.Same(t, &tc.data[0], &data[0])
		}
	}
}

func TestSessionClockWhileWaitingForKeyframe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &testParent{t: t, units: make(chan *unit.Unit, 4)}
		s := &session{state: &videoState{}, setReady: p.SetReady, onError: func(err error) { t.Fatal(err) }}
		send := func(pts int64, nalu byte) {
			t.Helper()
			require.NoError(t, s.write(gb28181.Pack{
				VideoType: gb28181.H265, AudioType: gb28181.PCMA,
				Video: gb28181.Frame{PTS: pts, Data: []byte{0, 0, 1, nalu, 1, 2}},
				Audio: []gb28181.Frame{{PTS: pts, Data: []byte{0xd5}}},
			}))
		}
		send(90000, 2)
		audio := p.next()
		require.True(t, s.state.waiting.Load())
		// Arrival time drifts away from the PES clock before the IRAP.
		time.Sleep(750 * time.Millisecond)
		send(90000+57600, 0x26)
		video, next := p.next(), p.next()
		require.Equal(t, unit.PayloadH265{{0x26, 1, 2}}, video.Payload)
		require.Equal(t, unit.PayloadG711{0xd5}, next.Payload)
		require.Equal(t, 640*time.Millisecond, next.NTP.Sub(audio.NTP))
		require.Equal(t, next.NTP, video.NTP)
	})
}
