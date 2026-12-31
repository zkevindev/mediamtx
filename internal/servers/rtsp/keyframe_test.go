package rtsp

import (
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/unit"
)

func TestKeyframeGate(t *testing.T) {
	var gate keyframeGate
	feed := func(ts uint32, seq uint16, p unit.Payload) []*rtp.Packet {
		return gate.filter(&unit.Unit{Payload: p}, []*rtp.Packet{{Timestamp: ts, SequenceNumber: seq}})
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

func TestAudioStartGate(t *testing.T) {
	start := time.Unix(100, 0)
	early := start.Add(-60 * time.Millisecond)
	var gate audioStartGate
	require.False(t, gate.accept(start, early))
	require.True(t, gate.accept(start, start))
	require.True(t, gate.accept(start, early)) // no filtering once started
	for _, ts := range []time.Time{{}, start.Add(-time.Hour), start.Add(time.Millisecond)} {
		var other audioStartGate
		require.True(t, other.accept(start, ts))
	}
	var audioOnly audioStartGate
	require.True(t, audioOnly.accept(time.Time{}, early))
}

func TestPlaybackPacketSize(t *testing.T) {
	for _, query := range []string{
		"", "rtpPacketSize=-1", "rtpPacketSize=1499", "rtpPacketSize=8193",
		"rtpPacketSize=8192&rtpPacketSize=4096", "rtpPacketSize=abc", "rtpPacketSize=4096&bad=%",
	} {
		require.Zero(t, playbackPacketSize(query))
	}
	require.Equal(t, 1500, playbackPacketSize("rtpPacketSize=1500"))
	require.Equal(t, 8192, playbackPacketSize("fastsend=2&rtpPacketSize=8192"))
}

func TestPlaybackNALU(t *testing.T) {
	for _, payload := range []unit.Payload{
		unit.PayloadH264{{0x65, 1, 2}},
		unit.PayloadH264{{0x41, 1, 2}, {0x41, 3, 4}},
		unit.PayloadH265{{0x26, 1, 2}},
		unit.PayloadH265{{2, 1}},
		unit.PayloadH264{nil},
	} {
		nalu, _ := playbackNALU(&unit.Unit{Payload: payload})
		require.Nil(t, nalu)
	}
}

func TestPlaybackFragmentCount(t *testing.T) {
	const limit = 4084
	for _, prefix := range []int{2, 3} {
		for _, n := range []int{limit - 1, limit, 2*limit - prefix - 1, 2*limit - prefix} {
			nalu := make([]byte, n)
			u := &unit.Unit{VideoPacketized: true}
			if prefix == 2 {
				nalu[0] = 0x41
				u.Payload = unit.PayloadH264{nalu}
			} else {
				nalu[0], nalu[1] = 2, 1
				u.Payload = unit.PayloadH265{nalu}
			}
			count := 1
			if n >= limit {
				count = 0
				for body := n - (prefix - 1); body > 0; body -= limit - prefix {
					count++
				}
			}
			packets := []*rtp.Packet{{Timestamp: 42}, {Timestamp: 42}}
			got := playbackFragments(u, packets, limit)
			require.Equal(t, count, got.Count)
			require.EqualValues(t, 42, got.Timestamp)
			u.VideoPacketized = false
			require.Nil(t, playbackFragments(u, packets, limit).NALU)
			u.VideoFragments = &unit.VideoFragments{NALU: nalu, Timestamp: 84, PayloadMaxSize: 1400, Count: 7}
			got = playbackFragments(u, nil, limit)
			require.Equal(t, count, got.Count)
			require.EqualValues(t, 84, got.Timestamp)
			require.Equal(t, 7, u.VideoFragments.Count)
			require.Equal(t, 1400, u.VideoFragments.PayloadMaxSize)
		}
	}
}
