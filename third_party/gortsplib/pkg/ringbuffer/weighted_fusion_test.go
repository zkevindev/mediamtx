package ringbuffer

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFusionWeightedQueue(t *testing.T) {
	q, err := New(4)
	require.NoError(t, err)
	require.False(t, q.PushWeighted(nil, 1))
	require.False(t, q.PushWeighted("zero", 0))
	require.False(t, q.PushWeighted("large", 5))
	for range 4 {
		require.True(t, q.PushWeighted("frame", 3))
		require.False(t, q.PushWeighted("overflow", 2))
		require.True(t, q.Push("audio"))
		require.False(t, q.Push("full"))
		for _, want := range []string{"frame", "audio"} {
			got, ok := q.Pull()
			require.True(t, ok)
			require.Equal(t, want, got)
		}
	}
	require.True(t, q.PushWeighted("discard", 4))
	q.Close()
	_, ok := q.Pull()
	require.False(t, ok)
	require.False(t, q.Push("closed"))
	q.Reset()
	require.True(t, q.PushWeighted("new", 4))
}

func TestFusionGrowthAcrossWrap(t *testing.T) {
	q, err := New(512)
	require.NoError(t, err)
	require.Len(t, q.buffer, 4)
	for i := range 8 {
		require.True(t, q.Push(i))
	}
	for i := range 5 {
		v, ok := q.Pull()
		require.True(t, ok)
		require.Equal(t, i, v)
	}
	// Grow a wrapped queue multiple times, with a mixture of weights.
	for i := 8; i < 264; i++ {
		require.True(t, q.PushWeighted(i, 1+uint64(i%2)))
	}
	require.Len(t, q.buffer, 512)
	require.True(t, q.PushWeighted(264, 125))
	require.False(t, q.Push(265))
	_, ok := q.TryPullIf(func(any) bool { return false })
	require.False(t, ok)
	for i := 5; i <= 264; i++ {
		v, ok := q.TryPullIf(func(v any) bool { return v == i })
		require.True(t, ok)
		require.Equal(t, i, v)
	}
	_, ok = q.TryPullIf(func(any) bool { return true })
	require.False(t, ok)
	require.True(t, q.PushWeighted(265, 512))
	q.Close()
	require.Nil(t, q.buffer)
	q.Reset()
	require.Len(t, q.buffer, 4)
	_, ok = q.TryPullIf(func(any) bool { return true })
	require.False(t, ok)
}

func TestFusionWeightedSlotRelease(t *testing.T) {
	q, err := New(64)
	require.NoError(t, err)
	v := new(int)
	require.True(t, q.PushWeighted(v, 12))
	require.False(t, q.PushWeighted(v, 53))
	got, ok := q.TryPullIf(func(data any) bool { return data == v })
	require.True(t, ok)
	require.Same(t, v, got)
	require.Zero(t, q.buffer[0])
	require.Zero(t, q.used)
}

func BenchmarkFusionWeightedFrame(b *testing.B) {
	q, _ := New(512)
	frame := new(int)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if !q.PushWeighted(frame, 12) {
			b.Fatal("full")
		}
		if got, ok := q.Pull(); !ok || got != frame {
			b.Fatal("lost frame")
		}
	}
}
