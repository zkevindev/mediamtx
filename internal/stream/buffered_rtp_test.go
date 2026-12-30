package stream_test

import (
	"bytes"
	"testing"

	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/test"
	"github.com/bluenviron/mediamtx/internal/unit"
)

func TestBufferedRTP(t *testing.T) {
	for _, f := range []format.Format{test.FormatH264, test.FormatH265} {
		t.Run(f.RTPMap(), func(t *testing.T) {
			c := newCacheTestSource(t, f, true)
			var seq uint16
			write := func(payload []byte, marker, borrow, release bool) {
				seq++
				pkt := &rtp.Packet{
					PayloadType: f.PayloadType(), SequenceNumber: seq,
					Timestamp: 9000, SSRC: 123, Marker: marker, Payload: payload,
				}
				b, r := c.ss.WriteBufferedRTP(c.video, f, &unit.Unit{RTPPackets: []*rtp.Packet{pkt}})
				require.Equal(t, borrow, b)
				require.Equal(t, release, r)
			}
			fragment := func(flags byte, n int) []byte {
				head := make([]byte, 0, n+3)
				head = append(head, 0x7c, flags|5)
				if f == test.FormatH265 {
					head = append(head[:0], 98, 1, flags|19)
				}
				return append(head, bytes.Repeat([]byte{7}, n)...)
			}

			// Below the MTU, the original packets can escape even on a FU.
			write(fragment(0x80, 1100), false, false, false)
			write(fragment(0x40, 20), true, false, false)
			// Switch to repacketization. A sequence gap must not authorize reuse.
			write(fragment(0x80, 1460), false, true, false)
			seq++
			write(fragment(0x40, 20), true, false, false)

			start := fragment(0x80, 1460)
			middle := fragment(0, 1460)
			write(start, false, true, false)
			write(middle, true, true, false) // an early marker is not a FU end
			write(fragment(0x40, 20), true, false, true)
			clear(start)
			clear(middle)

			// Simulate a late reader after both borrowed buffers were overwritten.
			got := cacheRead(t, c.subscribe(t, ""))
			body := bytes.Repeat([]byte{7}, 2940)
			if f == test.FormatH264 {
				require.Equal(t, unit.PayloadH264{
					test.FormatH264.SPS, test.FormatH264.PPS,
					append([]byte{0x65}, body...),
				}, got.Payload)
				write([]byte{0x41, 1}, true, false, false)
				write([]byte{24, 0, 2, 0x41, 1}, true, false, false)
			} else {
				require.Equal(t, unit.PayloadH265{
					test.FormatH265.VPS, test.FormatH265.SPS, test.FormatH265.PPS,
					append([]byte{38, 1}, body...),
				}, got.Payload)
				write([]byte{2, 1, 1}, true, false, false)
				write([]byte{96, 1, 0, 3, 2, 1, 1}, true, false, false)
			}
		})
	}
}
