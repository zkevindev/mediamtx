package metrics

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/defs"
)

func TestVideoRecoveryMetrics(t *testing.T) {
	j := &defs.APIJT1078Source{
		LocalAddr: "127.0.0.1:3020", Transport: "tcp", SIM: "013800000001", RemoteAddr: "127.0.0.1:50000",
		InboundPackets: 12, LatePackets: 2, MissingPackets: 1, SkippedVideoFrames: 3, WaitingKeyFrame: true,
		Listener: defs.APIJT1078Listener{Routes: 2, Packets: 20, UnknownRoutes: 5},
	}
	paths := []defs.APIPath{
		{Name: "front", Source: &defs.APIPathSource{JT1078: j}},
		{Name: "rear", Source: &defs.APIPathSource{JT1078: j}},
		{Name: "cam", Source: &defs.APIPathSource{GB28181: &defs.APIStaticSourceTypeSpecificGB28181{
			Transport: "udp", Multiplex: true, InboundRTPPacketsReordered: 4,
			InboundRTPPacketsLate: 6, SkippedVideoFrames: 7,
		}}},
	}
	var b strings.Builder
	writePathStats(&b, paths, "")
	all := b.String()
	require.NotContains(t, all, j.SIM)
	require.NotContains(t, all, j.RemoteAddr)
	require.Equal(t, 1, strings.Count(all, "jt1078_listener_packets{"))
	const jt = `{name="front",transport="tcp"}`
	const gb = `{multiplex="true",name="cam",transport="udp"}`
	require.Contains(t, all, "jt1078_late_packets"+jt+" 2\n")
	require.Contains(t, all, "jt1078_missing_packets"+jt+" 1\n")
	require.Contains(t, all, "jt1078_waiting_key_frame"+jt+" 1\n")
	require.Contains(t, all, "jt1078_skipped_video_frames"+jt+" 3\n")
	require.Contains(t, all, "gb28181_rtp_packets_reordered"+gb+" 4\n")
	require.Contains(t, all, "gb28181_rtp_packets_late"+gb+" 6\n")
	require.Contains(t, all, "gb28181_waiting_key_frame"+gb+" 0\n")
	require.Contains(t, all, "gb28181_skipped_video_frames"+gb+" 7\n")

	b.Reset()
	writePathStats(&b, paths, "rear")
	require.NotContains(t, b.String(), "front")
	require.NotContains(t, b.String(), "gb28181_")
	require.Contains(t, b.String(), `jt1078_listener_packets{localAddr="127.0.0.1:3020",transport="tcp"} 20`)
	require.Contains(t, b.String(), `jt1078_inbound_packets{name="rear",transport="tcp"} 12`)
}
