package httpfmp4

import (
	"bytes"
	"context"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/stream"
	"github.com/bluenviron/mediamtx/internal/test"
	"github.com/bluenviron/mediamtx/internal/unit"
)

type syncRecorder struct {
	mu sync.Mutex
	*httptest.ResponseRecorder
}

func (r *syncRecorder) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ResponseRecorder.Write(p)
}

func (r *syncRecorder) Flush() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ResponseRecorder.Flush()
}

func (r *syncRecorder) bytes() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]byte(nil), r.Body.Bytes()...)
}

func TestSharedHubMultiViewerAndCleanup(t *testing.T) {
	desc := &description.Session{Medias: []*description.Media{test.MediaH264, test.MediaMPEG4Audio}}
	strm := &stream.Stream{
		OrigDesc:          desc,
		WriteQueueSize:    512,
		UDPMaxPayloadSize: 1462,
		Parent:            test.NilLogger,
	}
	require.NoError(t, strm.Initialize())
	defer strm.Close()

	ss := &stream.SubStream{Stream: strm, UseRTPPackets: false}
	require.NoError(t, ss.Initialize())

	sub1, err := subscribeShared(strm, test.NilLogger)
	require.NoError(t, err)
	w1 := &syncRecorder{ResponseRecorder: httptest.NewRecorder()}
	ctx1, cancel1 := context.WithCancel(context.Background())
	done1 := make(chan error, 1)
	go func() { done1 <- sub1.Serve(ctx1, w1) }()

	idr := unit.PayloadH264{test.FormatH264.SPS, test.FormatH264.PPS, {0x65, 1, 2}}
	pframe := unit.PayloadH264{{0x41, 3, 4}}

	// Opening keyframe + P-frame starts viewer 1.
	ss.WriteUnit(desc.Medias[0], desc.Medias[0].Formats[0], &unit.Unit{PTS: 90000, Payload: idr})
	ss.WriteUnit(desc.Medias[0], desc.Medias[0].Formats[0], &unit.Unit{PTS: 93600, Payload: pframe})
	ss.WriteUnit(
		desc.Medias[1],
		desc.Medias[1].Formats[0],
		&unit.Unit{PTS: 44100, Payload: unit.PayloadMPEG4Audio{{1}, {2}}},
	)

	require.Eventually(t, func() bool {
		return len(w1.bytes()) > 0
	}, 2*time.Second, 10*time.Millisecond)

	// Viewer 2 joins mid-GOP and shares the same hub.
	sub2, err := subscribeShared(strm, test.NilLogger)
	require.NoError(t, err)
	w2 := &syncRecorder{ResponseRecorder: httptest.NewRecorder()}
	ctx2, cancel2 := context.WithCancel(context.Background())
	done2 := make(chan error, 1)
	go func() { done2 <- sub2.Serve(ctx2, w2) }()

	sharedHubsMu.Lock()
	require.Len(t, sharedHubs, 1)
	sharedHubsMu.Unlock()

	// Next keyframe + following P-frame activates viewer 2 cleanly.
	ss.WriteUnit(desc.Medias[0], desc.Medias[0].Formats[0], &unit.Unit{PTS: 108000, Payload: idr})
	ss.WriteUnit(desc.Medias[0], desc.Medias[0].Formats[0], &unit.Unit{PTS: 111600, Payload: pframe})

	require.Eventually(t, func() bool {
		return len(w2.bytes()) > 0
	}, 2*time.Second, 10*time.Millisecond)

	cancel1()
	cancel2()
	require.NoError(t, <-done1)
	require.NoError(t, <-done2)
	sub1.Close()
	sub2.Close()

	// Verify both streams contain a valid fMP4 init segment followed by valid parts.
	for i, raw := range [][]byte{w1.bytes(), w2.bytes()} {
		moofOff := bytes.Index(raw, []byte("moof"))
		require.Greater(t, moofOff, 4, "viewer %d missing moof", i)
		initBytes := raw[:moofOff-4]
		partBytes := raw[moofOff-4:]

		var init fmp4.Init
		require.NoError(t, init.Unmarshal(bytes.NewReader(initBytes)), "viewer %d init", i)
		require.Len(t, init.Tracks, 2)
		var parts fmp4.Parts
		require.NoError(t, parts.Unmarshal(partBytes), "viewer %d parts", i)
		require.NotEmpty(t, parts)
		require.False(t, parts[0].Tracks[0].Samples[0].IsNonSyncSample, "viewer %d must start on keyframe", i)
	}

	require.Greater(t, strm.OutboundBytes(), uint64(0))

	sharedHubsMu.Lock()
	require.Empty(t, sharedHubs)
	sharedHubsMu.Unlock()
}

func TestSharedHubSlowViewerResumesWithNewInitAndKeyframe(t *testing.T) {
	desc := &description.Session{Medias: []*description.Media{test.MediaH264}}
	strm := &stream.Stream{
		OrigDesc:          desc,
		WriteQueueSize:    512,
		UDPMaxPayloadSize: 1462,
		Parent:            test.NilLogger,
	}
	require.NoError(t, strm.Initialize())
	defer strm.Close()

	ss := &stream.SubStream{Stream: strm, UseRTPPackets: false}
	require.NoError(t, ss.Initialize())

	s, err := subscribeShared(strm, test.NilLogger)
	require.NoError(t, err)
	defer s.Close()
	sub := s.(*sharedSubscriber)

	write := func(pts int64, au unit.PayloadH264) {
		ss.WriteUnit(desc.Medias[0], desc.Medias[0].Formats[0], &unit.Unit{PTS: pts, Payload: au})
		time.Sleep(200 * time.Microsecond)
	}

	pps2 := []byte{0x68, 0xee, 0x3c, 0x81}
	pts := int64(90000)
	gop := func(pps []byte, n int) {
		write(pts, unit.PayloadH264{test.FormatH264.SPS, pps, {0x65, 1}})
		pts += 3600
		for range n {
			write(pts, unit.PayloadH264{{0x41, 3}})
			pts += 3600
		}
	}

	// Stall viewer until channel overflows and codec parameters change.
	for range 4 {
		gop(test.FormatH264.PPS, 49)
	}
	gop(pps2, 49)

	require.Eventually(t, func() bool {
		return sub.Dropped() > 0
	}, time.Second, 5*time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	w := &syncRecorder{ResponseRecorder: httptest.NewRecorder()}
	done := make(chan error, 1)
	go func() { done <- sub.Serve(ctx, w) }()

	require.Eventually(t, func() bool {
		return len(w.bytes()) > 0
	}, time.Second, 5*time.Millisecond)

	// Recover and feed fresh GOPs with the updated PPS.
	for range 3 {
		gop(pps2, 49)
	}
	require.Eventually(t, func() bool {
		return bytes.Contains(w.bytes(), pps2)
	}, 2*time.Second, 10*time.Millisecond)

	cancel()
	require.NoError(t, <-done)

	raw := w.bytes()
	require.GreaterOrEqual(t, bytes.Count(raw, []byte("ftyp")), 2)
	require.True(t, bytes.Contains(raw, pps2))

	// Split the stream by ftyp boundaries and verify each segment's fragments
	// resume strictly on a sync sample after any timestamp gap.
	var parts fmp4.Parts
	moofOff := bytes.Index(raw, []byte("moof"))
	require.Greater(t, moofOff, 4)
	rest := raw[moofOff-4:]
	for len(rest) > 0 {
		ftypIdx := bytes.Index(rest, []byte("ftyp"))
		var chunk []byte
		if ftypIdx >= 4 {
			chunk = rest[:ftypIdx-4]
			nextMoof := bytes.Index(rest[ftypIdx:], []byte("moof"))
			if nextMoof >= 4 {
				rest = rest[ftypIdx+nextMoof-4:]
			} else {
				rest = nil
			}
		} else {
			chunk = rest
			rest = nil
		}
		if len(chunk) > 0 {
			var p fmp4.Parts
			require.NoError(t, p.Unmarshal(chunk))
			parts = append(parts, p...)
		}
	}
	require.NotEmpty(t, parts)

	var end uint64
	for i, p := range parts {
		tr := p.Tracks[0]
		if i > 0 && tr.BaseTime != end {
			require.False(t, tr.Samples[0].IsNonSyncSample, "resumed mid-GOP after drop")
		}
		end = tr.BaseTime
		for _, sample := range tr.Samples {
			end += uint64(sample.Duration)
		}
	}
}

func TestSharedHubDetachesOnError(t *testing.T) {
	desc := &description.Session{Medias: []*description.Media{test.MediaH264}}
	strm := &stream.Stream{
		OrigDesc:          desc,
		WriteQueueSize:    512,
		UDPMaxPayloadSize: 1462,
		Parent:            test.NilLogger,
	}
	require.NoError(t, strm.Initialize())
	defer strm.Close()

	ss := &stream.SubStream{Stream: strm, UseRTPPackets: false}
	require.NoError(t, ss.Initialize())

	write := func(pts int64, au unit.PayloadH264) {
		ss.WriteUnit(desc.Medias[0], desc.Medias[0].Formats[0], &unit.Unit{PTS: pts, Payload: au})
		time.Sleep(200 * time.Microsecond)
	}

	s1, err := subscribeShared(strm, test.NilLogger)
	require.NoError(t, err)

	key := unit.PayloadH264{test.FormatH264.SPS, test.FormatH264.PPS, {0x65, 1}}
	write(90000, key)
	write(93600, unit.PayloadH264{{0x41, 3}})
	write(93600, unit.PayloadH264{{0x41, 3}}) // duplicate timestamp triggers hub error

	select {
	case err = <-s1.(*sharedSubscriber).errCh:
		require.Error(t, err)
	case <-time.After(time.Second):
		t.Fatal("hub did not report error")
	}

	// New viewer joining before viewer 1 closes must attach to a fresh healthy hub.
	s2, err := subscribeShared(strm, test.NilLogger)
	require.NoError(t, err)
	defer s2.Close()
	s1.Close()

	pts := int64(180000)
	for range 3 {
		write(pts, key)
		pts += 3600
		for range 5 {
			write(pts, unit.PayloadH264{{0x41, 3}})
			pts += 3600
		}
	}

	sub2 := s2.(*sharedSubscriber)
	require.Eventually(t, func() bool {
		return len(sub2.ch) > 0
	}, time.Second, 10*time.Millisecond)
	require.Empty(t, sub2.errCh)
}
