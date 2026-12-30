package mpegts

import (
	"bytes"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mpegts/codecs"
	"testing"
)

func TestFusionVideoScratch(t *testing.T) {
	for _, hevc := range []bool{false, true} {
		write := func(cold bool) []byte {
			var wire bytes.Buffer
			track := &Track{Codec: &codecs.H264{}}
			if hevc {
				track.Codec = &codecs.H265{}
			}
			w := Writer{W: &wire, Tracks: []*Track{track}}
			if err := w.Initialize(); err != nil {
				t.Fatal(err)
			}
			for i, size := range []int{17000, 300, 65536, 12000, 1024} {
				if cold {
					w.videoScratch = nil
				}
				payload := bytes.Repeat([]byte{byte(i + 4)}, size)
				ts := int64(90000 + 3600*i)
				var err error
				if hevc {
					payload[0], payload[1] = 2, 1
					if i == 0 {
						payload[0] = 0x26
					}
					err = w.WriteH265(track, ts, ts, [][]byte{payload})
				} else {
					payload[0] = 0x41
					if i == 0 {
						payload[0] = 0x65
					}
					err = w.WriteH264(track, ts, ts, [][]byte{payload})
				}
				if err != nil {
					t.Fatal(err)
				}
				if cap(w.videoScratch) > 32<<10 {
					t.Fatal("oversized retained buffer")
				}
			}
			return wire.Bytes()
		}
		if !bytes.Equal(write(false), write(true)) {
			t.Fatalf("mux changed, hevc=%v", hevc)
		}
	}
}
