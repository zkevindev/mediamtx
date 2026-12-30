package errordumper

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRearmFromReport(t *testing.T) {
	first, second := errors.New("first"), errors.New("second")
	type report struct {
		count uint64
		last  error
	}
	reports := make(chan report, 2)
	c := &Dumper{}
	c.OnReport = func(n uint64, last error) {
		if errors.Is(last, second) {
			c.Add(first)
		}
		reports <- report{n, last}
	}
	c.Start()
	defer c.Stop()
	require.Nil(t, c.timer)
	c.Add(first)
	c.Add(second)
	for _, expected := range []report{{2, second}, {1, first}} {
		select {
		case r := <-reports:
			require.Equal(t, expected, r)
		case <-time.After(3 * time.Second):
			t.Fatal("report missing")
		}
	}
	require.EqualValues(t, 3, c.Get())
}
