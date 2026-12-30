package counterdumper

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestIdleAndPendingStop(t *testing.T) {
	c := &Dumper{OnReport: func(uint64) { t.Error("unexpected callback") }}
	c.Start()
	c.Add(0)
	require.Nil(t, c.timer)
	c.Increase()
	c.Stop()
	require.Nil(t, c.timer)
	c.Add(2)
	require.EqualValues(t, 3, c.Get())
	require.Nil(t, c.timer)
}

func TestStopWaitsForReport(t *testing.T) {
	entered := make(chan uint64, 1)
	release := make(chan struct{})
	c := &Dumper{OnReport: func(n uint64) { entered <- n; <-release }}
	c.Start()
	c.Increase()
	select {
	case n := <-entered:
		require.EqualValues(t, 1, n)
	case <-time.After(3 * time.Second):
		t.Fatal("no callback")
	}
	c.Add(2)
	stopped := make(chan struct{})
	go func() { c.Stop(); close(stopped) }()
	require.Eventually(t, func() bool {
		c.mutex.Lock()
		defer c.mutex.Unlock()
		return !c.started
	}, time.Second, time.Millisecond)
	select {
	case <-stopped:
		t.Fatal("Stop returned during callback")
	default:
	}
	close(release)
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("Stop did not return")
	}
	require.EqualValues(t, 3, c.Get())
	require.Nil(t, c.timer)
}
