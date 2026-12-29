package core

import (
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/defs"
)

func TestGB28181UDPReorder(t *testing.T) {
	p, ok := newInstance(t, gbTestConf+"paths: {}\n")
	require.True(t, ok)
	defer p.Close()
	pm := p.pathManager
	for _, shared := range []bool{false, true} {
		for _, raw := range []bool{false, true} {
			t.Run(fmt.Sprintf("shared=%t/raw=%t", shared, raw), func(t *testing.T) {
				req := defs.APIGB28181Open{
					Stream: "gb/test", IP: "127.0.0.1", SSRC: "99",
					Transport: "udp", Multiplex: shared, Passthrough: raw,
				}
				r, err := pm.GB28181Open(t.Context(), req)
				require.NoError(t, err)
				defer func() {
					require.NoError(t, pm.GB28181Close(t.Context(), defs.APIGB28181Close{Stream: req.Stream, ID: r.ID}))
				}()
				c, err := net.Dial("udp", r.LocalAddr)
				require.NoError(t, err)
				defer c.Close()
				send := func(seq uint16, ts uint32, end bool, data []byte) {
					b, e := (&rtp.Packet{
						Version: 2, PayloadType: 96, SSRC: 99, SequenceNumber: seq,
						Timestamp: ts, Marker: end, Payload: data,
					}).Marshal()
					require.NoError(t, e)
					_, e = c.Write(b)
					require.NoError(t, e)
				}
				pack := gbPack()
				// The last fragment arrives first, across sequence wrap.
				send(0, 90000, true, pack[26:])
				send(0, 90000, true, pack[26:])
				send(65534, 90000, false, pack[:3])
				send(65535, 90000, false, pack[3:26])
				send(65535, 90000, false, pack[3:26])
				verify := func(n, frames, lost uint64) {
					t.Helper()
					require.EventuallyWithT(t, func(c *assert.CollectT) {
						path, e := pm.APIPathsGet(req.Stream)
						require.NoError(c, e)
						require.True(c, path.Online)
						require.Equal(c, n, path.Source.GB28181.InboundRTPPackets)
						require.Equal(c, frames, path.InboundVideoFrames)
						require.Equal(c, lost, path.Source.GB28181.InboundRTPPacketsLost)
					}, time.Second, 10*time.Millisecond)
				}
				verify(5, 1, 0)
				// No more packets arrive after this keyframe. Don't wait for 64
				// more packets or an idle disconnect to resolve the missing packet.
				send(2, 93600, true, pack)
				verify(6, 2, 1)
				send(1, 91800, true, pack)
				send(3, 97200, true, pack)
				verify(8, 3, 1)
				path, err := pm.APIPathsGet(req.Stream)
				require.NoError(t, err)
				require.Equal(t, uint64(1), path.Source.GB28181.InboundRTPPacketsReordered)
				require.Equal(t, uint64(3), path.Source.GB28181.InboundRTPPacketsLate)
				if !raw {
					// Lose one more packet, then receive two predictive frames.
					predictive := gbPack()
					predictive[50] = 0x41
					send(5, 104400, true, predictive)
					send(6, 108000, true, predictive)
					verify(10, 3, 2)
					send(7, 111600, true, pack)
					verify(11, 4, 2)
				}
			})
		}
	}
}
