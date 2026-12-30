package rtpsender

import (
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/stretchr/testify/require"
)

func TestFusionSenderSchedule(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var times []time.Time
		s := &Sender{ClockRate: 90000, Period: time.Second}
		s.WritePacketRTCP = func(rtcp.Packet) {
			_ = s.Stats() // callbacks must run outside the lock
			times = append(times, time.Now())
			if len(times) == 2 {
				time.Sleep(1500 * time.Millisecond)
			}
		}
		s.Initialize()
		s.ProcessPacket(&rtp.Packet{}, time.Now(), false)
		time.Sleep(2 * time.Second)
		synctest.Wait()
		require.Empty(t, times)

		start := time.Now()
		s.ProcessPacket(&rtp.Packet{}, start, true)
		time.Sleep(3100 * time.Millisecond)
		s.Close()
		time.Sleep(3 * time.Second)
		require.Equal(t, []time.Time{start, start.Add(time.Second), start.Add(3 * time.Second)}, times)
	})
}

func TestFusionSenderClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls int
		release := make(chan struct{})
		s := &Sender{ClockRate: 90000, Period: time.Second, WritePacketRTCP: func(rtcp.Packet) {
			calls++
			<-release
		}}
		s.Initialize()
		s.ProcessPacket(&rtp.Packet{}, time.Now(), true)
		synctest.Wait()
		require.Equal(t, 1, calls)
		done := make(chan struct{})
		go func() {
			s.Close()
			close(done)
		}()
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("Close returned during a write")
		default:
		}
		close(release)
		<-done
		time.Sleep(3 * time.Second)
		require.Equal(t, 1, calls)
	})
}

func TestFusionSenderZeroClock(t *testing.T) {
	s := &Sender{Period: time.Second}
	s.Initialize()
	defer s.Close()
	s.ProcessPacket(&rtp.Packet{}, time.Now(), true)
	require.Nil(t, s.timer)
	require.EqualValues(t, 1, s.Stats().Sent)
}

func TestFusionSenderFirstPacketRace(t *testing.T) {
	for range 100 {
		s := &Sender{ClockRate: 90000, Period: time.Second, WritePacketRTCP: func(rtcp.Packet) {}}
		s.Initialize()
		var wg sync.WaitGroup
		wg.Go(func() { s.ProcessPacket(&rtp.Packet{}, time.Now(), true) })
		wg.Go(s.Close)
		wg.Wait()
		s.ProcessPacket(&rtp.Packet{}, time.Now(), true)
		require.Nil(t, s.timer)
	}
}

func TestFusionBatchMapping(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		reports := make(chan *rtcp.SenderReport, 2)
		s := &Sender{ClockRate: 90000, Period: time.Second, WritePacketRTCP: func(p rtcp.Packet) {
			reports <- p.(*rtcp.SenderReport)
		}}
		s.Initialize()
		defer s.Close()
		s.ProcessBatch(Batch{}, start)
		require.Nil(t, s.Stats())

		var batch Batch
		for i := range 4 {
			p := rtp.Packet{
				Header:  rtp.Header{SequenceNumber: uint16(65534 + i), Timestamp: uint32(100 + i), SSRC: uint32(10 + i)},
				Payload: make([]byte, i+1),
			}
			batch.Add(&p, i == 1 || i == 2)
		}
		s.ProcessBatch(batch, start)
		synctest.Wait()
		require.Len(t, reports, 1)
		first := <-reports
		require.EqualValues(t, 4, first.PacketCount)
		require.EqualValues(t, 10, first.OctetCount)
		require.EqualValues(t, 102, first.RTPTime)
		require.EqualValues(t, 12, first.SSRC)
		require.EqualValues(t, 1, s.Stats().LastSequenceNumber)

		// A batch without a clock mapping advances the counters only.
		var next Batch
		next.Add(&rtp.Packet{Header: rtp.Header{SequenceNumber: 2}, Payload: []byte{1, 2}}, false)
		s.ProcessBatch(next, start.Add(time.Second))
		time.Sleep(time.Second)
		synctest.Wait()
		require.Len(t, reports, 1)
		second := <-reports
		require.EqualValues(t, 90102, second.RTPTime)
		require.EqualValues(t, 12, second.SSRC)
		require.EqualValues(t, 5, second.PacketCount)
		require.EqualValues(t, 12, second.OctetCount)
		require.EqualValues(t, 2, s.Stats().LastSequenceNumber)
		require.Equal(t, start, s.Stats().LastNTP)
	})
}

func BenchmarkFusionFragmentReport(b *testing.B) {
	var packets [12]rtp.Packet
	for i := range packets {
		packets[i].SequenceNumber = uint16(i)
		packets[i].Payload = make([]byte, 1300)
	}
	now := time.Now()
	for _, batch := range []bool{false, true} {
		name := "packet"
		if batch {
			name = "batch"
		}
		b.Run(name, func(b *testing.B) {
			s := &Sender{}
			s.Initialize()
			defer s.Close()
			b.ReportAllocs()
			for b.Loop() {
				if batch {
					var report Batch
					for i := range packets {
						report.Add(&packets[i], i == 0)
					}
					s.ProcessBatch(report, now)
				} else {
					for i := range packets {
						s.ProcessPacket(&packets[i], now, i == 0)
					}
				}
			}
			if s.Stats().Sent != uint64(b.N)*uint64(len(packets)) {
				b.Fatal("wrong packet count")
			}
		})
	}
}
