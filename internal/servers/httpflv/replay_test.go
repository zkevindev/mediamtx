package httpflv

import (
	"errors"
	"io"
	"net/http/httptest"
	"testing"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/stream"
	"github.com/bluenviron/mediamtx/internal/test"
	"github.com/bluenviron/mediamtx/internal/unit"
)

type replayResponse struct {
	*httptest.ResponseRecorder
	flushes int
	err     error
}

func (r *replayResponse) FlushError() error {
	r.flushes++
	return r.err
}

func TestMuxerReplay(t *testing.T) {
	run := func(batch bool) []byte {
		w := &replayResponse{ResponseRecorder: httptest.NewRecorder()}
		m := &muxer{w: w}
		r := &stream.Reader{}
		require.NoError(t, m.Initialize(&description.Session{
			Medias: []*description.Media{test.MediaH264, test.MediaMPEG4Audio},
		}, r))
		require.NoError(t, m.WriteHeader())
		send := func() error {
			if err := m.writeVideo(&unit.Unit{Payload: unit.PayloadH264{
				test.FormatH264.SPS, test.FormatH264.PPS, {0x65, 1, 2},
			}}); err != nil {
				return err
			}
			require.Equal(t, 2, w.flushes)
			if err := m.writeAudio(&unit.Unit{Payload: unit.PayloadMPEG4Audio{{1, 2}}}); err != nil {
				return err
			}
			return m.writeVideo(&unit.Unit{PTS: 3600, Payload: unit.PayloadH264{{0x41, 1}}})
		}
		if batch {
			require.NoError(t, r.BatchReplay(send))
			require.Equal(t, 3, w.flushes)
		} else {
			require.NoError(t, send())
			require.Equal(t, 4, w.flushes)
		}
		n := w.flushes
		require.NoError(t, m.writeAudio(&unit.Unit{PTS: 4410, Payload: unit.PayloadMPEG4Audio{{3, 4}}}))
		require.Equal(t, n+1, w.flushes)
		w.err = io.ErrClosedPipe
		require.ErrorIs(t, r.BatchReplay(func() error { return nil }), io.ErrClosedPipe)
		require.False(t, m.batching)
		fail := errors.New("decode error")
		require.ErrorIs(t, r.BatchReplay(func() error { return fail }), fail)
		require.False(t, m.batching)
		return w.Body.Bytes()
	}
	require.Equal(t, run(false), run(true))
}
