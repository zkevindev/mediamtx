package rtsp_test

import (
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph264"
	"github.com/pion/rtp"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/auth"
	"github.com/bluenviron/mediamtx/internal/conf"
	"github.com/bluenviron/mediamtx/internal/defs"
	"github.com/bluenviron/mediamtx/internal/servers/rtsp"
	"github.com/bluenviron/mediamtx/internal/stream"
	"github.com/bluenviron/mediamtx/internal/test"
	"github.com/bluenviron/mediamtx/internal/unit"
)

func TestGOPCacheRead(t *testing.T) {
	video := test.UniqueMediaH264()
	st := &stream.Stream{
		OrigDesc:       &description.Session{Medias: []*description.Media{video}},
		WriteQueueSize: 8, UDPMaxPayloadSize: 1462, Parent: test.NilLogger,
	}
	require.NoError(t, st.Initialize())
	defer st.Close()
	st.ConfigureGOPCache(&conf.Path{
		GOPCache: true, GOPCacheMaxDuration: conf.Duration(10 * time.Second), GOPCacheMaxSize: 1 << 20,
	})
	ss := &stream.SubStream{Stream: st, UseRTPPackets: true}
	require.NoError(t, ss.Initialize())

	// Fragmented IDRs, a sequence number wrap and a timestamp wrap. Replay
	// must work without another packet arriving after PLAY.
	enc := &rtph264.Encoder{
		PayloadType: 96, PacketizationMode: 1,
		PayloadMaxSize: 256, InitialSequenceNumber: new(uint16(65530)),
	}
	require.NoError(t, enc.Init())
	write := func(n int) {
		t.Helper()
		frame := []byte{0x41, byte(n)}
		if n%50 == 0 {
			frame = append([]byte{0x65, byte(n)}, make([]byte, 3000)...)
		}
		pkts, err := enc.Encode([][]byte{frame})
		require.NoError(t, err)
		for _, p := range pkts {
			p.Timestamp = 0xffff0000 + uint32(n*3600)
			ss.WriteUnit(video, test.FormatH264, &unit.Unit{
				PTS: int64(n * 3600), NTP: time.Unix(0, int64(n)*40000000), RTPPackets: []*rtp.Packet{p},
			})
		}
	}
	for n := range 86 {
		write(n)
	}
	require.Zero(t, st.InboundFramesInError())

	pm := &test.PathManager{
		DescribeImpl: func(defs.PathDescribeReq) (*defs.PathDescribeRes, error) {
			return &defs.PathDescribeRes{Path: &dummyPath{}, Stream: st}, nil
		},
		AddReaderImpl: func(defs.PathAddReaderReq) (*defs.PathAddReaderRes, error) {
			return &defs.PathAddReaderRes{Path: &dummyPath{}, Stream: st, AuthRes: &auth.Result{}}, nil
		},
	}
	srv := &rtsp.Server{
		Address: "127.0.0.1:8557", WriteQueueSize: 8, Transports: conf.RTSPTransports{gortsplib.ProtocolTCP: {}},
		ReadTimeout: conf.Duration(5 * time.Second), WriteTimeout: conf.Duration(5 * time.Second),
		PathManager: pm, Parent: test.NilLogger,
	}
	require.NoError(t, srv.Initialize())
	defer srv.Close()

	u, err := base.ParseURL("rtsp://127.0.0.1:8557/teststream?fastsend=3")
	require.NoError(t, err)
	cl := &gortsplib.Client{Scheme: u.Scheme, Host: u.Host}
	require.NoError(t, cl.Start())
	defer cl.Close()
	desc, _, err := cl.Describe(u)
	require.NoError(t, err)
	require.NoError(t, cl.SetupAll(desc.BaseURL, desc.Medias))
	recv := make(chan *rtp.Packet, 128)
	cl.OnPacketRTPAny(func(_ *description.Media, _ format.Format, p *rtp.Packet) { recv <- p })
	_, err = cl.Play(nil)
	require.NoError(t, err)

	dec := &rtph264.Decoder{PacketizationMode: 1}
	require.NoError(t, dec.Init())
	var seq uint16
	for n := range 87 {
		if n == 86 {
			write(n)
		}
		for {
			select {
			case p := <-recv:
				if n != 0 || seq != 0 {
					require.Equal(t, seq, p.SequenceNumber)
				}
				seq = p.SequenceNumber + 1
				require.Equal(t, uint32(0xffff0000)+uint32(n*3600), p.Timestamp)
				au, _, decodeErr := dec.Decode2(p)
				if !p.Marker {
					require.ErrorIs(t, decodeErr, rtph264.ErrMorePacketsNeeded)
					continue
				}
				require.NoError(t, decodeErr)
				require.Equal(t, byte(n), au[len(au)-1][1])
				if n%50 == 0 {
					require.Len(t, au[len(au)-1], 3002)
				}
			case <-time.After(3 * time.Second):
				t.Fatalf("missing frame %d", n)
			}
			break
		}
	}
}
