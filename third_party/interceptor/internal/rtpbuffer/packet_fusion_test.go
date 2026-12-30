package rtpbuffer

import (
	"bytes"
	"io"
	"testing"
	"time"

	"github.com/pion/rtp"
)

func TestFusionPacketBuckets(t *testing.T) {
	f := NewPacketFactoryCopy()
	for _, rtx := range []bool{false, true} {
		for _, n := range []int{0, 510, 511, 512, 513, 1198, 1199, 1200, 1201, 1458, 1459, 1460, 1461} {
			h := &rtp.Header{SequenceNumber: 0xabcd, SSRC: 1, PayloadType: 96}
			if err := h.SetExtension(1, []byte{5}); err != nil {
				t.Fatal(err)
			}
			var src []byte
			if n != 0 {
				src = bytes.Repeat([]byte{42}, n)
			}
			want := bytes.Clone(src)
			wantSSRC, wantPT := h.SSRC, h.PayloadType
			var ssrc uint32
			var pt uint8
			if rtx {
				ssrc, pt = 2, 97
				wantSSRC, wantPT = ssrc, pt
				want = append([]byte{0xab, 0xcd}, want...)
			}
			p, err := f.NewPacket(h, src, ssrc, pt)
			if n > maxPayloadLen {
				if err != io.ErrShortBuffer || p != nil {
					t.Fatal("oversize accepted")
				}
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			clear(src)
			h.GetExtension(1)[0] = 8
			if !bytes.Equal(p.Payload(), want) || p.Header().GetExtension(1)[0] != 5 || p.Header().SSRC != wantSSRC || p.Header().PayloadType != wantPT {
				t.Fatalf("invalid copy for size %d RTX %t", n, rtx)
			}
			if want != nil {
				size := 512
				if len(want) > 512 {
					size = 1200
				}
				if len(want) > 1200 {
					size = maxPayloadLen + 2
				}
				if cap(p.Payload()) != size {
					t.Fatalf("unexpected capacity %d for %d", cap(p.Payload()), len(want))
				}
			}
			p.Release()
		}
	}
}

func TestFusionRetainAcrossWrap(t *testing.T) {
	f := NewPacketFactoryCopy()
	b, err := NewRTPBuffer(1024)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Clear()
	first := uint16(65530)
	add := func(i int) {
		p, e := f.NewPacket(&rtp.Header{SequenceNumber: first + uint16(i)}, []byte{byte(i)}, 0, 0)
		if e != nil {
			t.Fatal(e)
		}
		b.Add(p)
	}
	for i := 0; i < 1024; i++ {
		add(i)
	}
	p := b.Get(first)
	if p == nil {
		t.Fatal("lost oldest packet in window")
	}
	defer p.Release()
	add(1024)
	add(1025)
	if b.Get(first) != nil || p.Header().SequenceNumber != first || !bytes.Equal(p.Payload(), []byte{0}) {
		t.Fatal("invalid retained packet after eviction")
	}
}

func TestFusionRepeatedResends(t *testing.T) {
	var p RetainablePacket
	now := time.Unix(123, 0)
	for _, ms := range []int{0, 5, 50, 100, 200, 200} {
		next := now.Add(time.Duration(ms) * time.Millisecond)
		if ms != 0 && p.BeginResend(next.Add(-1), 5*time.Millisecond) {
			t.Fatal("early retry", ms)
		}
		if !p.BeginResend(next, 5*time.Millisecond) {
			t.Fatal("retry blocked", ms)
		}
		p.EndResend(next, false)
		if !p.BeginResend(next, 5*time.Millisecond) {
			t.Fatal("failed write counted")
		}
		p.EndResend(next, true)
		now = next
	}
	if p.BeginResend(now.Add(300*time.Millisecond), time.Second) {
		t.Fatal("RTT shortened")
	}
}
