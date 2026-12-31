package stream

import (
	"bytes"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/unit"
)

func TestSharedVideoBorrow(t *testing.T) {
	for _, f := range []format.Format{
		&format.H264{PayloadTyp: 96, PacketizationMode: 1},
		&format.H265{PayloadTyp: 97},
	} {
		t.Run(f.RTPMap(), func(t *testing.T) {
			const limit = 1438
			seq, ssrc := uint16(65534), uint32(987)
			enc, err := newRTPEncoder(f, limit, &ssrc, &seq)
			require.NoError(t, err)
			ref, err := newRTPEncoder(f, limit, &ssrc, &seq)
			require.NoError(t, err)
			sf := &streamFormat{
				video: true, outFormat: f, rtpEncoder: enc, rtpTimeOffset: 900,
				rtspRTPMaxPayloadSize: limit,
				frameReaders:          1, onDatas: map[*Reader]OnDataFunc{{FrameVideo: true}: nil},
			}
			for i, n := range []int{limit, 16000, 8192, 70000, 9000} {
				data := bytes.Repeat([]byte{byte(i)}, n)
				u := &unit.Unit{PTS: int64(3600 * i), NTP: time.Now()}
				if _, ok := f.(*format.H264); ok {
					data[0] = 0x41
					u.Payload = unit.PayloadH264{data}
				} else {
					data[0], data[1] = 2, 1
					u.Payload = unit.PayloadH265{data}
				}
				expected, encodeErr := ref.encode(u.Payload)
				require.NoError(t, encodeErr)
				calls := 0
				sf.writeRTSP = func(pkts []*rtp.Packet, ntp time.Time) {
					calls++
					require.Equal(t, u.NTP, ntp)
					require.Len(t, pkts, len(expected))
					for j, pkt := range pkts {
						expected[j].Timestamp = uint32(u.PTS) + 900
						require.Equal(t, expected[j], pkt)
						pkt.SSRC = 123 // shared server rewrites the header
					}
				}
				require.True(t, sf.deferVideoFragments(u, true))
				require.Equal(t, 1, calls)
				require.Empty(t, u.RTPPackets)
				require.NotNil(t, u.VideoFragments)
				require.Equal(t, expected[0].SequenceNumber, u.VideoFragments.Sequence)
				require.Equal(t, ssrc, u.VideoFragments.SSRC)
				require.Equal(t, unitSize(&unit.Unit{RTPPackets: expected}), unitSize(u))
			}
			// A raw reader joins. Resume normal packetization without a sequence gap.
			sf.onDatas[&Reader{}] = nil
			u := &unit.Unit{Payload: unit.PayloadH264{{0x41}}}
			if _, ok := f.(*format.H265); ok {
				u.Payload = unit.PayloadH265{{2, 1, 3}}
			}
			require.False(t, sf.deferVideoFragments(u, true))
			got, err := enc.encode(u.Payload)
			require.NoError(t, err)
			want, err := ref.encode(u.Payload)
			require.NoError(t, err)
			require.Equal(t, want, got)
		})
	}
}

func TestFrameOnlyRTPAccounting(t *testing.T) {
	for _, f := range []format.Format{
		&format.H264{PayloadTyp: 96, PacketizationMode: 1},
		&format.H265{PayloadTyp: 97},
	} {
		t.Run(f.RTPMap(), func(t *testing.T) {
			const limit = 1438
			seq, ssrc := uint16(65530), uint32(900)
			enc, err := newRTPEncoder(f, limit, &ssrc, &seq)
			require.NoError(t, err)
			ref, err := newRTPEncoder(f, limit, &ssrc, &seq)
			require.NoError(t, err)
			sf := &streamFormat{
				video: true, rtpEncoder: enc, rtspRTPMaxPayloadSize: limit,
				frameReaders: 1, avccReaders: 1, onDatas: map[*Reader]OnDataFunc{{AVCCVideo: true}: nil},
			}
			makeUnit := func(sizes ...int) *unit.Unit {
				au := make([][]byte, 0, len(sizes))
				for _, n := range sizes {
					au = append(au, bytes.Repeat([]byte{1}, n))
				}
				if _, ok := f.(*format.H264); ok {
					return &unit.Unit{Payload: unit.PayloadH264(au)}
				}
				return &unit.Unit{Payload: unit.PayloadH265(au)}
			}
			for _, sizes := range [][]int{
				{8, 16000},
				{9, 6, 2, 70000, 12},
				{1437, 1438, 1439},
				{3, 1430, 3, 1429},
				{1434, 3, 1433, 1433},
				{2200, 15000, 2, 4, 8, 20},
			} {
				u := makeUnit(sizes...)
				pkts, encodeErr := ref.encode(u.Payload)
				require.NoError(t, encodeErr)
				require.Equal(t, unitSize(&unit.Unit{RTPPackets: pkts}), sf.reserveFrameOnlyRTP(u))
				require.Empty(t, u.RTPPackets)
			}
			// A cache or raw subscriber must get ordinary packets. Confirm
			// that rejected reservations leave the next sequence untouched.
			u := makeUnit(5, 9000)
			sf.avccReaders = 0 // FrameVideo still needs the RTP timestamp.
			require.Zero(t, sf.reserveFrameOnlyRTP(u))
			sf.avccReaders = 1
			sf.gopCache = &gopCache{}
			require.Zero(t, sf.reserveFrameOnlyRTP(u))
			sf.gopCache = nil
			sf.onDatas[&Reader{}] = nil
			require.Zero(t, sf.reserveFrameOnlyRTP(u))
			got, err := enc.encode(u.Payload)
			require.NoError(t, err)
			want, err := ref.encode(u.Payload)
			require.NoError(t, err)
			require.Equal(t, want, got)
		})
	}
}
