package gb28181

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEncoderRoundTrip(t *testing.T) {
	t.Parallel()

	enc := &Encoder{
		SSRC:           100000001,
		PayloadType:    96,
		MaxPayloadSize: 1200,
		VideoType:      H264,
		AudioType:      PCMA,
	}
	var dec Decoder

	// Large keyframe (> 65KB) to verify multi-PES splitting and RTP fragmentation.
	keyframe := append([]byte{0, 0, 0, 1, 0x67, 0x42, 0, 0x1e, 0, 0, 0, 1, 0x68, 0xce, 0x3c, 0x80, 0, 0, 0, 1, 0x65},
		bytes.Repeat([]byte{0xab}, 70000)...)
	pkts, err := enc.EncodeVideo(90000, 86400, keyframe, true)
	require.NoError(t, err)
	require.Greater(t, len(pkts), 50)
	for i, pkt := range pkts {
		require.Equal(t, uint8(2), pkt.Version)
		require.Equal(t, uint8(96), pkt.PayloadType)
		require.Equal(t, uint32(100000001), pkt.SSRC)
		require.Equal(t, uint32(90000), pkt.Timestamp)
		require.Equal(t, i == len(pkts)-1, pkt.Marker)
	}

	var decoded []Pack
	for _, pkt := range pkts {
		packs, decErr := dec.Decode(pkt)
		require.NoError(t, decErr)
		decoded = append(decoded, packs...)
	}
	require.Len(t, decoded, 1)
	require.Equal(t, byte(H264), decoded[0].VideoType)
	require.Equal(t, byte(PCMA), decoded[0].AudioType)
	require.Equal(t, int64(90000), decoded[0].Video.PTS)
	require.Equal(t, keyframe, decoded[0].Video.Data)

	// Non-keyframe omits System Header and PSM.
	pframe := []byte{0, 0, 0, 1, 0x41, 1, 2, 3, 4}
	pkts, err = enc.EncodeVideo(93600, 93600, pframe, false)
	require.NoError(t, err)
	require.Len(t, pkts, 1)
	require.NotContains(t, pkts[0].Payload, []byte{0, 0, 1, 0xbc})
	packs, err := dec.Decode(pkts[0])
	require.NoError(t, err)
	require.Len(t, packs, 1)
	require.Equal(t, int64(93600), packs[0].Video.PTS)
	require.Equal(t, pframe, packs[0].Video.Data)

	// Audio pack.
	audio := bytes.Repeat([]byte{0x55}, 160)
	pkts, err = enc.EncodeAudio(93600, audio)
	require.NoError(t, err)
	require.Len(t, pkts, 1)
	require.True(t, pkts[0].Marker)
	packs, err = dec.Decode(pkts[0])
	require.NoError(t, err)
	require.Len(t, packs, 1)
	require.Len(t, packs[0].Audio, 1)
	require.Equal(t, int64(93600), packs[0].Audio[0].PTS)
	require.Equal(t, audio, packs[0].Audio[0].Data)
}

func TestEncoderAudioOnlyAndH265(t *testing.T) {
	t.Parallel()

	enc := &Encoder{
		SSRC:      200000002,
		AudioType: PCMU,
	}
	var dec Decoder

	audio := []byte{1, 2, 3, 4, 5, 6}
	pkts, err := enc.EncodeAudio(1800, audio)
	require.NoError(t, err)
	require.Len(t, pkts, 1)
	packs, err := dec.Decode(pkts[0])
	require.NoError(t, err)
	require.Len(t, packs, 1)
	require.Equal(t, byte(PCMU), packs[0].AudioType)
	require.Equal(t, audio, packs[0].Audio[0].Data)

	encH265 := &Encoder{
		SSRC:      300000003,
		VideoType: H265,
	}
	var decH265 Decoder
	frame := []byte{0, 0, 0, 1, 0x26, 0x01, 0xaa, 0xbb}
	pkts, err = encH265.EncodeVideo(3600, 3600, frame, true)
	require.NoError(t, err)
	packs, err = decH265.Decode(pkts[0])
	require.NoError(t, err)
	require.Len(t, packs, 1)
	require.Equal(t, byte(H265), packs[0].VideoType)
	require.Equal(t, frame, packs[0].Video.Data)
}

func TestEncoderAudioOnlyPeriodicPSM(t *testing.T) {
	t.Parallel()

	enc := &Encoder{
		SSRC:      400000004,
		AudioType: PCMA,
	}
	// Advance past initial PSM; a late receiver joining at packet 50 must still resync.
	for i := range audioPSMInterval {
		_, err := enc.EncodeAudio(int64(i)*1800, []byte{1, 2, 3, 4})
		require.NoError(t, err)
	}
	pkts, err := enc.EncodeAudio(int64(audioPSMInterval)*1800, []byte{9, 8, 7, 6})
	require.NoError(t, err)
	require.Len(t, pkts, 1)
	require.True(t, bytes.Contains(pkts[0].Payload, []byte{0, 0, 1, 0xbc}))

	var lateDec Decoder
	packs, err := lateDec.Decode(pkts[0])
	require.NoError(t, err)
	require.Len(t, packs, 1)
	require.Equal(t, byte(PCMA), packs[0].AudioType)
	require.Equal(t, []byte{9, 8, 7, 6}, packs[0].Audio[0].Data)
}
