package rtph264

import (
	"testing"

	"github.com/pion/rtp"
	"github.com/stretchr/testify/require"
)

func TestFusionReleaseFragments(t *testing.T) {
	d := &Decoder{}
	require.NoError(t, d.Init())
	start := &rtp.Packet{Header: rtp.Header{SequenceNumber: 1}, Payload: []byte{0x5c, 0x81, 4, 5}}
	end := &rtp.Packet{Header: rtp.Header{SequenceNumber: 2, Marker: true}, Payload: []byte{0x5c, 0x41, 6, 7}}
	_, err := d.Decode(start)
	require.ErrorIs(t, err, ErrMorePacketsNeeded)
	au, err := d.Decode(end)
	require.NoError(t, err)
	require.Equal(t, [][]byte{{0x41, 4, 5, 6, 7}}, au)
	check := func() {
		t.Helper()
		require.Empty(t, d.fragments)
		for _, fragment := range d.fragments[:cap(d.fragments)] {
			require.Nil(t, fragment)
		}
	}
	check()
	_, err = d.Decode(start)
	require.ErrorIs(t, err, ErrMorePacketsNeeded)
	end.SequenceNumber++
	_, err = d.Decode(end)
	require.Error(t, err)
	check()
}

func TestFusionAVCC(t *testing.T) {
	d := &Decoder{}
	require.NoError(t, d.Init())
	start := &rtp.Packet{Header: rtp.Header{SequenceNumber: 1}, Payload: []byte{0x5c, 0x81, 4, 5}}
	end := &rtp.Packet{Header: rtp.Header{SequenceNumber: 2, Marker: true}, Payload: []byte{0x5c, 0x41, 6, 7}}
	_, _, view, err := d.DecodeWithAVCC(start)
	require.ErrorIs(t, err, ErrMorePacketsNeeded)
	require.Nil(t, view)
	au, _, view, err := d.DecodeWithAVCC(end)
	require.NoError(t, err)
	require.Equal(t, []byte{0, 0, 0, 5, 0x41, 4, 5, 6, 7}, view)
	require.Same(t, &au[0][0], &view[4])

	// A missing marker can release an earlier AU when the next FU ends.
	// Even when lengths match, its data belongs to a different timestamp.
	prev := &rtp.Packet{Header: rtp.Header{Timestamp: 1}, Payload: []byte{0x41, 1, 2, 3, 4}}
	_, _, _, err = d.DecodeWithAVCC(prev)
	require.ErrorIs(t, err, ErrMorePacketsNeeded)
	start.Timestamp, end.Timestamp = 2, 2
	_, _, _, err = d.DecodeWithAVCC(start)
	require.ErrorIs(t, err, ErrMorePacketsNeeded)
	au, ts, other, err := d.DecodeWithAVCC(end)
	require.NoError(t, err)
	require.Equal(t, uint32(1), ts)
	require.Equal(t, [][]byte{prev.Payload}, au)
	require.Nil(t, other)
	require.Equal(t, []byte{0, 0, 0, 5, 0x41, 4, 5, 6, 7}, view)
}

func TestFusionFragmentedAnnexB(t *testing.T) {
	// A non-standard camera sends two NALUs inside one FU, with a
	// four-byte start code split across the two RTP packets.
	d := &Decoder{}
	require.NoError(t, d.Init())
	first := &rtp.Packet{Header: rtp.Header{SequenceNumber: 65535}, Payload: []byte{0x5c, 0x81, 1, 2, 0, 0}}
	last := &rtp.Packet{Header: rtp.Header{Marker: true}, Payload: []byte{0x5c, 0x41, 0, 1, 0x41, 3}}
	_, _, _, err := d.DecodeWithAVCC(first)
	require.ErrorIs(t, err, ErrMorePacketsNeeded)
	au, _, view, err := d.DecodeWithAVCC(last)
	require.NoError(t, err)
	require.Nil(t, view)
	require.Equal(t, [][]byte{{0x41, 1, 2}, {0x41, 3}}, au)

	// Reuse decoder scratch without changing a previously returned AU.
	first.Payload[0] = 0x7c
	_, _, _, err = d.DecodeWithAVCC(first)
	require.ErrorIs(t, err, ErrMorePacketsNeeded)
	next, _, _, err := d.DecodeWithAVCC(last)
	require.NoError(t, err)
	require.Equal(t, byte(0x61), next[0][0])
	require.Equal(t, byte(0x41), au[0][0])
}

func BenchmarkFusionDecodeFragments(b *testing.B) {
	d := &Decoder{}
	if err := d.Init(); err != nil {
		b.Fatal(err)
	}
	var packets [12]rtp.Packet
	for i := range packets {
		p := &packets[i]
		p.SequenceNumber = uint16(i)
		p.Payload = make([]byte, 1302)
		p.Payload[0], p.Payload[1] = 0x5c, 1
		for j := 2; j < len(p.Payload); j++ {
			p.Payload[j] = byte(j%250 + 2)
		}
	}
	packets[0].Payload[1] |= 0x80
	packets[11].Payload[1] |= 0x40
	packets[11].Marker = true
	b.ReportAllocs()
	for b.Loop() {
		for i := range packets {
			_, _, v, err := d.DecodeWithAVCC(&packets[i])
			if i < 11 && err != ErrMorePacketsNeeded || i == 11 && (err != nil || len(v) != 15605) {
				b.Fatalf("unexpected fragment %d: %v", i, err)
			}
		}
	}
}
