package dashboard

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/defs"
)

func TestMeasure(t *testing.T) {
	start := time.Now()
	now := start.Add(2 * time.Second)
	before := []defs.APIPath{
		{Name: "live", AvailableTime: &start, InboundBytes: 100, OutboundBytes: 50},
		{Name: "gone", AvailableTime: &start, InboundBytes: 4096},
		{Name: "restarted", AvailableTime: &start, InboundBytes: 10},
		{Name: "reset", AvailableTime: &start, OutboundBytes: 100},
	}
	after := []defs.APIPath{
		{Name: "new", AvailableTime: &now, InboundBytes: 800, Online: true},
		{Name: "live", AvailableTime: &start, InboundBytes: 150, OutboundBytes: 75, Online: true, ReaderCount: 2},
		{Name: "reset", AvailableTime: &start, OutboundBytes: 10},
		{Name: "restarted", AvailableTime: &now, InboundBytes: 400, Online: true},
		{Name: "idle"},
	}
	require.Equal(t, point{Time: now.UnixMilli(), In: 200, Out: 100, Online: 3, Readers: 2},
		measure(before, after, now, now.Sub(start)))
}

type testPathManager struct {
	items []defs.APIPath
	err   error
}

func (m *testPathManager) APIPathsList() (*defs.APIPathList, error) {
	return &defs.APIPathList{Items: m.items}, m.err
}

func TestSamplerExcludesCascadeReaders(t *testing.T) {
	pm := &testPathManager{items: []defs.APIPath{{
		Name: "cam", ReaderCount: 2,
		Readers: []defs.APIPathReader{
			{Type: defs.APIPathReaderTypeGB28181Sender},
			{Type: defs.APIPathReaderTypeHTTPFLVConn},
		},
	}}}
	s := &Server{PathManager: pm}
	data, err := s.stats.snapshot(t.Context(), s)
	require.NoError(t, err)
	require.Equal(t, uint64(1), data.History[0].Readers)
	require.Equal(t, uint64(1), data.Paths[0].ReaderCount)
	require.Equal(t, []defs.APIPathReader{{Type: defs.APIPathReaderTypeHTTPFLVConn}}, data.Paths[0].Readers)
}

func TestSampler(t *testing.T) {
	pm := &testPathManager{}
	s := &Server{PathManager: pm}
	first, err := s.stats.snapshot(t.Context(), s)
	require.NoError(t, err)
	require.Nil(t, first.CPU)
	require.Len(t, first.History, 1)
	second, err := s.stats.snapshot(t.Context(), s)
	require.NoError(t, err)
	require.Same(t, first, second)

	s.stats.last = time.Now().Add(-3 * time.Second)
	next, err := s.stats.snapshot(t.Context(), s)
	require.NoError(t, err)
	require.Len(t, next.History, 2)
	require.Len(t, first.History, 1)

	s.stats.last = time.Now().Add(-time.Minute)
	pm.err = errors.New("unavailable")
	_, err = s.stats.snapshot(t.Context(), s)
	require.ErrorIs(t, err, pm.err)
	pm.err = nil
	restarted, err := s.stats.snapshot(t.Context(), s)
	require.NoError(t, err)
	require.Nil(t, restarted.CPU)
	require.Len(t, restarted.History, 1)
}
