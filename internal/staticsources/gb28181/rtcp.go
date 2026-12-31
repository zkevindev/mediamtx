package gb28181

import (
	"math/rand/v2"
	"net"
	"sync/atomic"
	"time"

	"github.com/pion/rtcp"

	"github.com/bluenviron/mediamtx/internal/protocols/udp"
)

// Only jitter is read outside the datagram loop.
type rtpTiming struct {
	jitter                           atomic.Int64
	arrival                          time.Time
	timestamp, highest               uint32
	baseLoss, previousLoss, received uint64
	lastReport                       time.Time
	localSSRC                        uint32
}

func (t *rtpTiming) observe(seq uint16, ts uint32, now time.Time) {
	t.received++
	if t.arrival.IsZero() {
		t.highest = uint32(seq)
	} else {
		if delta := int16(seq - uint16(t.highest)); delta > 0 {
			t.highest += uint32(delta)
		}
		// RFC 3550 A.8, with signed 32-bit timestamp wrap and a 90 kHz PS clock.
		d := now.Sub(t.arrival).Microseconds()*9/100 - int64(int32(ts-t.timestamp))
		if d < 0 {
			d = -d
		}
		j := max(t.jitter.Load(), 0)
		t.jitter.Store(j + d - ((j + 8) >> 4))
	}
	t.arrival, t.timestamp = now, ts
}

func (t *rtpTiming) reply(socket *udp.Listener, addr net.Addr, buf []byte, ssrc uint32, lost uint64) bool {
	now := time.Now()
	if now.Sub(t.lastReport) < 500*time.Millisecond {
		return false
	}
	var sr rtcp.SenderReport
	if sr.Unmarshal(buf) != nil || sr.SSRC != ssrc {
		return false
	}
	for t.localSSRC == 0 || t.localSSRC == ssrc {
		t.localSSRC = rand.Uint32()
	}
	lost -= t.baseLoss
	missing := lost - t.previousLoss
	rr := rtcp.ReceiverReport{SSRC: t.localSSRC, Reports: []rtcp.ReceptionReport{{
		SSRC: ssrc, LastSenderReport: uint32(sr.NTPTime >> 16),
		LastSequenceNumber: t.highest, Jitter: uint32(max(t.jitter.Load(), 0) >> 4),
		TotalLost:    uint32(min(lost, 0x7fffff)),
		FractionLost: uint8(min(255, missing*256/max(1, t.received+missing))),
	}}}
	raw, err := rr.Marshal()
	if err != nil {
		return false
	}
	if _, err = socket.WriteTo(raw, addr); err != nil {
		return false
	}
	t.previousLoss, t.received, t.lastReport = lost, 0, now
	return true
}
