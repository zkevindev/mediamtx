package live

import (
	"sync"
	"time"

	"github.com/datarhei/gosrt/circular"
	"github.com/datarhei/gosrt/congestion"
	"github.com/datarhei/gosrt/packet"
)

// SendConfig is the configuration for the liveSend congestion control
type SendConfig struct {
	InitialSequenceNumber circular.Number
	DropThreshold         uint64
	MaxBW                 int64
	InputBW               int64
	MinInputBW            int64
	OverheadBW            int64
	OnDeliver             func(p packet.Packet)
}

type pktQueue struct {
	items []packet.Packet
	head  int
	count int
}

func (q *pktQueue) len() int {
	return q.count
}

func (q *pktQueue) front() packet.Packet {
	if q.count == 0 {
		return nil
	}
	return q.items[q.head]
}

func (q *pktQueue) back() packet.Packet {
	if q.count == 0 {
		return nil
	}
	return q.items[(q.head+q.count-1)&(len(q.items)-1)]
}

func (q *pktQueue) at(i int) packet.Packet {
	return q.items[(q.head+i)&(len(q.items)-1)]
}

func (q *pktQueue) pushBack(p packet.Packet) {
	if q.count == len(q.items) {
		newCap := len(q.items) * 2
		if newCap < 16 {
			newCap = 16
		}
		nb := make([]packet.Packet, newCap)
		if q.count > 0 {
			n := copy(nb, q.items[q.head:])
			copy(nb[n:], q.items[:q.head])
		}
		q.items = nb
		q.head = 0
	}
	q.items[(q.head+q.count)&(len(q.items)-1)] = p
	q.count++
}

func (q *pktQueue) popFront() packet.Packet {
	p := q.items[q.head]
	q.items[q.head] = nil
	q.head = (q.head + 1) & (len(q.items) - 1)
	q.count--
	return p
}

func (q *pktQueue) reset() {
	clear(q.items)
	q.head = 0
	q.count = 0
}

// sender implements the Sender interface
type sender struct {
	nextSequenceNumber circular.Number
	dropThreshold      uint64

	packetList pktQueue
	lossList   pktQueue
	lock       sync.RWMutex

	avgPayloadSize float64 // bytes
	pktSndPeriod   float64 // microseconds
	maxBW          float64 // bytes/s
	inputBW        float64 // bytes/s
	overheadBW     float64 // percent

	statistics congestion.SendStats

	probeTime uint64

	rate struct {
		period uint64 // microseconds
		last   uint64

		bytes        uint64
		bytesSent    uint64
		bytesRetrans uint64

		estimatedInputBW float64 // bytes/s
		estimatedSentBW  float64 // bytes/s

		pktLossRate float64
	}

	deliver func(p packet.Packet)
}

// NewSender takes a SendConfig and returns a new Sender
func NewSender(config SendConfig) congestion.Sender {
	s := &sender{
		nextSequenceNumber: config.InitialSequenceNumber,
		dropThreshold:      config.DropThreshold,

		avgPayloadSize: packet.MAX_PAYLOAD_SIZE, //  5.1.2. SRT's Default LiveCC Algorithm
		maxBW:          float64(config.MaxBW),
		inputBW:        float64(config.InputBW),
		overheadBW:     float64(config.OverheadBW),

		deliver: config.OnDeliver,
	}

	if s.deliver == nil {
		s.deliver = func(p packet.Packet) {}
	}

	s.maxBW = 128 * 1024 * 1024 // 1 Gbit/s
	s.pktSndPeriod = (s.avgPayloadSize + 16) * 1_000_000 / s.maxBW

	s.rate.period = uint64(time.Second.Microseconds())
	s.rate.last = 0

	return s
}

func (s *sender) Stats() congestion.SendStats {
	s.lock.Lock()
	defer s.lock.Unlock()

	s.statistics.UsPktSndPeriod = s.pktSndPeriod
	s.statistics.BytePayload = uint64(s.avgPayloadSize)
	s.statistics.MsBuf = 0

	if s.lossList.len() > 0 {
		s.statistics.MsBuf = (s.lossList.back().Header().PktTsbpdTime - s.lossList.front().Header().PktTsbpdTime) / 1_000
	}

	s.statistics.MbpsEstimatedInputBandwidth = s.rate.estimatedInputBW * 8 / 1024 / 1024
	s.statistics.MbpsEstimatedSentBandwidth = s.rate.estimatedSentBW * 8 / 1024 / 1024

	s.statistics.PktLossRate = s.rate.pktLossRate

	return s.statistics
}

func (s *sender) Flush() {
	s.lock.Lock()
	defer s.lock.Unlock()

	s.packetList.reset()
	s.lossList.reset()
}

func (s *sender) Push(p packet.Packet) {
	s.lock.Lock()
	defer s.lock.Unlock()

	if p == nil {
		return
	}

	// Give to the packet a sequence number
	p.Header().PacketSequenceNumber = s.nextSequenceNumber
	p.Header().PacketPositionFlag = packet.SinglePacket
	p.Header().OrderFlag = false
	p.Header().MessageNumber = 1

	s.nextSequenceNumber = s.nextSequenceNumber.Inc()

	pktLen := p.Len()

	s.statistics.PktBuf++
	s.statistics.ByteBuf += pktLen

	// Input bandwidth calculation
	s.rate.bytes += pktLen

	p.Header().Timestamp = uint32(p.Header().PktTsbpdTime & uint64(packet.MAX_TIMESTAMP))

	// Every 16th and 17th packet should be sent at the same time in order
	// for the receiver to determine the link capacity. Not really well
	// documented in the specs.
	// PktTsbpdTime is used for the timing of sending the packets. Here we
	// can modify it because it has already been used to set the packet's
	// timestamp.
	probe := p.Header().PacketSequenceNumber.Val() & 0xF
	if probe == 0 {
		s.probeTime = p.Header().PktTsbpdTime
	} else if probe == 1 {
		p.Header().PktTsbpdTime = s.probeTime
	}

	s.packetList.pushBack(p)

	s.statistics.PktFlightSize = uint64(s.packetList.len())
}

func (s *sender) Tick(now uint64) {
	// Deliver packets whose PktTsbpdTime is ripe
	s.lock.Lock()
	defer s.lock.Unlock()

	for s.packetList.len() > 0 {
		p := s.packetList.front()
		if p.Header().PktTsbpdTime > now {
			break
		}
		s.statistics.Pkt++
		s.statistics.PktUnique++

		pktLen := p.Len()

		s.statistics.Byte += pktLen
		s.statistics.ByteUnique += pktLen

		s.statistics.UsSndDuration += uint64(s.pktSndPeriod)

		//  5.1.2. SRT's Default LiveCC Algorithm
		s.avgPayloadSize = 0.875*s.avgPayloadSize + 0.125*float64(pktLen)

		s.rate.bytesSent += pktLen

		s.deliver(p)
		s.lossList.pushBack(s.packetList.popFront())
	}

	for s.lossList.len() > 0 {
		p := s.lossList.front()
		if p.Header().PktTsbpdTime+s.dropThreshold > now {
			break
		}
		pktLen := p.Len()
		// Dropped packet because too old
		s.statistics.PktDrop++
		s.statistics.PktLoss++
		s.statistics.ByteDrop += pktLen
		s.statistics.ByteLoss += pktLen

		s.statistics.PktBuf--
		s.statistics.ByteBuf -= pktLen

		s.lossList.popFront()

		// This packet has been dropped and we don't need it anymore
		p.Decommission()
	}

	tdiff := now - s.rate.last

	if tdiff > s.rate.period {
		s.rate.estimatedInputBW = float64(s.rate.bytes) / (float64(tdiff) / 1000 / 1000)
		s.rate.estimatedSentBW = float64(s.rate.bytesSent) / (float64(tdiff) / 1000 / 1000)
		if s.rate.bytesSent != 0 {
			s.rate.pktLossRate = float64(s.rate.bytesRetrans) / float64(s.rate.bytesSent) * 100
		} else {
			s.rate.pktLossRate = 0
		}

		s.rate.bytes = 0
		s.rate.bytesSent = 0
		s.rate.bytesRetrans = 0

		s.rate.last = now
	}
}

func (s *sender) ACK(sequenceNumber circular.Number) {
	s.lock.Lock()
	defer s.lock.Unlock()

	for s.lossList.len() > 0 {
		p := s.lossList.front()
		if !p.Header().PacketSequenceNumber.Lt(sequenceNumber) {
			break
		}

		s.statistics.PktBuf--
		s.statistics.ByteBuf -= p.Len()

		s.lossList.popFront()

		// This packet has been ACK'd and we don't need it anymore
		p.Decommission()
	}

	s.pktSndPeriod = (s.avgPayloadSize + 16) * 1000000 / s.maxBW
}

func (s *sender) NAK(sequenceNumbers []circular.Number) {
	if len(sequenceNumbers) == 0 {
		return
	}

	s.lock.Lock()
	defer s.lock.Unlock()

	for idx := s.lossList.len() - 1; idx >= 0; idx-- {
		p := s.lossList.at(idx)

		for i := 0; i < len(sequenceNumbers); i += 2 {
			if p.Header().PacketSequenceNumber.Gte(sequenceNumbers[i]) && p.Header().PacketSequenceNumber.Lte(sequenceNumbers[i+1]) {
				s.statistics.PktRetrans++
				s.statistics.Pkt++
				s.statistics.PktLoss++

				s.statistics.ByteRetrans += p.Len()
				s.statistics.Byte += p.Len()
				s.statistics.ByteLoss += p.Len()

				//  5.1.2. SRT's Default LiveCC Algorithm
				s.avgPayloadSize = 0.875*s.avgPayloadSize + 0.125*float64(p.Len())

				s.rate.bytesSent += p.Len()
				s.rate.bytesRetrans += p.Len()

				p.Header().RetransmittedPacketFlag = true
				s.deliver(p)
			}
		}
	}
}

func (s *sender) SetDropThreshold(threshold uint64) {
	s.lock.Lock()
	defer s.lock.Unlock()

	s.dropThreshold = threshold
}
