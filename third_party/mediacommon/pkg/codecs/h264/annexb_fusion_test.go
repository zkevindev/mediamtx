package h264

import (
	"bytes"
	"testing"
)

func TestFusionAnnexBReuse(t *testing.T) {
	scratch := make([]byte, 64)
	au := AnnexB{{0x09, 240}, {0x41, 0, 0, 3, 1}}
	want := []byte{0, 0, 0, 1, 9, 240, 0, 0, 0, 1, 0x41, 0, 0, 3, 1}
	for _, size := range []int{0, len(want) - 1, len(want), 64} {
		got := au.MarshalReuse(scratch[:0:size])
		if !bytes.Equal(got, want) || (&got[0] == &scratch[0]) != (size >= len(want)) {
			t.Fatalf("size %d: %x", size, got)
		}
	}
}
