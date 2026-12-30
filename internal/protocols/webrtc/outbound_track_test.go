package webrtc

import (
	"testing"

	"github.com/pion/webrtc/v4"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/test"
)

func TestPeerConnectionOutboundRTX(t *testing.T) {
	for _, tc := range []struct {
		name string
		rtx  bool
	}{
		{"offered", true},
		{"plain", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			caps := webrtc.RTPCodecCapability{
				MimeType: webrtc.MimeTypeH264, ClockRate: 90000,
				SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f",
			}
			var engine webrtc.MediaEngine
			err := engine.RegisterCodec(webrtc.RTPCodecParameters{
				RTPCodecCapability: caps,
				PayloadType:        106,
			}, webrtc.RTPCodecTypeVideo)
			require.NoError(t, err)
			if tc.rtx {
				err = engine.RegisterCodec(webrtc.RTPCodecParameters{
					MimeType: webrtc.MimeTypeRTX, ClockRate: 90000, SDPFmtpLine: "apt=106", PayloadType: 107,
				}, webrtc.RTPCodecTypeVideo)
				require.NoError(t, err)
			}

			reader, err := webrtc.NewAPI(webrtc.WithMediaEngine(&engine)).NewPeerConnection(webrtc.Configuration{})
			require.NoError(t, err)
			defer reader.Close() //nolint:errcheck
			_, err = reader.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{
				Direction: webrtc.RTPTransceiverDirectionRecvonly,
			})
			require.NoError(t, err)
			offer, err := reader.CreateOffer(nil)
			require.NoError(t, err)
			require.NoError(t, reader.SetLocalDescription(offer))

			publisher := &PeerConnection{
				LocalRandomUDP:    true,
				IPsFromInterfaces: true,
				Publish:           true,
				OutboundTracks:    []*OutboundTrack{{Caps: caps}},
				Log:               test.NilLogger,
			}
			require.NoError(t, publisher.Start())
			defer publisher.Close()
			answer, err := publisher.CreateFullAnswer(&offer, false)
			require.NoError(t, err)
			require.Contains(t, answer.SDP, "a=rtpmap:106 H264/90000")
			if tc.rtx {
				require.Contains(t, answer.SDP, "a=rtpmap:107 rtx/90000")
				require.Contains(t, answer.SDP, "a=fmtp:107 apt=106")
				require.Contains(t, answer.SDP, "a=ssrc-group:FID ")
			} else {
				require.NotContains(t, answer.SDP, "rtx/90000")
				require.NotContains(t, answer.SDP, "a=ssrc-group:FID ")
			}
			require.NoError(t, reader.SetRemoteDescription(*answer))
		})
	}
}
