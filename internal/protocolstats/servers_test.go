package protocolstats

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/defs"
)

type statsPaths struct {
	defs.APIPathManager
	source *defs.APIStaticSource
}

func (p *statsPaths) APIStaticSourcesGet(string) (*defs.APIStaticSource, error) {
	return p.source, nil
}

func (*statsPaths) APIForwardDestsList(string) (*defs.APIForwardDestList, error) {
	return &defs.APIForwardDestList{Items: []defs.APIForwardDest{
		{
			Type: defs.APIForwardDestTypeSRT, State: defs.APIForwardDestStateForwarding,
			TypeSpecific: &defs.APIForwardDestTypeSpecificSRT{OutboundFramesDiscarded: 7},
		},
		{
			Type: defs.APIForwardDestTypeWebRTC, State: defs.APIForwardDestStateForwarding,
			TypeSpecific: &defs.APIForwardDestTypeSpecificWebRTC{OutboundFramesDiscarded: 9},
		},
		{Type: defs.APIForwardDestTypeSRT, State: defs.APIForwardDestStateIdle},
	}}, nil
}

func TestSnapshotForwardDrops(t *testing.T) {
	s := Servers{Paths: &statsPaths{}}
	snap := s.Snapshot([]defs.APIPath{{Name: "cam", ForwardDestCount: 3}})
	drops := make(map[string]uint64)
	require.Len(t, snap.Connections, 2)
	for _, c := range snap.Connections {
		require.Equal(t, "forward", c.State)
		drops[c.Type] = c.OutboundFramesDiscarded
	}
	require.Equal(t, map[string]uint64{"srt": 7, "webRTC": 9}, drops)
}

func TestSnapshotStaticSource(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		kind defs.APIPathSourceType
		info defs.APIStaticSourceTypeSpecific
		sent uint64
	}{
		{defs.APIPathSourceTypeRTSPSource, &defs.APIStaticSourceTypeSpecificRTSP{
			RemoteAddr: "peer", InboundBytes: 100, OutboundBytes: 20,
		}, 20},
		{defs.APIPathSourceTypeRTMPSource, &defs.APIStaticSourceTypeSpecificRTMP{
			RemoteAddr: "peer", InboundBytes: 100, OutboundBytes: 20,
		}, 20},
		{defs.APIPathSourceTypeSRTSource, &defs.APIStaticSourceTypeSpecificSRT{
			RemoteAddr: "peer", BytesReceived: 100, BytesSent: 20,
		}, 20},
		{defs.APIPathSourceTypeWebRTCSource, &defs.APIStaticSourceTypeSpecificWebRTC{
			RemoteAddr: "peer", InboundBytes: 100, OutboundBytes: 20,
		}, 20},
		{defs.APIPathSourceTypeMoQSource, &defs.APIStaticSourceTypeSpecificMoQ{
			RemoteAddr: "peer", InboundBytes: 100,
		}, 0},
		{defs.APIPathSourceTypeHLSSource, nil, 0},
		{defs.APIPathSourceTypeRTPSource, nil, 0},
		{defs.APIPathSourceTypeMPEGTSSource, nil, 0},
		{defs.APIPathSourceTypeRPICameraSource, nil, 0},
	} {
		t.Run(string(tc.kind), func(t *testing.T) {
			s := Servers{Paths: &statsPaths{source: &defs.APIStaticSource{Type: tc.kind, TypeSpecific: tc.info}}}
			snap := s.Snapshot([]defs.APIPath{
				{
					Name: "cam", Online: true, OnlineTime: &now, Source: &defs.APIPathSource{Type: tc.kind},
					Tracks2: []defs.APIPathTrack{{Codec: "H264"}}, InboundBytes: 80, OutboundBytes: 200,
				},
				{Name: "offline", Source: &defs.APIPathSource{Type: tc.kind}, Available: true},
				{
					Name: "publisher", Online: true, OnlineTime: &now,
					Source: &defs.APIPathSource{Type: defs.APIPathSourceTypeRTSPSession},
				},
			})
			want := Connection{
				Type: string(tc.kind), ID: "cam", Path: "cam", State: "publish", Created: now,
				InboundBytes: 80, OutboundBytes: tc.sent, Codecs: []string{"H264"},
			}
			if tc.info != nil {
				want.RemoteAddr, want.InboundBytes = "peer", 100
			}
			require.Equal(t, []Connection{want}, snap.Connections)
		})
	}
}
