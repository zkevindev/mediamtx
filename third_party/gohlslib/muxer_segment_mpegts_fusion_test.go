package gohlslib

import (
	"bytes"
	"io"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/bluenviron/gohlslib/v2/pkg/storage"
)

func TestFusionSegmentCapacity(t *testing.T) {
	for _, tc := range []struct {
		previous, limit uint64
		want            int
	}{
		{0, 8 << 20, 64 << 10}, {512 << 10, 8 << 20, 512 << 10}, {4 << 20, 8 << 20, 1 << 20}, {2 << 20, 128 << 10, 128 << 10},
	} {
		seg := &muxerSegmentMPEGTS{segmentMaxSize: tc.limit, storageFactory: storage.NewFactoryRAM()}
		require.NoError(t, seg.initialize(tc.previous))
		w := seg.storagePart.Writer().(interface {
			Cap() int
			Len() int
		})
		require.Equal(t, tc.want, w.Cap())
		require.Zero(t, w.Len())
		require.NoError(t, seg.finalize(0))
		require.Zero(t, seg.getSize())
		seg.close()
	}
}

func TestFusionSegmentOverflow(t *testing.T) {
	seg := &muxerSegmentMPEGTS{segmentMaxSize: 8 << 20, storageFactory: storage.NewFactoryRAM()}
	require.NoError(t, seg.initialize(70001))
	data := bytes.Repeat([]byte("abcdefghijk"), 31007)
	for _, p := range [][]byte{data[:70000], data[70000:]} {
		n, err := seg.bw.Write(p)
		require.NoError(t, err)
		require.Equal(t, len(p), n)
	}
	require.NoError(t, seg.finalize(0))
	require.Equal(t, uint64(len(data)), seg.getSize())
	require.Equal(t, 70001, seg.storagePart.Writer().(interface{ Len() int }).Len())
	r, err := seg.reader()
	require.NoError(t, err)
	seg.close()
	var out bytes.Buffer
	_, err = io.Copy(&out, r)
	require.NoError(t, err)
	require.Equal(t, data, out.Bytes())
	require.NoError(t, r.Close())
}
