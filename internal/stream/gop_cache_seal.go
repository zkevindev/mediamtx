package stream

import (
	"bytes"
	"encoding/binary"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"weak"

	"github.com/pion/rtp"

	"github.com/bluenviron/mediamtx/internal/unit"
)

const (
	sealedFallback uint8 = iota
	sealedH264
	sealedH265
	sealedAAC
	sealedG711
)

const (
	sealedFlagSingleAVCC uint8 = 1 << iota
	sealedFlagHasFrag
	sealedFlagDeferredFrag
	sealedFlagHasTail
	sealedFlagHasRTP
	sealedFlagRTPMatchesFirst
	sealedFlagRTPMarker
	sealedFlagVideoPacketized
)

type sealedEntry struct {
	format       *streamFormat
	dts          int64
	hasVideoMeta bool
	randomAccess bool
	pts          int64
	ntp          time.Time
	size         uint64

	off       uint32
	length    uint32
	naluOff   uint32
	naluCount uint32

	rtpOff uint32
	rtpLen uint32

	ssrc      uint32
	timestamp uint32
	seq       uint16
	rtpPT     uint8
	kind      uint8
	flags     uint8

	// Deferred video fragmentation or compacted FU-end tail metadata.
	fragMaxSize uint16
	fragCount   uint16
	fragSize    uint32
	tailPrefix  [3]byte
	tailN       uint8
}

// sealedGOP stores an immutable GOP block in a tightly packed, ref-counted
// off-heap slab (on Unix) plus compact metadata. Off-heap storage avoids Go GC
// heap doubling and size-class fragmentation while retaining multi-GOP history.
// Restored units always copy payload bytes onto the Go heap before escaping,
// so no caller can ever retain a dangling pointer into the slab.
type sealedGOP struct {
	data     []byte
	mapped   bool
	refs     atomic.Int32
	cleanup  runtime.Cleanup
	lengths  []uint32
	entries  []sealedEntry
	fallback []gopEntry

	mu          sync.Mutex
	sharedAVCC  []weak.Pointer[unit.Unit]
	sharedRTP   []weak.Pointer[unit.Unit]
	sharedDefer []weak.Pointer[unit.Unit]
}

func (s *sealedGOP) retain() {
	if s != nil {
		s.refs.Add(1)
	}
}

func (s *sealedGOP) release() {
	if s == nil {
		return
	}
	if s.refs.Add(-1) == 0 && s.mapped {
		s.cleanup.Stop()
		freeSlab(s.data)
		s.data = nil
		s.mapped = false
	}
}

func releaseGroups(groups []cachedGOP) {
	for i := range groups {
		for _, block := range groups[i].sealed {
			block.release()
		}
		groups[i].sealed = nil
	}
}

func isSimpleRTP(p *rtp.Packet) bool {
	//nolint:staticcheck // Packets with legacy Raw storage must use the lossless fallback.
	return p != nil && !p.Extension && !p.Padding && len(p.CSRC) == 0 && p.Raw == nil && p.Version == 2
}

func sealGOP(entries []gopEntry) *sealedGOP {
	var dataSize int
	var lengthsCount int
	var fallbackCount int

	// First pass: calculate exact buffer sizes so each backing array allocates once.
	for i := range entries {
		e := &entries[i]
		u := e.unit
		if u == nil {
			fallbackCount++
			continue
		}

		rtpOK := len(u.RTPPackets) == 0 || (len(u.RTPPackets) == 1 && isSimpleRTP(u.RTPPackets[0]))
		if rtpOK && e.fragments != nil && e.fragments.tail != nil {
			rtpOK = isSimpleRTP(&e.fragments.tail.packet) && e.fragments.tail.packet.SSRC == e.fragments.ssrc
		}
		if rtpOK && e.fragments != nil && len(u.RTPPackets) == 1 {
			pkt := u.RTPPackets[0]
			rtpOK = pkt.SSRC == e.fragments.ssrc && pkt.Timestamp == e.fragments.timestamp &&
				pkt.SequenceNumber == e.fragments.seq
		}
		if !rtpOK {
			fallbackCount++
			continue
		}

		switch p := u.Payload.(type) {
		case unit.PayloadH264:
			if len(p) == 1 && len(p[0]) > 0 {
				dataSize += 4 + len(p[0])
			} else {
				lengthsCount += len(p)
				for _, nalu := range p {
					dataSize += len(nalu)
				}
			}
			if len(u.RTPPackets) == 1 {
				pkt := u.RTPPackets[0]
				if len(p) != 1 || !bytes.Equal(pkt.Payload, p[0]) {
					dataSize += len(pkt.Payload)
				}
			}
		case unit.PayloadH265:
			if len(p) == 1 && len(p[0]) > 0 {
				dataSize += 4 + len(p[0])
			} else {
				lengthsCount += len(p)
				for _, nalu := range p {
					dataSize += len(nalu)
				}
			}
			if len(u.RTPPackets) == 1 {
				pkt := u.RTPPackets[0]
				if len(p) != 1 || !bytes.Equal(pkt.Payload, p[0]) {
					dataSize += len(pkt.Payload)
				}
			}
		case unit.PayloadMPEG4Audio:
			if len(p) > 1 {
				lengthsCount += len(p)
			}
			for _, au := range p {
				dataSize += len(au)
			}
			if len(u.RTPPackets) == 1 {
				dataSize += len(u.RTPPackets[0].Payload)
			}
		case unit.PayloadG711:
			dataSize += len(p)
			if len(u.RTPPackets) == 1 {
				pkt := u.RTPPackets[0]
				if !bytes.Equal(pkt.Payload, p) {
					dataSize += len(pkt.Payload)
				}
			}
		default:
			fallbackCount++
		}
	}

	s := &sealedGOP{
		entries: make([]sealedEntry, len(entries)),
	}
	s.refs.Store(1)
	if dataSize > 0 {
		s.data, s.mapped = allocSlab(dataSize)
		if s.mapped {
			s.cleanup = runtime.AddCleanup(s, freeSlab, s.data)
		}
	}
	if lengthsCount > 0 {
		s.lengths = make([]uint32, 0, lengthsCount)
	}
	if fallbackCount > 0 {
		s.fallback = make([]gopEntry, 0, fallbackCount)
	}

	pos := 0
	for i := range entries {
		e := &entries[i]
		u := e.unit
		se := sealedEntry{
			format: e.format,
			size:   e.size,
		}
		if u == nil || len(u.RTPPackets) > 1 || (len(u.RTPPackets) == 1 && !isSimpleRTP(u.RTPPackets[0])) ||
			(e.fragments != nil && e.fragments.tail != nil &&
				(!isSimpleRTP(&e.fragments.tail.packet) || e.fragments.tail.packet.SSRC != e.fragments.ssrc)) ||
			(e.fragments != nil && len(u.RTPPackets) == 1 &&
				(u.RTPPackets[0].SSRC != e.fragments.ssrc ||
					u.RTPPackets[0].Timestamp != e.fragments.timestamp ||
					u.RTPPackets[0].SequenceNumber != e.fragments.seq)) {
			se.kind = sealedFallback
			se.off = uint32(len(s.fallback))
			s.fallback = append(s.fallback, *e)
			s.entries[i] = se
			continue
		}

		se.pts = u.PTS
		se.dts, se.hasVideoMeta, se.randomAccess = u.DTS, u.HasVideoMeta, u.RandomAccess
		se.ntp = u.NTP
		if u.VideoPacketized {
			se.flags |= sealedFlagVideoPacketized
		}

		var au [][]byte
		switch p := u.Payload.(type) {
		case unit.PayloadH264:
			se.kind = sealedH264
			au = p
		case unit.PayloadH265:
			se.kind = sealedH265
			au = p
		case unit.PayloadMPEG4Audio:
			se.kind = sealedAAC
			se.off = uint32(pos)
			se.naluCount = uint32(len(p))
			if len(p) > 1 {
				se.naluOff = uint32(len(s.lengths))
			}
			for _, frame := range p {
				copy(s.data[pos:], frame)
				pos += len(frame)
				if len(p) > 1 {
					s.lengths = append(s.lengths, uint32(len(frame)))
				}
			}
			se.length = uint32(pos) - se.off
			if len(u.RTPPackets) == 1 {
				pkt := u.RTPPackets[0]
				se.flags |= sealedFlagHasRTP
				if pkt.Marker {
					se.flags |= sealedFlagRTPMarker
				}
				se.rtpPT = pkt.PayloadType
				se.seq = pkt.SequenceNumber
				se.timestamp = pkt.Timestamp
				se.ssrc = pkt.SSRC
				se.rtpOff = uint32(pos)
				se.rtpLen = uint32(len(pkt.Payload))
				copy(s.data[pos:], pkt.Payload)
				pos += len(pkt.Payload)
			}
			s.entries[i] = se
			continue
		case unit.PayloadG711:
			se.kind = sealedG711
			se.off = uint32(pos)
			se.length = uint32(len(p))
			copy(s.data[pos:], p)
			pos += len(p)
			if len(u.RTPPackets) == 1 {
				pkt := u.RTPPackets[0]
				se.flags |= sealedFlagHasRTP
				if pkt.Marker {
					se.flags |= sealedFlagRTPMarker
				}
				se.rtpPT = pkt.PayloadType
				se.seq = pkt.SequenceNumber
				se.timestamp = pkt.Timestamp
				se.ssrc = pkt.SSRC
				if bytes.Equal(pkt.Payload, p) {
					se.flags |= sealedFlagRTPMatchesFirst
				} else {
					se.rtpOff = uint32(pos)
					se.rtpLen = uint32(len(pkt.Payload))
					copy(s.data[pos:], pkt.Payload)
					pos += len(pkt.Payload)
				}
			}
			s.entries[i] = se
			continue
		default:
			se.kind = sealedFallback
			se.off = uint32(len(s.fallback))
			s.fallback = append(s.fallback, *e)
			s.entries[i] = se
			continue
		}

		// Video (H264 / H265)
		se.off = uint32(pos)
		se.naluCount = uint32(len(au))
		if len(au) == 1 && len(au[0]) > 0 {
			se.flags |= sealedFlagSingleAVCC
			binary.BigEndian.PutUint32(s.data[pos:], uint32(len(au[0])))
			copy(s.data[pos+4:], au[0])
			pos += 4 + len(au[0])
			se.length = uint32(len(au[0]))
		} else {
			se.naluOff = uint32(len(s.lengths))
			for _, nalu := range au {
				copy(s.data[pos:], nalu)
				pos += len(nalu)
				s.lengths = append(s.lengths, uint32(len(nalu)))
			}
			se.length = uint32(pos) - se.off
		}

		if f := u.VideoFragments; f != nil {
			se.flags |= sealedFlagDeferredFrag | sealedFlagHasFrag
			se.ssrc = f.SSRC
			se.timestamp = f.Timestamp
			se.seq = f.Sequence
			se.fragMaxSize = uint16(f.PayloadMaxSize)
			se.fragCount = uint16(f.Count)
			se.fragSize = uint32(f.Size)
		} else if e.fragments != nil {
			se.flags |= sealedFlagHasFrag
			se.ssrc = e.fragments.ssrc
			se.timestamp = e.fragments.timestamp
			se.seq = e.fragments.seq
			if tail := e.fragments.tail; tail != nil {
				se.flags |= sealedFlagHasTail
				if tail.packet.Marker {
					se.flags |= sealedFlagRTPMarker
				}
				se.rtpPT = tail.packet.PayloadType
				se.tailPrefix = tail.prefix
				se.tailN = uint8(tail.n)
				se.rtpLen = uint32(len(tail.packet.Payload))
				se.fragSize = tail.packet.Timestamp
				se.fragCount = tail.packet.SequenceNumber
			}
		}

		if len(u.RTPPackets) == 1 {
			pkt := u.RTPPackets[0]
			se.flags |= sealedFlagHasRTP
			if pkt.Marker {
				se.flags |= sealedFlagRTPMarker
			}
			se.rtpPT = pkt.PayloadType
			if se.flags&sealedFlagHasFrag == 0 {
				se.seq = pkt.SequenceNumber
				se.timestamp = pkt.Timestamp
				se.ssrc = pkt.SSRC
			}
			if len(au) == 1 && bytes.Equal(pkt.Payload, au[0]) {
				se.flags |= sealedFlagRTPMatchesFirst
			} else {
				se.rtpOff = uint32(pos)
				se.rtpLen = uint32(len(pkt.Payload))
				copy(s.data[pos:], pkt.Payload)
				pos += len(pkt.Payload)
			}
		}

		s.entries[i] = se
	}

	return s
}

// copySlice materializes a Go-heap copy when backed by an off-heap mmap slab
// so that returned units never alias unmappable memory.
func (s *sealedGOP) copySlice(off, length uint32) []byte {
	src := s.data[off : off+length]
	if !s.mapped {
		return src
	}
	dst := make([]byte, length)
	copy(dst, src)
	return dst
}

func (s *sealedGOP) lookupShared(cache *[]weak.Pointer[unit.Unit], idx int) *unit.Unit {
	s.mu.Lock()
	defer s.mu.Unlock()
	if idx < len(*cache) {
		return (*cache)[idx].Value()
	}
	return nil
}

func (s *sealedGOP) storeShared(cache *[]weak.Pointer[unit.Unit], idx int, u *unit.Unit) *unit.Unit {
	s.mu.Lock()
	defer s.mu.Unlock()
	if *cache == nil {
		*cache = make([]weak.Pointer[unit.Unit], len(s.entries))
	}
	if prev := (*cache)[idx].Value(); prev != nil {
		return prev
	}
	(*cache)[idx] = weak.Make(u)
	return u
}

func (s *sealedGOP) restore(idx int, r *Reader) (*unit.Unit, error) {
	se := &s.entries[idx]
	if se.kind == sealedFallback {
		return s.fallback[se.off].restore(r)
	}

	// Share Go-heap materialized units across simultaneous multi-GOP replay bursts
	// via weak pointers so concurrent readers avoid redundant copies and packetization.
	var cache *[]weak.Pointer[unit.Unit]
	if se.kind == sealedH264 || se.kind == sealedH265 {
		switch {
		case r.FragmentedVideo && r.enqueue != nil && se.flags&sealedFlagDeferredFrag != 0:
			cache = &s.sharedDefer
		case r.AVCCVideo:
			cache = &s.sharedAVCC
		case r.SharedVideoRTP && se.flags&sealedFlagHasFrag != 0:
			cache = &s.sharedRTP
		}
		if cache != nil {
			if u := s.lookupShared(cache, idx); u != nil {
				return u, nil
			}
		}
	}

	u := &unit.Unit{
		PTS:             se.pts,
		DTS:             se.dts,
		HasVideoMeta:    se.hasVideoMeta,
		RandomAccess:    se.randomAccess,
		NTP:             se.ntp,
		VideoPacketized: se.flags&sealedFlagVideoPacketized != 0,
	}

	switch se.kind {
	case sealedH264, sealedH265:
		var au [][]byte
		if se.flags&sealedFlagSingleAVCC != 0 {
			full := s.copySlice(se.off, 4+se.length)
			au = [][]byte{full[4:]}
			u.SetSingleAVCC(full)
		} else if se.naluCount > 0 {
			raw := s.copySlice(se.off, se.length)
			au = make([][]byte, se.naluCount)
			cur := uint32(0)
			for j := range se.naluCount {
				n := s.lengths[se.naluOff+j]
				au[j] = raw[cur : cur+n]
				cur += n
			}
		}
		if se.kind == sealedH264 {
			u.Payload = unit.PayloadH264(au)
		} else {
			u.Payload = unit.PayloadH265(au)
		}

		if se.flags&sealedFlagDeferredFrag != 0 {
			u.VideoFragments = &unit.VideoFragments{
				NALU:           au[0],
				PayloadMaxSize: int(se.fragMaxSize),
				Count:          int(se.fragCount),
				Size:           int(se.fragSize),
				SSRC:           se.ssrc,
				Timestamp:      se.timestamp,
				Sequence:       se.seq,
			}
			if r.FragmentedVideo && r.enqueue != nil {
				return s.storeShared(cache, idx, u), nil
			}
		}

		if se.flags&sealedFlagHasRTP != 0 {
			var payload []byte
			if se.flags&sealedFlagRTPMatchesFirst != 0 {
				payload = au[0]
			} else {
				payload = s.copySlice(se.rtpOff, se.rtpLen)
			}
			u.RTPPackets = []*rtp.Packet{{
				Version:        2,
				Marker:         se.flags&sealedFlagRTPMarker != 0,
				PayloadType:    se.rtpPT,
				SequenceNumber: se.seq,
				Timestamp:      se.timestamp,
				SSRC:           se.ssrc,
				Payload:        payload,
			}}
		}

		if se.flags&sealedFlagHasFrag == 0 || r.AVCCVideo || (!r.SharedVideoRTP && len(u.RTPPackets) != 0) {
			if cache != nil {
				return s.storeShared(cache, idx, u), nil
			}
			return u, nil
		}

		if !r.SharedVideoRTP && se.flags&sealedFlagHasTail != 0 {
			last := au[len(au)-1]
			tailPayload := last[len(last)-int(se.rtpLen):]
			buf := make([]byte, int(se.tailN)+len(tailPayload))
			copy(buf, se.tailPrefix[:se.tailN])
			copy(buf[se.tailN:], tailPayload)
			u.RTPPackets = []*rtp.Packet{{
				Version:        2,
				Marker:         se.flags&sealedFlagRTPMarker != 0,
				PayloadType:    se.rtpPT,
				SequenceNumber: se.fragCount,
				Timestamp:      se.fragSize,
				SSRC:           se.ssrc,
				Payload:        buf,
			}}
			return u, nil
		}

		ssrc, seq := se.ssrc, se.seq
		enc, err := newRTPEncoder(se.format.outFormat, se.format.rtspRTPMaxPayloadSize, &ssrc, &seq)
		if err != nil {
			return nil, err
		}
		u.VideoFragments = nil
		u.VideoPacketized = true
		u.RTPPackets, err = enc.encode(u.Payload)
		if err != nil {
			return nil, err
		}
		for _, p := range u.RTPPackets {
			p.Timestamp += se.timestamp
		}
		if cache != nil {
			return s.storeShared(cache, idx, u), nil
		}
		return u, nil

	case sealedAAC:
		raw := s.copySlice(se.off, se.length)
		var aus unit.PayloadMPEG4Audio
		if se.naluCount == 1 {
			aus = unit.PayloadMPEG4Audio{raw}
		} else if se.naluCount > 1 {
			aus = make(unit.PayloadMPEG4Audio, se.naluCount)
			cur := uint32(0)
			for j := range se.naluCount {
				n := s.lengths[se.naluOff+j]
				aus[j] = raw[cur : cur+n]
				cur += n
			}
		}
		u.Payload = aus
		if se.flags&sealedFlagHasRTP != 0 {
			u.RTPPackets = []*rtp.Packet{{
				Version:        2,
				Marker:         se.flags&sealedFlagRTPMarker != 0,
				PayloadType:    se.rtpPT,
				SequenceNumber: se.seq,
				Timestamp:      se.timestamp,
				SSRC:           se.ssrc,
				Payload:        s.copySlice(se.rtpOff, se.rtpLen),
			}}
		}
		return u, nil

	case sealedG711:
		data := s.copySlice(se.off, se.length)
		u.Payload = unit.PayloadG711(data)
		if se.flags&sealedFlagHasRTP != 0 {
			payload := data
			if se.flags&sealedFlagRTPMatchesFirst == 0 {
				payload = s.copySlice(se.rtpOff, se.rtpLen)
			}
			u.RTPPackets = []*rtp.Packet{{
				Version:        2,
				Marker:         se.flags&sealedFlagRTPMarker != 0,
				PayloadType:    se.rtpPT,
				SequenceNumber: se.seq,
				Timestamp:      se.timestamp,
				SSRC:           se.ssrc,
				Payload:        payload,
			}}
		}
		return u, nil
	}

	return u, nil
}
