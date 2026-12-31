package unit_test

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/unit"
)

func TestSharedAVCC(t *testing.T) {
	for _, payload := range []unit.Payload{
		unit.PayloadH264{{0x67}, {0x68}, {0x65, 1}},
		unit.PayloadH265{{0x40, 1}, {0x42, 1}, {0x44, 1}, {0x26, 1}},
	} {
		u := unit.Unit{Payload: payload}
		skip := 2
		if _, ok := payload.(unit.PayloadH265); ok {
			skip = 3
		}
		full, err := u.AVCC(0)
		require.NoError(t, err)
		sample, err := u.AVCC(skip)
		require.NoError(t, err)
		u.ShareAVCC()
		var wg sync.WaitGroup
		results := make([][]byte, 32)
		for i := range results {
			wg.Go(func() {
				copyUnit := u
				results[i], _ = copyUnit.AVCC((i % 2) * skip)
			})
		}
		wg.Wait()
		for i, result := range results {
			want := full
			if i%2 == 1 {
				want = sample
			}
			require.Equal(t, want, result)
			require.Same(t, &results[0][len(full)-len(want)], &result[0])
		}
		_, err = u.AVCC(10)
		require.Error(t, err)
	}
}

// One 16 KiB frame per iteration, delivered to 32 HTTP and RTMP readers.
func BenchmarkAVCCFanout(b *testing.B) {
	payload := unit.PayloadH264{{0x67}, {0x68}, make([]byte, 16*1024)}
	for _, shared := range []bool{false, true} {
		name := "perReader"
		if shared {
			name = "shared"
		}
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				u := unit.Unit{Payload: payload}
				if shared {
					u.ShareAVCC()
				}
				for i := range 32 {
					if _, err := u.AVCC((i % 2) * 2); err != nil {
						b.Fatal(err)
					}
				}
			}
		})
	}
}

func TestSingleAVCC(t *testing.T) {
	buf := []byte{0, 0, 0, 2, 0x65, 1}
	u := unit.Unit{Payload: unit.PayloadH264{buf[4:]}}
	u.SetSingleAVCC(buf)
	require.True(t, u.HasSingleAVCC())
	data, err := u.AVCC(0)
	require.NoError(t, err)
	require.Same(t, &buf[0], &data[0])
	data, err = u.AVCC(1)
	require.NoError(t, err)
	require.Empty(t, data)
	_, err = u.AVCC(-1)
	require.Error(t, err)

	// A remuxer may prepend parameters, truncate, or replace a NALU with
	// one of the same length. Never return the old sample in these cases.
	for _, payload := range []unit.PayloadH264{
		{{0x67}, {0x68}, buf[4:]}, {buf[4:5]}, {{0x41, 2}}, nil,
	} {
		copyUnit := u
		copyUnit.Payload = payload
		require.False(t, copyUnit.HasSingleAVCC())
		for skip := 0; skip <= len(payload); skip++ {
			want, marshalErr := (&unit.Unit{Payload: payload}).AVCC(skip)
			require.NoError(t, marshalErr)
			got, marshalErr := copyUnit.AVCC(skip)
			require.NoError(t, marshalErr)
			require.Equal(t, want, got)
		}
	}
	bad := unit.Unit{Payload: u.Payload}
	bad.SetSingleAVCC(buf[:5])
	require.False(t, bad.HasSingleAVCC())
}

func TestSourceAVCC(t *testing.T) {
	for _, hevc := range []bool{false, true} {
		data := []byte{0, 0, 0, 2, 6, 1, 0, 0, 0, 3, 0x41, 2, 3}
		if hevc {
			data[4], data[10] = 78, 2
		}
		makeUnit := func(au ...[]byte) *unit.Unit {
			u := &unit.Unit{Payload: unit.PayloadH264(au)}
			if hevc {
				u.Payload = unit.PayloadH265(au)
			}
			u.SetSourceAVCC(data)
			return u
		}
		first, second := data[4:6], data[10:]
		u := makeUnit(first, second)
		require.True(t, u.HasSourceAVCC())
		require.False(t, u.HasSingleAVCC())
		for skip, off := range []int{0, 6, 13} {
			got, err := u.AVCC(skip)
			require.NoError(t, err)
			require.Equal(t, data[off:], got)
			require.Equal(t, len(got), cap(got))
			if len(got) > 0 {
				require.Same(t, &data[off], &got[0])
			}
		}
		for _, au := range [][][]byte{
			{first},
			{second},
			{second, first},
			{first, second[:2]},
			{first, append([]byte(nil), second...)},
			{first, second, first},
		} {
			changed := makeUnit(au...)
			require.False(t, changed.HasSourceAVCC())
			got, err := changed.AVCC(0)
			require.NoError(t, err)
			want, err := (&unit.Unit{Payload: changed.Payload}).AVCC(0)
			require.NoError(t, err)
			require.Equal(t, want, got)
		}
		corrupt := append([]byte(nil), data...)
		corrupt[9] = 4
		bad := makeUnit(corrupt[4:6], corrupt[10:])
		bad.SetSourceAVCC(corrupt)
		require.False(t, bad.HasSourceAVCC())
	}
}
