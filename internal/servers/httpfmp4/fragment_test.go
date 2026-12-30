package httpfmp4

import (
	"testing"

	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"
	"github.com/bluenviron/mediacommon/v2/pkg/seekablebuffer"
	"github.com/stretchr/testify/require"
)

func TestFragmentMatchesLibrary(t *testing.T) {
	var buf []byte
	for mask := range 16 {
		part := fmp4.Part{SequenceNumber: ^uint32(0) + uint32(mask)}
		size := 0
		for id := 1; id <= 2; id++ {
			if mask&(1<<(id-1)) == 0 {
				continue
			}
			tr := &fmp4.PartTrack{ID: id, BaseTime: 1<<40 + uint64(mask)}
			for i := range 8 {
				s := &fmp4.Sample{Duration: uint32(1024 + i), Payload: make([]byte, i*257)}
				if i > 0 {
					s.Payload[0] = byte(id + i)
				}
				s.IsNonSyncSample = mask&4 != 0 && i > 0
				if mask&8 != 0 {
					s.PTSOffset = int32(i-3) * 2000
				}
				size += len(s.Payload)
				tr.Samples = append(tr.Samples, s)
			}
			part.Tracks = append(part.Tracks, tr)
		}
		var ref seekablebuffer.Buffer
		require.NoError(t, part.Marshal(&ref))
		buf = appendFragment(buf, part, size)
		require.Equal(t, ref.Bytes(), buf, "mask %d", mask)
	}
}

func BenchmarkFragment(b *testing.B) {
	video, audio := &fmp4.PartTrack{ID: 1}, &fmp4.PartTrack{ID: 2}
	for i := range 4 {
		video.Samples = append(video.Samples, &fmp4.Sample{
			Duration: 3600, Payload: make([]byte, 15000), IsNonSyncSample: i != 0,
		})
	}
	for range 8 {
		audio.Samples = append(audio.Samples, &fmp4.Sample{Duration: 1024, Payload: make([]byte, 256)})
	}
	part := fmp4.Part{SequenceNumber: 1, Tracks: []*fmp4.PartTrack{video, audio}}
	b.Run("library", func(b *testing.B) {
		var dst seekablebuffer.Buffer
		for b.Loop() {
			dst.Reset()
			if err := part.Marshal(&dst); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("live", func(b *testing.B) {
		var dst []byte
		for b.Loop() {
			dst = appendFragment(dst, part, 62048)
		}
	})
}
