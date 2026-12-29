//go:build gb35114

package main

import (
	"bytes"
	"crypto/cipher"
	"encoding/hex"
	"testing"

	"github.com/emmansun/gmsm/sm3"
	"github.com/emmansun/gmsm/sm4"
	"github.com/mickeyzzc/gb28181-go/psmux"
)

// Synthetic headers and payloads only. No codec or device is implied.
func samplePS(codec string, es []byte) []byte {
	m := psmux.New()
	m.SetVideoCodec(codec)
	m.SetAudioCodec("g711a")
	return m.WriteAU(es, 90000, true)
}

func TestProbePS(t *testing.T) {
	// Split a start code across the muxer's 60,000-byte PES boundary.
	es := []byte{0, 0, 0, 1, 0xe4, 0x80, 0, 0, 1, 0x94, 0x80, 0, 0, 1, 0xcb}
	es = append(es, bytes.Repeat([]byte{0x33}, 59998-len(es))...)
	es = append(es, 0, 0, 1, 0xa8, 0x80)
	m := psmux.New()
	m.SetVideoCodec("svac")
	m.SetAudioCodec("g711a")
	ps := m.WriteAU(es, 90000, true)
	ps = append(ps, m.WriteAudio([]byte{0, 0, 1, 0xcb, 0x80}, 90000)...)
	ps = append(ps, m.WriteAU([]byte{0, 0, 1, 0x84, 0x80}, 93600, false)...)
	ps = append(ps, 0, 0, 1, 0xb9)
	r, err := probe(bytes.NewReader(ps), options{format: "ps"})
	want := report{NALUnits: 5, SecurityParameters: 1, Extensions: 1, VideoSlices: 2,
		EncryptedSlices: 1, MarkedSlices: 1, AuthenticationData: 1}
	if err != nil || r != want {
		t.Fatalf("unexpected PS report: %+v, %v", r, err)
	}
}

func TestProbeOrdering(t *testing.T) {
	es := []byte{0, 0, 1, 0xcb, 0x80, 0, 0, 1, 0xa8, 0x80, 0, 0, 1, 0xe4, 0x80, 0, 0, 1, 0x87, 0x80}
	r, err := probe(bytes.NewReader(es), options{format: "es"})
	if err != nil || r.EncryptedBeforeParameters != 1 || r.AuthDataBeforeParameters != 1 ||
		r.EncryptedSlices != 2 || r.MarkedSlices != 2 || r.MediaVerified {
		t.Fatalf("unexpected ES report: %+v, %v", r, err)
	}
}

func TestRejectInvalidSample(t *testing.T) {
	es := []byte{0, 0, 1, 0xc8, 0x80}
	ps := samplePS("svac", es)
	pes := bytes.Index(ps, []byte{0, 0, 1, 0xe0})
	psm := bytes.Index(ps, []byte{0, 0, 1, 0xbc})
	if pes < 0 || psm < 0 {
		t.Fatal("test muxer did not produce video PES and PSM")
	}
	changed := func(i int, value byte) []byte {
		b := bytes.Clone(ps)
		b[i] = value
		return b
	}
	for name, b := range map[string][]byte{
		"H264": samplePS("h264", es), "H265": samplePS("h265", es),
		"missing map":    append(bytes.Clone(ps[:psm]), ps[pes:]...),
		"wrong video ID": changed(pes+3, 0xe1), "PES length": changed(pes+5, 0),
		"scrambled PES": changed(pes+6, 0xb0), "optional header": changed(pes+8, 0xff),
		"program descriptors": changed(psm+8, 0xff), "stream descriptors": changed(psm+14, 0xff),
		"changed codec": append(bytes.Clone(ps), samplePS("h264", es)...),
	} {
		if _, err := probe(bytes.NewReader(b), options{format: "ps"}); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
	for i := range ps {
		if _, err := probe(bytes.NewReader(ps[:i]), options{format: "ps"}); err == nil {
			t.Fatalf("accepted truncated PS of length %d", i)
		}
	}
	for _, b := range [][]byte{
		{}, {1, 0, 0, 1, 0xc8, 0x80}, {0, 0, 1, 0x67, 0x80}, {0, 0, 1, 0xc8},
		{0, 0, 1, 0xa8, 0x80}, {0, 0, 1, 0x84, 0x80, 0, 0, 1},
		{0, 0, 1, 0x84, 0, 0, 3}, {0, 0, 1, 0x84, 0, 0, 3, 4}, {0, 0, 1, 0x84, 0, 0, 2},
	} {
		if _, err := probe(bytes.NewReader(b), options{format: "es"}); err == nil {
			t.Errorf("accepted malformed byte stream %x", b)
		}
	}
	if _, err := inspect(es, &verifier{digest: sm3.New()}, ""); err == nil {
		t.Fatal("accepted an unmarked slice for detached verification")
	}
	if _, err := readLimited(bytes.NewReader(es), int64(len(es)-1)); err == nil {
		t.Fatal("accepted an oversized sample")
	}
}

func TestSM4OFBVector(t *testing.T) {
	// Public synthetic inputs. OpenSSL enc -sm4-ofb -nosalt -nopad with
	// key 00..0f and IV 10..1f, including a partial final block.
	want := []byte("offline SVAC 2.0 sample for GB 35114")
	b, err := hex.DecodeString("c85e37c62a2f8c48944b99e080fa674cea723862de83c32c933f1bab47cf18a84edd0c72")
	if err != nil {
		t.Fatal(err)
	}
	var material [32]byte
	for i := range material {
		material[i] = byte(i)
	}
	block, err := sm4.NewCipher(material[:16])
	if err != nil {
		t.Fatal(err)
	}
	// OFB is specified by GB 35114 C.6.5. Only exercise this test vector.
	cipher.NewOFB(block, material[16:]).XORKeyStream(b, b)
	if !bytes.Equal(b, want) {
		t.Fatal("SM4-OFB vector differs from OpenSSL")
	}
}

func FuzzProbe(f *testing.F) {
	es := []byte{0, 0, 1, 0xcb, 0, 0, 3, 1, 0x80}
	f.Add(es)
	f.Add(samplePS("svac", es))
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) > 1<<16 {
			t.Skip()
		}
		for _, format := range []string{"ps", "es"} {
			r, err := probe(bytes.NewReader(b), options{format: format})
			if err == nil && (r.VideoSlices == 0 || r.MediaVerified || r.DetachedSignatureMatched) {
				t.Fatalf("unexpected probe result: %+v", r)
			}
		}
	})
}
