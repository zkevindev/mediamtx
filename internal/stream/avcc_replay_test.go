package stream_test

import (
	"testing"

	"github.com/pion/rtp"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/test"
	"github.com/bluenviron/mediamtx/internal/unit"
)

// Isolate AVCC conversion for 32 readers replaying the same reassembled
// 16 KiB P-frame. Exclude packet generation, decoding and network writes.
func BenchmarkAVCCReplay(b *testing.B) {
	c := newCacheTestClock(b, test.FormatH264, true, false)
	enc, err := test.FormatH264.CreateEncoder()
	require.NoError(b, err)
	nalu := make([]byte, 16*1024)
	nalu[0] = 0x41
	pkts, err := enc.Encode([][]byte{nalu})
	require.NoError(b, err)
	require.Greater(b, len(pkts), 1)
	var u *unit.Unit
	for _, p := range pkts {
		u = c.write(c.video, &unit.Unit{RTPPackets: []*rtp.Packet{p}})
	}
	require.Equal(b, unit.PayloadH264{nalu}, u.Payload)
	b.ReportAllocs()
	for b.Loop() {
		for range 32 {
			data, marshalErr := u.AVCC(0)
			if marshalErr != nil || len(data) != len(nalu)+4 {
				b.Fatal("invalid sample")
			}
		}
	}
}
