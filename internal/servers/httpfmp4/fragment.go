package httpfmp4

import (
	"encoding/binary"
	"slices"
	"sync"

	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"
)

var fragmentPool = sync.Pool{New: func() any { return new([]byte) }}

func box(dst []byte, name string, size uint32) []byte {
	dst = binary.BigEndian.AppendUint32(dst, size)
	return append(dst, name...)
}

// appendFragment implements only this muxer's fixed layout (one video
// and/or one audio track). Keep it byte-identical to fmp4.Part.Marshal.
// Init segments still use the codec-aware library writer.
func appendFragment(dst []byte, part fmp4.Part, payloadSize int) []byte {
	const (
		sampleFlags       = 0x400
		compositionOffset = 0x800
		nonSync           = 1 << 16
	)
	// moof + mfhd + mdat, then traf/tfhd/tfdt/trun and up to four fields per sample.
	size := 32 + payloadSize
	for _, t := range part.Tracks {
		size += 64 + 16*len(t.Samples)
	}
	dst = slices.Grow(dst[:0], size)
	be := binary.BigEndian
	dst = box(dst, "moof", 0)
	dst = box(dst, "mfhd", 16)
	dst = be.AppendUint32(dst, 0)
	dst = be.AppendUint32(dst, part.SequenceNumber)
	var offsets [2]int
	for i, t := range part.Tracks {
		start := len(dst)
		dst = box(dst, "traf", 0)
		dst = box(dst, "tfhd", 16)
		dst = be.AppendUint32(dst, 0x20000) // default-base-is-moof
		dst = be.AppendUint32(dst, uint32(t.ID))
		dst = box(dst, "tfdt", 20)
		dst = be.AppendUint32(dst, 1<<24) // version 1, 64-bit decode time
		dst = be.AppendUint64(dst, t.BaseTime)

		flags := uint32(1<<24 | 0x301) // version 1, data offset, duration and size
		for _, s := range t.Samples {
			if s.IsNonSyncSample {
				flags |= sampleFlags
			}
			if s.PTSOffset != 0 {
				flags |= compositionOffset
			}
		}
		trun := len(dst)
		dst = box(dst, "trun", 0)
		dst = be.AppendUint32(dst, flags)
		dst = be.AppendUint32(dst, uint32(len(t.Samples)))
		offsets[i] = len(dst)
		dst = be.AppendUint32(dst, 0)
		for _, s := range t.Samples {
			dst = be.AppendUint32(dst, s.Duration)
			dst = be.AppendUint32(dst, uint32(len(s.Payload)))
			if flags&sampleFlags != 0 {
				var sample uint32
				if s.IsNonSyncSample {
					sample = nonSync
				}
				dst = be.AppendUint32(dst, sample)
			}
			if flags&compositionOffset != 0 {
				dst = be.AppendUint32(dst, uint32(s.PTSOffset))
			}
		}
		be.PutUint32(dst[trun:], uint32(len(dst)-trun))
		be.PutUint32(dst[start:], uint32(len(dst)-start))
	}
	be.PutUint32(dst, uint32(len(dst)))
	dst = box(dst, "mdat", uint32(8+payloadSize))
	for i, t := range part.Tracks {
		be.PutUint32(dst[offsets[i]:], uint32(len(dst)))
		for _, s := range t.Samples {
			dst = append(dst, s.Payload...)
		}
	}
	return dst
}
