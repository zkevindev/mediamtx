package rtph264

import (
	"bytes"
	"testing"
)

func TestFusionBorrowedPackets(t *testing.T) {
	seq, ssrc := uint16(65530), uint32(1234)
	reference := Encoder{PayloadType: 96, PayloadMaxSize: 1188, InitialSequenceNumber: &seq, SSRC: &ssrc, PacketizationMode: 1}
	borrowed := reference
	if err := reference.Init(); err != nil {
		t.Fatal(err)
	}
	if err := borrowed.Init(); err != nil {
		t.Fatal(err)
	}
	var first *byte
	for i, n := range []int{16000, 9000, 1187, 1188, 1189, 32768, 97000, 13000, 2000} {
		au := [][]byte{bytes.Repeat([]byte{byte(i + 1)}, n)}
		au[0][0] = 0x41
		if i == 8 {
			au = append([][]byte{{1, 2, 3}, {4, 5, 6}}, au...)
		}
		want, err := reference.Encode(au)
		if err != nil {
			t.Fatal(err)
		}
		got, err := borrowed.EncodeBorrowed(au)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != len(want) {
			t.Fatal("packet count mismatch")
		}
		if i == 0 {
			first = &got[0].Payload[0]
		}
		if i == 1 && first != &got[0].Payload[0] {
			t.Fatal("buffer not reused")
		}
		for j, p := range got {
			a, e := p.Marshal()
			if e != nil {
				t.Fatal(e)
			}
			b, e := want[j].Marshal()
			if e != nil {
				t.Fatal(e)
			}
			if !bytes.Equal(a, b) {
				t.Fatalf("frame %d packet %d changed", i, j)
			}
			p.Timestamp = 111
			p.SSRC = 999
			if err = p.SetExtension(1, []byte{1}); err != nil {
				t.Fatal(err)
			}
		}
		if cap(borrowed.borrowedPackets) > 32 || cap(borrowed.borrowedData) > 32<<10 {
			t.Fatal("unbounded scratch")
		}
	}
}
