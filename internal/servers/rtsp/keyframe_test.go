package rtsp

import (
	"testing"

	"github.com/pion/rtp"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/unit"
)

func TestKeyframeGate(t *testing.T) {
	var gate keyframeGate
	feed := func(ts uint32, seq uint16, p unit.Payload) []*rtp.Packet {
		return gate.filter(&unit.Unit{RTPPackets: []*rtp.Packet{{Timestamp: ts, SequenceNumber: seq}}, Payload: p})
	}
	require.Empty(t, feed(0, 1, unit.PayloadH265{{2, 1}}))
	require.Empty(t, feed(1, 2, nil))
	require.Empty(t, feed(2, 3, nil))
	pkts := feed(2, 4, unit.PayloadH265{{0x26, 1}})
	require.Len(t, pkts, 2)
	require.EqualValues(t, 3, pkts[0].SequenceNumber)
	require.EqualValues(t, 4, pkts[1].SequenceNumber)
	require.Len(t, feed(3, 5, unit.PayloadH265{{2, 1}}), 1)
	require.Len(t, feed(4, 6, nil), 1)
}
