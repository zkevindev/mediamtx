package jt1078

import (
	"bytes"
	"encoding/hex"
	"io"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPacket(t *testing.T) {
	for _, sim := range []string{"13800000001", "12345678901234567890"} {
		route, err := NewRoute(sim, 2)
		require.NoError(t, err)
		raw, err := route.MarshalAudio(65535, 123456, PCMA, []byte{0, 1, 2})
		require.NoError(t, err)
		rd := bytes.NewReader(bytes.Repeat(raw, 2))
		for range 2 {
			p, readErr := ReadPacket(rd, len(route.SIM)/2)
			require.NoError(t, readErr)
			require.Equal(t, len(raw), p.WireSize())
			require.Equal(t, &Packet{Route: route, Sequence: 65535, Timestamp: 123456, Type: 3, PT: 6, Body: []byte{0, 1, 2}}, p)
		}
		require.Zero(t, rd.Len())
	}
	// Fixed wire sample with the video-only frame interval fields.
	data, err := hex.DecodeString("3031636481e200010138000000010100000000000000002a0000006400050000000165")
	require.NoError(t, err)
	p, err := ReadPacket(bytes.NewReader(data), 6)
	require.NoError(t, err)
	require.Equal(t, len(data), p.WireSize())
	require.Equal(t, "013800000001", p.SIM)
	require.Equal(t, uint64(42), p.Timestamp)
	require.Equal(t, byte(H264), p.PT)
	require.Equal(t, []byte{0, 0, 0, 1, 0x65}, p.Body)
	for i := range data {
		_, err = ReadPacket(bytes.NewReader(data[:i]), 6)
		if i == 0 {
			require.ErrorIs(t, err, io.EOF)
		} else {
			require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		}
	}
	for _, i := range []int{0, 4, 8, 15, 28} {
		malformed := bytes.Clone(data)
		malformed[i] = 255
		_, err = ReadPacket(bytes.NewReader(malformed), 6)
		require.Error(t, err)
	}
	_, err = ReadPacket(bytes.NewReader(nil), 6)
	require.ErrorIs(t, err, io.EOF)
}

func TestRouteValidation(t *testing.T) {
	const prefix = "tcp+jt1078://127.0.0.1:0?"
	for _, q := range []string{
		"", "sim=abc&channel=1", "sim=0&channel=1", "sim=1&channel=256", "sim=1&channel=0",
		"sim=1&channel=2&sequenceMode=unknown", "sim=1&channel=2&sequenceMode=all&sequenceMode=shared",
		"sim=1&channel=2&sim=3", "sim=2&channel=1&unknown=0", "sim=123456789012345678901&channel=2",
	} {
		_, err := ParseURL(prefix + q)
		require.Error(t, err)
	}
	u, err := ParseURL(prefix + "sim=1234&channel=2")
	require.NoError(t, err)
	require.Equal(t, "000000001234", u.SIM)
	require.Equal(t, SequenceShared, u.SequenceMode)
	for _, mode := range []string{SequenceShared, SequenceSeparate, SequenceAll} {
		v, e := ParseURL(prefix + "sim=1234&channel=2&sequenceMode=" + mode)
		require.NoError(t, e)
		require.Equal(t, mode, v.SequenceMode)
	}
}

func TestDecoder(t *testing.T) {
	var d Decoder
	send := func(n uint16, frag byte, ts uint64) (*Packet, error) {
		return d.Decode(&Packet{Sequence: n, Fragment: frag, PT: H264, Timestamp: ts, Body: []byte{byte(n)}})
	}
	for _, p := range []struct {
		n    uint16
		frag byte
	}{{65535, 1}, {0, 3}} {
		f, err := send(p.n, p.frag, 1)
		require.NoError(t, err)
		require.Nil(t, f)
	}
	f, err := send(1, 2, 1)
	require.NoError(t, err)
	require.Equal(t, []byte{255, 0, 1}, f.Body)
	_, err = send(2, 1, 2)
	require.NoError(t, err)
	f, err = send(4, 2, 2)
	require.Error(t, err)
	require.Nil(t, f)
	_, err = send(5, 1, 3)
	require.NoError(t, err)
	f, err = send(6, 2, 4)
	require.Error(t, err)
	require.Nil(t, f)
	f, err = send(7, 0, 5)
	require.NoError(t, err)
	require.Equal(t, []byte{7}, f.Body)
}

func TestDecoderInterruptedFrame(t *testing.T) {
	for _, next := range []byte{0, 1} {
		var d Decoder
		_, err := d.Decode(&Packet{Sequence: 10, Fragment: 1, Body: []byte{1}})
		require.NoError(t, err)
		// Interleaved audio does not disturb a pending video frame.
		audio := &Packet{Sequence: 11, Type: Audio, Body: []byte{3}}
		f, err := d.Decode(audio)
		require.NoError(t, err)
		require.Same(t, audio, f)

		// Replace the unfinished picture without a gap in packet numbers.
		f, err = d.Decode(&Packet{Sequence: 12, Timestamp: 20, Fragment: next, Body: []byte{4}})
		require.Error(t, err)
		if next == 1 {
			require.Nil(t, f)
			f, err = d.Decode(&Packet{Sequence: 13, Timestamp: 20, Fragment: 2, Body: []byte{5}})
			require.NoError(t, err)
			require.Equal(t, []byte{4, 5}, f.Body)
		} else {
			require.Equal(t, []byte{4}, f.Body)
		}
	}
}
