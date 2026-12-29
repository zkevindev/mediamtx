package webrtc_test

import (
	"testing"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/protocols/webrtc"
	"github.com/bluenviron/mediamtx/internal/stream"
	"github.com/bluenviron/mediamtx/internal/test"
)

func TestGB28181AudioSelection(t *testing.T) {
	aac := test.UniqueMediaMPEG4Audio()
	pcma := &description.Media{Type: description.MediaTypeAudio, Formats: []format.Format{
		&format.G711{PayloadTyp: 8, SampleRate: 8000, ChannelCount: 1},
	}}

	for _, ca := range []struct {
		name   string
		gb     bool
		medias []*description.Media
		want   []string
	}{
		{"ordinary source skips AAC", false, []*description.Media{test.MediaH264, aac}, []string{"video/H264"}},
		{"AAC fallback", true, []*description.Media{test.MediaH264, aac}, []string{"video/H264", "audio/opus"}},
		{"native audio preferred", true, []*description.Media{aac, pcma}, []string{"audio/PCMA"}},
	} {
		t.Run(ca.name, func(t *testing.T) {
			pc := &webrtc.PeerConnection{UDPMaxPayloadSize: 1462}
			r := &stream.Reader{CameraSource: ca.gb, Parent: test.NilLogger}
			require.NoError(t, webrtc.FromStream(&description.Session{Medias: ca.medias}, r, pc))
			require.Len(t, pc.OutboundTracks, len(ca.want))
			for i, mime := range ca.want {
				require.Equal(t, mime, pc.OutboundTracks[i].Caps.MimeType)
			}
		})
	}
}
