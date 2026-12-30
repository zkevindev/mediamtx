package storage_test

import (
	"bytes"
	"io"
	"testing"

	"github.com/bluenviron/gohlslib/v2/pkg/storage"
	"github.com/stretchr/testify/require"
)

type shortWriter struct{ err error }

func (w shortWriter) Write(_ []byte) (int, error) { return 1, w.err }

func TestFusionSegmentWriteTo(t *testing.T) {
	f, err := storage.NewFactoryRAM().NewFile("")
	require.NoError(t, err)
	defer f.Remove()
	for _, v := range []string{"", "abcd", "", "efgh", ""} {
		_, err = f.NewPart().Writer().Write([]byte(v))
		require.NoError(t, err)
	}
	f.Finalize()
	for _, failure := range []error{nil, io.ErrClosedPipe} {
		r, err := f.Reader()
		require.NoError(t, err)
		require.Implements(t, (*io.WriterTo)(nil), r)
		_, err = io.ReadFull(r, make([]byte, 2))
		require.NoError(t, err)
		n, err := io.Copy(shortWriter{failure}, r)
		require.EqualValues(t, 1, n)
		if failure == nil {
			require.ErrorIs(t, err, io.ErrShortWrite)
		} else {
			require.ErrorIs(t, err, failure)
		}
		var rest bytes.Buffer
		n, err = io.Copy(&rest, r)
		require.NoError(t, err)
		require.EqualValues(t, 5, n)
		require.Equal(t, "defgh", rest.String())
		n, err = io.Copy(&rest, r)
		require.NoError(t, err)
		require.Zero(t, n)
		require.NoError(t, r.Close())
	}
	r, err := f.Reader()
	require.NoError(t, err)
	defer r.Close()
	var out bytes.Buffer
	_, err = io.Copy(&out, r)
	require.NoError(t, err)
	require.Equal(t, "abcdefgh", out.String())
}
