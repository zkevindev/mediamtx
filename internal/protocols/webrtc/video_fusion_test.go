package webrtc

import (
	"testing"

	"github.com/pion/rtp"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/unit"
)

func TestFrameVideoTimestamp(t *testing.T) {
	u := &unit.Unit{RTPPackets: []*rtp.Packet{{Timestamp: 1234}}}
	require.Equal(t, uint32(1234), videoTimestamp(u))
	u.RTPPackets = nil
	u.VideoFragments = &unit.VideoFragments{Timestamp: 8765}
	require.Equal(t, uint32(8765), videoTimestamp(u))
}

func TestFilterH264Shared(t *testing.T) {
	dji := append([]byte{6, 5, 16}, djiSEIUserDataUnregisteredUUID[:]...)
	first, last := []byte{7, 2}, []byte{5, 3}
	original := unit.PayloadH264{first, dji, dji, last}
	filtered := filterH264SEI(original)
	require.Equal(t, unit.PayloadH264{first, last}, filtered)
	require.Equal(t, unit.PayloadH264{first, dji, dji, last}, original)
	require.Empty(t, filterH264SEI(unit.PayloadH264{dji, dji}))
	ordinary := unit.PayloadH264{first, {6, 5, 1, 9}, last}
	require.Same(t, &ordinary[0], &filterH264SEI(ordinary)[0])
}
