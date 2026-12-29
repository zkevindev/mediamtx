package rtp_test

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph264"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/conf"
	"github.com/bluenviron/mediamtx/internal/defs"
	"github.com/bluenviron/mediamtx/internal/staticsources/rtp"
	"github.com/bluenviron/mediamtx/internal/test"
	"github.com/bluenviron/mediamtx/internal/unit"
)

func TestSourceUDP(t *testing.T) {
	for _, ca := range []string{
		"unicast",
		"unicast reordered",
		"multicast",
		"multicast with interface",
		"multicast with all interfaces",
		"unicast with source",
	} {
		t.Run(ca, func(t *testing.T) {
			conn, dest := test.DialUDPSource(t, ca, "9004")
			reordered := ca == "unicast reordered"
			p := &test.StaticSourceParent{SkipEmpty: reordered}
			p.Initialize()
			defer p.Close()

			so := &rtp.Source{
				ReadTimeout: conf.Duration(10 * time.Second),
				Parent:      p,
			}

			done := make(chan struct{})
			defer func() { <-done }()

			ctx, ctxCancel := context.WithCancel(context.Background())
			defer ctxCancel()

			reloadConf := make(chan *conf.Path)

			go func() {
				so.Run(defs.StaticSourceRunParams{ //nolint:errcheck
					Context:        ctx,
					ResolvedSource: "udp+rtp://" + dest,
					Conf: &conf.Path{
						RTPSDP: "v=0\n" +
							"o=- 123456789 123456789 IN IP4 192.168.1.100\n" +
							"s=H264 Video Stream\n" +
							"c=IN IP4 192.168.1.100\n" +
							"t=0 0\n" +
							"m=video 5004 RTP/AVP 96\n" +
							"a=rtpmap:96 H264/90000\n" +
							"a=fmtp:96 profile-level-id=42e01e;packetization-mode=1\n",
					},
					ReloadConf: reloadConf,
				})
				close(done)
			}()

			// ReloadConf is serviced only after the socket is bound.
			select {
			case reloadConf <- nil:
			case <-done:
				t.Fatal("RTP source exited before binding the socket")
			case <-time.After(2 * time.Second):
				t.Fatal("RTP source did not start")
			}

			enc := &rtph264.Encoder{
				PayloadType:       96,
				PacketizationMode: 1,
			}
			nalu := []byte{5, 1}
			if reordered {
				enc.InitialSequenceNumber = new(uint16(65534))
				enc.PayloadMaxSize = 1000
				nalu = append([]byte{0x65}, bytes.Repeat([]byte{1, 2, 3}, 800)...)
			}
			err := enc.Init()
			require.NoError(t, err)

			pkts, err := enc.Encode([][]byte{nalu})
			require.NoError(t, err)
			order := []int{0}
			if reordered {
				// Hold the final fragment and its duplicate until 65535 arrives.
				require.Len(t, pkts, 3)
				order = []int{0, 2, 2, 1}
			}

			for _, index := range order {
				var buf []byte
				buf, err = pkts[index].Marshal()
				require.NoError(t, err)

				_, err = conn.Write(buf)
				require.NoError(t, err)
			}

			select {
			case u := <-p.Unit:
				require.Equal(t, unit.PayloadH264{nalu}, u.Payload)
			case <-time.After(2 * time.Second):
				t.Fatal("no complete H.264 access unit")
			}

			require.Equal(t, defs.StaticSourceInfo{}, so.Info())
		})
	}
}

func TestSourceUnixSocket(t *testing.T) {
	for _, ca := range []string{
		"relative",
		"absolute",
	} {
		t.Run(ca, func(t *testing.T) {
			var pa string
			if ca == "relative" {
				pa = "test_rtp.sock"
			} else {
				// Leave room for the macOS temporary directory in sockaddr_un.
				pa = filepath.Join(t.TempDir(), "rtp.sock")
			}

			func() {
				p := &test.StaticSourceParent{}
				p.Initialize()
				defer p.Close()

				so := &rtp.Source{
					ReadTimeout: conf.Duration(10 * time.Second),
					Parent:      p,
				}

				done := make(chan struct{})
				defer func() { <-done }()

				ctx, ctxCancel := context.WithCancel(context.Background())
				defer ctxCancel()

				go func() {
					so.Run(defs.StaticSourceRunParams{ //nolint:errcheck
						Context:        ctx,
						ResolvedSource: "unix+rtp://" + pa,
						Conf: &conf.Path{
							RTPSDP: "v=0\n" +
								"o=- 123456789 123456789 IN IP4 192.168.1.100\n" +
								"s=H264 Video Stream\n" +
								"c=IN IP4 192.168.1.100\n" +
								"t=0 0\n" +
								"m=video 5004 RTP/AVP 96\n" +
								"a=rtpmap:96 H264/90000\n" +
								"a=fmtp:96 profile-level-id=42e01e;packetization-mode=1\n",
						},
					})
					close(done)
				}()

				time.Sleep(50 * time.Millisecond)

				_, err := os.Stat(pa)
				require.NoError(t, err)

				conn, err := net.Dial("unix", pa)
				require.NoError(t, err)
				defer conn.Close()

				enc := &rtph264.Encoder{
					PayloadType:       96,
					PacketizationMode: 1,
				}
				err = enc.Init()
				require.NoError(t, err)

				pkts, err := enc.Encode([][]byte{
					{5, 1},
				})
				require.NoError(t, err)

				for _, pkt := range pkts {
					var buf []byte
					buf, err = pkt.Marshal()
					require.NoError(t, err)

					_, err = conn.Write(buf)
					require.NoError(t, err)
				}

				<-p.Unit
			}()

			_, err := os.Stat(pa)
			require.Error(t, err)
		})
	}
}
