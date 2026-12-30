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

func TestGB28181UDPRebind(t *testing.T) {
	for _, shared := range []bool{false, true} {
		t.Run(fmt.Sprintf("shared=%t", shared), func(t *testing.T) {
			p, ok := newInstance(t, gbTestConf+"readTimeout: 1s\npaths: {}\n")
			require.True(t, ok)
			defer p.Close()
			pm := p.pathManager
			req := defs.APIGB28181Open{Stream: "cam", Transport: "udp", SSRC: "42", Multiplex: shared}
			initial, err := pm.GB28181Open(t.Context(), req)
			require.NoError(t, err)
			connect := func() net.Conn {
				t.Helper()
				c, e := net.Dial("udp", initial.LocalAddr)
				require.NoError(t, e)
				t.Cleanup(func() { c.Close() })
				return c
			}
			old, next := connect(), connect()
			send := func(c net.Conn, seq uint16, data []byte) {
				t.Helper()
				b, e := (&rtp.Packet{
					Version: 2, PayloadType: 96, SequenceNumber: seq, SSRC: 42,
					Timestamp: 90000 + uint32(seq)*3600, Marker: true, Payload: data,
				}).Marshal()
				require.NoError(t, e)
				_, e = c.Write(b)
				require.NoError(t, e)
			}
			verify := func(peer net.Conn, packets, frames, filtered uint64) {
				t.Helper()
				require.EventuallyWithT(t, func(c *assert.CollectT) {
					path, e := pm.APIPathsGet(req.Stream)
					require.NoError(c, e)
					g := path.Source.GB28181
					require.NotNil(c, g)
					require.Equal(c, peer.LocalAddr().String(), g.RemoteAddr)
					require.Equal(c, packets, g.InboundRTPPackets)
					require.Equal(c, frames, path.InboundVideoFrames)
					require.Zero(c, g.DecodeErrors)
					require.Zero(c, g.InboundRTPPacketsLost)
					require.Zero(c, g.InboundRTPPacketsLate)
					if shared {
						require.Equal(c, filtered, g.Listener.FilteredPackets)
					}
				}, 750*time.Millisecond, 10*time.Millisecond)
			}
			send(old, 9000, gbPack())
			verify(old, 1, 1, 0)
			// A different port must not consume the expected sequence, even
			// with matching SSRC, payload type and source IP.
			send(next, 9001, []byte{1, 2, 3})
			send(old, 9001, gbPack())
			verify(old, 2, 2, 1)
			require.Eventually(t, func() bool {
				path, e := pm.APIPathsGet(req.Stream)
				return e == nil && !path.Online && path.Source.GB28181.RemoteAddr == ""
			}, 3*time.Second, 10*time.Millisecond)
			send(next, 0, gbPack())
			verify(next, 3, 1, 1)
			send(old, 1, []byte{1, 2, 3})
			send(next, 1, gbPack())
			verify(next, 4, 2, 2)
			items, err := pm.GB28181List(t.Context(), req.Stream)
			require.NoError(t, err)
			require.Len(t, items, 1)
			require.Equal(t, initial.ID, items[0].ID)
			require.Equal(t, initial.Port, items[0].Port)
		})
	}
}
