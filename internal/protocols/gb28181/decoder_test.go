package gb28181

import (
	"bytes"
	"encoding/binary"
	"slices"
	"testing"

	"github.com/pion/rtp"
	"github.com/stretchr/testify/require"
)

var testHeader = []byte{
	0, 0, 1, 0xba, 0x44, 0, 4, 0, 4, 1, 0, 0, 3, 0xfa, 0xff, 0xff,
	0, 0, 1, 0xbb, 0, 6, 0x80, 4, 0xe4, 4, 0xe1, 0x7f,
}

var testMap = []byte{
	0, 0, 1, 0xbc, 0, 22, 0xe0, 0xff, 0, 2, 0x40, 0, 0, 10,
	H265, 0xe1, 0, 2, 0x42, 0, PCMA, 0xc0, 0, 0, 0, 0, 0, 0,
}

func testPES(id byte, pts int64, payload []byte) []byte {
	b := []byte{0, 0, 1, id, 0, 0, 0x80, 0, 0}
	if pts >= 0 {
		b[7], b[8] = 0x80, 5
		b = append(b, 0x21|byte(pts>>29)&14, byte(pts>>22),
			byte(pts>>14)&0xfe|1, byte(pts>>7), byte(pts<<1)|1)
	}
	b = append(b, payload...)
	binary.BigEndian.PutUint16(b[4:], uint16(len(b)-6))
	return b
}

func TestDecoder(t *testing.T) {
	video := bytes.Repeat([]byte{0x26, 1}, 40000)
	audio := []byte{0, 0, 1, 0xba, 1, 2, 3}
	data := bytes.Join([][]byte{
		testHeader, testMap,
		testPES(0xe1, 1<<33-1234, video[:60000]),
		testPES(0xe1, -1, video[60000:]),
		testPES(0xc0, 1<<33-1000, audio),
		testPES(0xc0, 800, audio),
		testHeader, testPES(0xe1, 2000, video[:10]),
	}, nil)
	var d Decoder
	var packs []Pack
	seq := uint16(65530)
	for pos := 0; pos < len(data); {
		size := min(1199, len(data)-pos)
		if pos < 100 {
			size = 1 // split every PS, PSM and PES header field
		}
		buf := bytes.Clone(data[pos : pos+size])
		pos += size
		out, err := d.Decode(&rtp.Packet{
			SequenceNumber: seq, Marker: pos == len(data),
			Payload: buf,
		})
		require.NoError(t, err)
		clear(buf)
		packs = append(packs, out...)
		seq++
	}
	require.Equal(t, []Pack{
		{
			VideoType: H265, AudioType: PCMA, Video: Frame{PTS: 1<<33 - 1234, Data: video},
			Audio: []Frame{{PTS: 1<<33 - 1000, Data: audio}, {PTS: 1<<33 + 800, Data: audio}},
		},
		{VideoType: H265, AudioType: PCMA, Video: Frame{PTS: 1<<33 + 2000, Data: video[:10]}},
	}, packs)
}

func TestDecoderDiscontinuityOrder(t *testing.T) {
	var d Decoder
	data := bytes.Join([][]byte{testHeader, testMap, testPES(0xe1, 0, []byte{1})}, nil)
	packs, err := d.Decode(&rtp.Packet{
		Marker: true, Payload: bytes.Join([][]byte{data, testHeader, {1, 2, 3, 4}, data}, nil),
	})
	require.ErrorContains(t, err, "invalid PS start code")
	require.Len(t, packs, 2)
	require.False(t, packs[0].Discontinuity)
	require.True(t, packs[1].Discontinuity)
	require.False(t, d.Discontinuity())

	packs, err = d.Decode(&rtp.Packet{
		SequenceNumber: 1, Marker: true, Payload: bytes.Join([][]byte{data, testHeader, {0, 0, 1}}, nil),
	})
	require.ErrorContains(t, err, "truncated PS pack")
	require.Len(t, packs, 1)
	require.False(t, packs[0].Discontinuity)
	require.True(t, d.Discontinuity())

	packs, err = d.Decode(&rtp.Packet{SequenceNumber: 2, Marker: true, Payload: data})
	require.NoError(t, err)
	require.Len(t, packs, 1)
	require.True(t, packs[0].Discontinuity)
	require.False(t, d.Discontinuity())
}

func TestDecoderAudioPESAfterMarker(t *testing.T) {
	var d Decoder
	decode := func(seq uint16, marker bool, data []byte) []Pack {
		t.Helper()
		packs, err := d.Decode(&rtp.Packet{
			SequenceNumber: seq, Marker: marker,
			Payload: data,
		})
		require.NoError(t, err)
		return packs
	}
	first := bytes.Join([][]byte{testHeader, testMap, testPES(0xe1, 0, []byte{1})}, nil)
	require.Len(t, decode(1, true, first), 1)

	audio := testPES(0xc0, 9000, []byte{2, 3})
	require.Empty(t, decode(2, false, audio[:2]))
	require.Equal(t, []Pack{{
		VideoType: H265, AudioType: PCMA, Audio: []Frame{{PTS: 9000, Data: []byte{2, 3}}},
	}}, decode(3, true, audio[2:]))
	require.Len(t, decode(4, true, audio), 1)
}

func TestDecoderRecovery(t *testing.T) {
	var d Decoder
	data := bytes.Join([][]byte{testHeader, testMap, testPES(0xe1, -1, []byte{1, 2, 3})}, nil)
	decode := func(seq uint16, ts uint32, marker bool, payload []byte) ([]Pack, error) {
		return d.Decode(&rtp.Packet{
			SequenceNumber: seq, Timestamp: ts, Marker: marker,
			Payload: payload,
		})
	}

	packs, err := decode(1, 0, false, data[:len(data)-1])
	require.NoError(t, err)
	require.Empty(t, packs)
	packs, err = decode(3, 1<<32-30, true, append([]byte{4}, data...))
	require.Error(t, err)
	require.Len(t, packs, 1)
	require.Equal(t, int64(1<<32-30), packs[0].Video.PTS)

	packs, err = decode(4, 10, true, data)
	require.NoError(t, err)
	require.Equal(t, int64(1<<32+10), packs[0].Video.PTS)

	for i, bad := range [][]byte{
		{0, 0, 1, 0xbc, 0, 1, 0},
		{0, 0, 1, 0xe1, 0, 4, 0x80, 0x80, 0, 1},
		{0, 0, 1, 0xe1, 0xff, 0xff, 1},
		{1, 2, 3, 4},
	} {
		packs, err = decode(uint16(5+i), 100, true, bytes.Join([][]byte{testHeader, bad}, nil))
		require.Error(t, err)
		require.Empty(t, packs)
	}
	packs, err = decode(9, 200, true, data)
	require.NoError(t, err)
	require.Len(t, packs, 1)
}

func FuzzDecoder(f *testing.F) {
	f.Add(bytes.Join([][]byte{testHeader, testMap, testPES(0xc0, 1234, []byte{5})}, nil))
	f.Fuzz(func(_ *testing.T, data []byte) {
		var d Decoder
		for i := 0; i < len(data); i += 1200 {
			end := min(i+1200, len(data))
			_, _ = d.Decode(&rtp.Packet{
				SequenceNumber: uint16(i / 1200), Marker: end == len(data),
				Payload: data[i:end],
			})
		}
	})
}

func TestDecoderMissingMap(t *testing.T) {
	for _, ca := range []struct {
		typ byte
		sps []byte
	}{{H264, []byte{ // 1920x1080 baseline
		0x67, 0x42, 0xc0, 0x28, 0xd9, 0x00, 0x78, 0x02,
		0x27, 0xe5, 0x84, 0x00, 0x00, 0x03, 0x00, 0x04,
		0x00, 0x00, 0x03, 0x00, 0xf0, 0x3c, 0x60, 0xc9, 0x20,
	}}, {H265, []byte{
		0x42, 0x01, 0x01, 0x02, 0x20, 0x00, 0x00, 0x03,
		0x00, 0xb0, 0x00, 0x00, 0x03, 0x00, 0x00, 0x03,
		0x00, 0x7b, 0xa0, 0x07, 0x82, 0x00, 0x88, 0x7d,
		0xb6, 0x71, 0x8b, 0x92, 0x44, 0x80, 0x53, 0x88,
		0x88, 0x92, 0xcf, 0x24, 0xa6, 0x92, 0x72, 0xc9,
		0x12, 0x49, 0x22, 0xdc, 0x91, 0xaa, 0x48, 0xfc,
		0xa2, 0x23, 0xff, 0x00, 0x01, 0x00, 0x01, 0x6a,
		0x02, 0x02, 0x02, 0x01,
	}}} {
		var d Decoder
		bad := testPES(0xe0, 0, []byte{0, 0, 1, 0x67, 0})
		packs, err := d.Decode(&rtp.Packet{Marker: true, Payload: bytes.Join([][]byte{testHeader, bad}, nil)})
		require.NoError(t, err)
		require.Empty(t, packs)

		video := bytes.Join([][]byte{{0, 0, 0, 1}, ca.sps, {0, 0, 1, 0x26, 1}, bytes.Repeat([]byte{2}, 70000)}, nil)
		pes := testPES(0xe0, 90000, video)
		pes[4], pes[5] = 0, 0
		data := bytes.Join([][]byte{testHeader, pes, testHeader, pes}, nil)
		split := len(testHeader) + len(pes) + 3
		for i, b := range [][]byte{data[:100], data[100:split], data[split:]} {
			packs, err = d.Decode(&rtp.Packet{SequenceNumber: uint16(i + 1), Marker: i == 2, Payload: b})
			require.NoError(t, err)
			if i < 2 {
				require.Empty(t, packs)
			}
		}
		require.Len(t, packs, 2)
		for _, pack := range packs {
			require.Equal(t, ca.typ, pack.VideoType)
			require.Equal(t, video, pack.Video.Data)
		}
	}
}

func BenchmarkDecoderFragmented(b *testing.B) {
	for _, tc := range []struct {
		name string
		size int
	}{
		{"P", 15000},
		{"IDR", 95000},
	} {
		b.Run(tc.name, func(b *testing.B) {
			video := bytes.Repeat([]byte{0x55}, tc.size)
			enc := Encoder{VideoType: H264}
			pkts, err := enc.EncodeVideo(90000, 90000, video, true)
			require.NoError(b, err)
			var d Decoder
			var seq uint16
			b.ReportAllocs()
			b.SetBytes(int64(tc.size))
			for b.Loop() {
				for _, pkt := range pkts {
					pkt.SequenceNumber = seq
					seq++
					packs, decodeErr := d.Decode(pkt)
					if decodeErr != nil || (!pkt.Marker && len(packs) != 0) ||
						(pkt.Marker && (len(packs) != 1 || !bytes.Equal(packs[0].Video.Data, video))) {
						b.Fatal("invalid reassembly", decodeErr)
					}
				}
			}
		})
	}
}

func TestDecoderAssemblyOwnership(t *testing.T) {
	var d Decoder
	var seq uint16
	decode := func(data []byte) Pack {
		t.Helper()
		for len(data) > 0 {
			size := min(1400, len(data))
			buf := bytes.Clone(data[:size])
			data = data[size:]
			packs, err := d.Decode(&rtp.Packet{
				SequenceNumber: seq, Marker: len(data) == 0, Payload: buf,
			})
			seq++
			clear(buf)
			require.NoError(t, err)
			if len(data) == 0 {
				require.Len(t, packs, 1)
				return packs[0]
			}
			require.Empty(t, packs)
		}
		t.Fatal("missing data")
		return Pack{}
	}

	video := bytes.Repeat([]byte{1}, 15500)
	audio := bytes.Repeat([]byte{2}, 2400)
	first := decode(bytes.Join([][]byte{
		testHeader, testMap, testPES(0xe1, 0, video), testPES(0xc0, 0, audio),
	}, nil))
	// A zero-length PES can temporarily require much more storage.
	large := bytes.Repeat([]byte{3}, 256*1024)
	pes := testPES(0xe1, 3600, large)
	pes[4], pes[5] = 0, 0
	second := decode(bytes.Join([][]byte{testHeader, pes}, nil))
	require.Less(t, cap(d.pending), len(large))
	require.Equal(t, large, second.Video.Data)
	require.Equal(t, video, first.Video.Data)
	require.Len(t, first.Audio, 1)
	require.Equal(t, audio, first.Audio[0].Data)
}

func TestDecoderVideoPrefixOwnership(t *testing.T) {
	var d Decoder
	var seq uint16
	feed := func(marker bool, parts ...[]byte) ([]Pack, error) {
		data := bytes.Join(parts, nil)
		out, err := d.Decode(&rtp.Packet{SequenceNumber: seq, Marker: marker, Payload: data})
		seq++
		clear(data)
		return out, err
	}
	video := bytes.Repeat([]byte{0x31}, 65000)
	first := func() {
		out, err := feed(false, testHeader, testMap, testPES(0xe1, 900, video))
		require.NoError(t, err)
		require.Empty(t, out)
		require.NotNil(t, d.videoPrefix)
	}
	first()
	audio := testPES(0xc0, 900, []byte{7})
	packs, err := feed(true, audio)
	require.NoError(t, err)
	require.Len(t, packs, 1)
	require.Nil(t, d.videoPrefix)
	require.Equal(t, video, packs[0].Video.Data)
	require.Equal(t, []byte{7}, packs[0].Audio[0].Data)

	first()
	next, err := feed(true, testPES(0xe1, -1, video), testPES(0xe1, -1, []byte{1, 2}))
	require.NoError(t, err)
	require.Len(t, next, 1)
	require.Nil(t, d.videoPrefix)
	require.Equal(t, append(bytes.Repeat(video, 2), 1, 2), next[0].Video.Data)

	first()
	seq++ // discard an incomplete pack and release its prefix on packet loss
	_, err = feed(true, testHeader, testMap, testPES(0xe1, 1800, []byte{4}))
	require.ErrorContains(t, err, "sequence discontinuity")
	require.Nil(t, d.videoPrefix)
	first()
	clear(d.videoPrefix[:])
	require.Equal(t, video, packs[0].Video.Data)
	require.Equal(t, append(bytes.Repeat(video, 2), 1, 2), next[0].Video.Data)
	d.resetPack()
}

func TestDecoderDirectVideoPESStreaming(t *testing.T) {
	var d Decoder
	var seq uint16
	send := func(marker bool, payload []byte) ([]Pack, error) {
		buf := bytes.Clone(payload)
		packs, err := d.Decode(&rtp.Packet{SequenceNumber: seq, Marker: marker, Payload: buf})
		seq++
		clear(buf)
		return packs, err
	}

	// Single-PES 15KB frame streamed across RTP packets should not grow d.pending.
	pframe := bytes.Repeat([]byte{0x41}, 15000)
	raw := bytes.Join([][]byte{testHeader, testMap, testPES(0xe1, 90000, pframe)}, nil)
	var got []Pack
	for pos := 0; pos < len(raw); pos += 1200 {
		end := min(pos+1200, len(raw))
		packs, err := send(end == len(raw), raw[pos:end])
		require.NoError(t, err)
		got = append(got, packs...)
	}
	require.Len(t, got, 1)
	require.Equal(t, pframe, got[0].Video.Data)
	require.Zero(t, cap(d.pending))

	// Truncated direct-streamed PES with marker must report truncation and recover cleanly.
	trunc := bytes.Join([][]byte{testHeader, testPES(0xe1, 93600, pframe)}, nil)
	packs, err := send(false, trunc[:1200])
	require.NoError(t, err)
	require.Empty(t, packs)
	packs, err = send(true, trunc[1200:2400])
	require.ErrorContains(t, err, "truncated PS pack")
	require.Empty(t, packs)
	require.True(t, d.Discontinuity())

	// Next full pack recovers cleanly.
	got = nil
	for pos := 0; pos < len(raw); pos += 1200 {
		end := min(pos+1200, len(raw))
		decoded, decodeErr := send(end == len(raw), raw[pos:end])
		require.NoError(t, decodeErr)
		got = append(got, decoded...)
	}
	require.Len(t, got, 1)
	require.True(t, got[0].Discontinuity)
	require.Equal(t, pframe, got[0].Video.Data)
}

func TestDecoderTimestampRepairs(t *testing.T) {
	var d Decoder
	for i, tc := range []struct{ raw, want int64 }{
		{900000, 900000},
		{0, 903600},
		{3600, 907200},
		{1800, 905400},
		{-1, 909000},
		{9000000, 912600},
		{9003600, 916200},
	} {
		p, err := d.Decode(&rtp.Packet{
			SequenceNumber: uint16(i), Timestamp: uint32(i * 3600), Marker: true,
			Payload: bytes.Join([][]byte{testHeader, testMap, testPES(0xe1, tc.raw, []byte{1})}, nil),
		})
		require.NoError(t, err)
		require.Len(t, p, 1)
		require.Equal(t, tc.want, p[0].Video.PTS)
	}
	require.Equal(t, uint64(2), d.TimestampRepairs())
}

func TestDecoderMultipleAccessUnits(t *testing.T) {
	for _, typ := range []byte{H264, H265} {
		m := bytes.Clone(testMap)
		m[14] = typ
		aud := []byte{0, 0, 1, 9, 0xf0}
		if typ == H265 {
			aud = []byte{0, 0, 0, 1, 0x46, 1, 0x50}
		}
		data := bytes.Join([][]byte{testHeader, m, testPES(0xe1, 0, aud), testPES(0xe1, 3600, aud)}, nil)
		for i := 1; i < len(data); i++ {
			var d Decoder
			a, err := d.Decode(&rtp.Packet{Payload: data[:i]})
			require.NoError(t, err)
			b, err := d.Decode(&rtp.Packet{SequenceNumber: 1, Payload: data[i:], Marker: true})
			require.NoError(t, err)
			p := slices.Concat(a, b)
			require.Len(t, p, 2)
			require.Equal(t, Frame{PTS: 3600, Data: aud}, p[1].Video)
		}
	}
}
