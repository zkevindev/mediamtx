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
