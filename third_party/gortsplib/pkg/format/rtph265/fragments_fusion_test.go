package rtph265

import (
	"testing"

	"github.com/pion/rtp"
	"github.com/stretchr/testify/require"
)

func TestFusionReleaseFragments(t *testing.T) {
	d := &Decoder{}
	require.NoError(t, d.Init())
	start := &rtp.Packet{Header: rtp.Header{SequenceNumber: 1}, Payload: []byte{0x62, 1, 0x81, 4, 5}}
	end := &rtp.Packet{Header: rtp.Header{SequenceNumber: 2, Marker: true}, Payload: []byte{0x62, 1, 0x41, 6, 7}}
	_, err := d.Decode(start)
	require.ErrorIs(t, err, ErrMorePacketsNeeded)
	au, err := d.Decode(end)
	require.NoError(t, err)
	require.Equal(t, [][]byte{{2, 1, 4, 5, 6, 7}}, au)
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
	start := &rtp.Packet{Header: rtp.Header{SequenceNumber: 1}, Payload: []byte{0x62, 1, 0x81, 4, 5}}
	end := &rtp.Packet{Header: rtp.Header{SequenceNumber: 2, Marker: true}, Payload: []byte{0x62, 1, 0x41, 6, 7}}
	_, _, view, err := d.DecodeWithAVCC(start)
	require.ErrorIs(t, err, ErrMorePacketsNeeded)
	require.Nil(t, view)
	au, _, view, err := d.DecodeWithAVCC(end)
	require.NoError(t, err)
	require.Equal(t, []byte{0, 0, 0, 6, 2, 1, 4, 5, 6, 7}, view)
	require.Same(t, &au[0][0], &view[4])

	// A missing marker can release an earlier AU when the next FU ends.
	// Even when lengths match, its data belongs to a different timestamp.
	prev := &rtp.Packet{Header: rtp.Header{Timestamp: 1}, Payload: []byte{2, 1, 1, 2, 3, 4}}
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
	require.Equal(t, []byte{0, 0, 0, 6, 2, 1, 4, 5, 6, 7}, view)
}
