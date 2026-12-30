// Package rtpsender contains a utility to send RTP packets.
package rtpsender

import (
	"sync"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/rtp"

	"github.com/bluenviron/gortsplib/v5/pkg/ntp"
)

// Sender is a utility to send RTP packets.
// It is in charge of:
// - counting sent packets
// - generating RTCP sender reports.
// - parsing incoming RTCP receiver reports.
type Sender struct {
	ClockRate       int
	Period          time.Duration
	TimeNow         func() time.Time
	WritePacketRTCP func(rtcp.Packet)

	mutex sync.RWMutex

	// data from RTP packets
	firstRTPPacketSent bool
	lastRTP            uint32
	lastNTP            time.Time
	lastSystem         time.Time
	localSSRC          uint32
	lastSequenceNumber uint16
	sent               uint64
	reportedLost       uint64
	octetCount         uint32

	timer   *time.Timer
	next    time.Time
	closed  bool
	reports sync.WaitGroup
}

// Initialize initializes a Sender.
func (rs *Sender) Initialize() {
	if rs.TimeNow == nil {
		rs.TimeNow = time.Now
	}
}

// Close cancels the timer and waits for an in-flight write.
func (rs *Sender) Close() {
	rs.mutex.Lock()
	rs.closed = true
	if rs.timer != nil && rs.timer.Stop() {
		rs.timer = nil
		rs.reports.Done()
	}
	rs.mutex.Unlock()
	rs.reports.Wait()
}

// A single timer owns one WaitGroup reference across all resets. Either
// Close stops a pending timer or its running callback releases the reference.
func (rs *Sender) sendReport() {
	rs.WritePacketRTCP(rs.report())

	rs.mutex.Lock()
	defer rs.mutex.Unlock()
	if rs.closed || rs.Period <= 0 {
		rs.timer = nil
		rs.reports.Done()
		return
	}

	// Start the periodic schedule after the first write. Keep its phase
	// across slow writes and skip missed ticks without overlapping callbacks.
	now := time.Now()
	if rs.next.IsZero() {
		rs.next = now.Add(rs.Period)
	} else {
		rs.next = rs.next.Add((now.Sub(rs.next)/rs.Period + 1) * rs.Period)
	}
	rs.timer.Reset(rs.next.Sub(now))
}

func (rs *Sender) report() rtcp.Packet {
	rs.mutex.RLock()
	defer rs.mutex.RUnlock()

	systemDiff := rs.TimeNow().Sub(rs.lastSystem)
	ntpTime := rs.lastNTP.Add(systemDiff)
	rtpTime := rs.lastRTP + uint32(systemDiff.Seconds()*float64(rs.ClockRate))

	return &rtcp.SenderReport{
		SSRC:        rs.localSSRC,
		NTPTime:     ntp.Encode(ntpTime),
		RTPTime:     rtpTime,
		PacketCount: uint32(rs.sent),
		OctetCount:  rs.octetCount,
	}
}

// Batch counts packets sharing the same NTP time. It is a value snapshot,
// with no reference to the packet data or to a particular Sender.
type Batch struct {
	count        uint64
	octets       uint32
	lastSequence uint16
	hasClock     bool
	timestamp    uint32
	ssrc         uint32
}

// Add includes a packet, keeping the last usable RTP clock mapping even
// when the last fragment itself does not provide one.
func (b *Batch) Add(pkt *rtp.Packet, ptsEqualsDTS bool) {
	b.AddFragment(pkt.SequenceNumber, len(pkt.Payload))
	if ptsEqualsDTS {
		b.hasClock = true
		b.timestamp = pkt.Timestamp
		b.ssrc = pkt.SSRC
	}
}

// AddFragment counts a payload without changing the RTP clock mapping.
func (b *Batch) AddFragment(seq uint16, size int) {
	b.count++
	b.octets += uint32(size)
	b.lastSequence = seq
}

// ProcessPacket extracts data from RTP packets.
func (rs *Sender) ProcessPacket(pkt *rtp.Packet, ntp time.Time, ptsEqualsDTS bool) {
	var batch Batch
	batch.Add(pkt, ptsEqualsDTS)
	rs.ProcessBatch(batch, ntp)
}

// ProcessBatch updates the report state once per batch, never across socket I/O.
func (rs *Sender) ProcessBatch(batch Batch, ntp time.Time) {
	if batch.count == 0 {
		return
	}

	rs.mutex.Lock()
	defer rs.mutex.Unlock()

	if batch.hasClock {
		isFirst := !rs.firstRTPPacketSent

		rs.firstRTPPacketSent = true
		rs.lastRTP = batch.timestamp
		rs.lastNTP = ntp
		rs.lastSystem = rs.TimeNow()
		rs.localSSRC = batch.ssrc

		if isFirst && rs.ClockRate != 0 && !rs.closed {
			rs.reports.Add(1)
			rs.timer = time.AfterFunc(0, rs.sendReport)
		}
	}

	rs.lastSequenceNumber = batch.lastSequence
	rs.sent += batch.count
	rs.octetCount += batch.octets
}

// ProcessReceptionReport extracts data from RTCP receiver reports.
func (rs *Sender) ProcessReceptionReport(report *rtcp.ReceptionReport) {
	rs.mutex.Lock()
	defer rs.mutex.Unlock()

	rs.reportedLost = uint64(report.TotalLost)
}

// Stats are statistics.
type Stats struct {
	// outbound RTP packets.
	Sent uint64
	// last sequence number of outbound RTP packets.
	LastSequenceNumber uint16
	// last RTP time of outbound RTP packets.
	LastRTP uint32
	// last NTP time of outbound RTP packets.
	LastNTP time.Time
	// outbound RTP packets reported as lost by the remote receiver.
	ReportedLost uint64

	// Deprecated: use Sent.
	TotalSent uint64
}

// Stats returns statistics.
func (rs *Sender) Stats() *Stats {
	rs.mutex.RLock()
	defer rs.mutex.RUnlock()

	if !rs.firstRTPPacketSent {
		return nil
	}

	return &Stats{
		Sent:               rs.sent,
		LastSequenceNumber: rs.lastSequenceNumber,
		LastRTP:            rs.lastRTP,
		LastNTP:            rs.lastNTP,
		ReportedLost:       rs.reportedLost,
		// deprecated
		TotalSent: rs.sent,
	}
}
