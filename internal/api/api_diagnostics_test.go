package api

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/defs"
	"github.com/bluenviron/mediamtx/internal/formatlabel"
)

func TestPathDiagnostics(t *testing.T) {
	path := func(n uint64) *defs.APIPath {
		return &defs.APIPath{
			Online:             true,
			Tracks:             []defs.APIPathTrackCodec{formatlabel.H264},
			InboundBytes:       100 * n,
			InboundVideoFrames: n,
			Source: &defs.APIPathSource{
				Type:    defs.APIPathSourceTypeGB28181Source,
				GB28181: &defs.APIStaticSourceTypeSpecificGB28181{InboundRTPPackets: n},
			},
		}
	}
	a, b := path(11), path(61)
	report := pathDiagnostics(a, b, 2*time.Second)
	require.Equal(t, "healthy", report.Status)
	require.Equal(t, 20000.0, report.Bitrate)
	require.Equal(t, 25.0, *report.FPS)
	b.Source.GB28181.InboundRTPPacketsLost = 10
	b.Source.GB28181.TimestampRepairs = 1
	report = pathDiagnostics(a, b, time.Second)
	require.Equal(t, "degraded", report.Status)
	require.Equal(t, []string{"packetLoss", "timestampRepaired"}, report.Issues)
	require.InDelta(t, 1.0/6, *report.PacketLossRate, 0.0001)
	require.Equal(t, "sampling", pathDiagnostics(b, a, time.Second).Status)
	b.OnlineTime = new(time.Now())
	require.Equal(t, "sampling", pathDiagnostics(a, b, time.Second).Status)
	a.Online = false
	a.Source.GB28181.WaitingKeyFrame = true
	report = pathDiagnostics(a, a, time.Second)
	require.Equal(t, "offline", report.Status)
	require.Contains(t, report.Issues, "waitingKeyFrame")
}
