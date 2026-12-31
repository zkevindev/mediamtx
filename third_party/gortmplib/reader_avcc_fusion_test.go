package gortmplib

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/bluenviron/gortmplib/pkg/message"
)

func TestFusionReaderAVCC(t *testing.T) {
	for _, codec := range []string{"h264", "h265"} {
		t.Run(codec, func(t *testing.T) {
			track := &Track{}
			r := &Reader{
				videoTracks:          map[uint8]*Track{0: track},
				onVideoData:          make(map[uint8]func(message.Message) error),
				onVideoDataFinalizer: make(map[uint8]func()),
			}
			var views [][]byte
			var units [][][]byte
			cb := func(pts, dts time.Duration, au [][]byte, view []byte) {
				require.Equal(t, time.Second, pts)
				require.Equal(t, time.Second, dts)
				units = append(units, au)
				views = append(views, view)
			}
			data := []byte{0, 0, 0, 3, 0x41, 1, 2}
			if codec == "h264" {
				r.OnDataH264WithAVCC(track, cb)
			} else {
				data[4] = 2
				r.OnDataH265WithAVCC(track, cb)
			}
			apply := r.onVideoData[0]
			require.NoError(t, apply(&message.Video{PacketType: message.VideoPacketTypeAU, DTS: time.Second, AU: data}))
			require.NoError(t, apply(&message.VideoExFramesX{DTS: time.Second, Payload: data}))
			require.NoError(t, apply(&message.VideoExCodedFrames{DTS: time.Second, Payload: data}))
			require.Len(t, views, 3)
			for i, v := range views {
				require.Same(t, &data[0], &v[0])
				require.Same(t, &data[4], &units[i][0][0])
			}
			require.Error(t, apply(&message.VideoExFramesX{Payload: data[:5]}))
			if codec == "h264" {
				sei := []byte{0, 0, 0, 2, 6, 0x80}
				require.NoError(t, apply(&message.VideoExFramesX{DTS: time.Second, Payload: sei}))
				require.Len(t, views, 3)
				require.NoError(t, apply(&message.VideoExFramesX{DTS: time.Second, Payload: data}))
				require.Nil(t, views[3])
				require.Equal(t, [][]byte{sei[4:], data[4:]}, units[3])
				require.NoError(t, apply(&message.VideoExFramesX{DTS: time.Second, Payload: sei}))
				r.onVideoDataFinalizer[0]()
				require.Nil(t, views[4])
				require.Equal(t, [][]byte{sei[4:]}, units[4])
			}
		})
	}
}
