// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package rtpbuffer

import (
	"encoding/binary"
	"io"
	"sync"

	"github.com/pion/rtp"
)

const rtxSsrcByteLength = 2

// PacketFactory allows custom logic around the handle of RTP Packets before they added to the RTPBuffer.
// The NoOpPacketFactory doesn't copy packets, while the RetainablePacket will take a copy before adding.
type PacketFactory interface {
	NewPacket(header *rtp.Header, payload []byte, rtxSsrc uint32, rtxPayloadType uint8) (*RetainablePacket, error)
}

// PacketFactoryCopy is PacketFactory that takes a copy of packets when added to the RTPBuffer.
type PacketFactoryCopy struct {
	headerPool  *sync.Pool
	smallPool   *sync.Pool
	mediaPool   *sync.Pool
	payloadPool *sync.Pool
	release     func(*rtp.Header, *[]byte)
}

// Include the two-byte RTX prefix when selecting a bucket. Keep the
// original maximum for large payloads and non-video users.
const (
	smallPayloadLen = 512
	mediaPayloadLen = 1200
)

func payloadPool(size int) *sync.Pool {
	return &sync.Pool{New: func() any { buf := make([]byte, size); return &buf }}
}

func (m *PacketFactoryCopy) poolFor(size int) *sync.Pool {
	switch {
	case size <= smallPayloadLen:
		return m.smallPool
	case size <= mediaPayloadLen:
		return m.mediaPool
	default:
		return m.payloadPool
	}
}

// NewPacketFactoryCopy constructs a PacketFactory that takes a copy of packets when added to the RTPBuffer.
func NewPacketFactoryCopy() *PacketFactoryCopy {
	m := &PacketFactoryCopy{
		headerPool:  &sync.Pool{New: func() any { return &rtp.Header{} }},
		smallPool:   payloadPool(smallPayloadLen),
		mediaPool:   payloadPool(mediaPayloadLen),
		payloadPool: payloadPool(maxPayloadLen + rtxSsrcByteLength),
	}
	m.release = m.releasePacket
	return m
}

// NewPacket constructs a new RetainablePacket that can be added to the RTPBuffer.
// With an RTX SSRC and payload type, the packet is stored RTX-encapsulated but
// keeps the original sequence number, as the RTX sequence number is assigned
// each time the packet is retransmitted.
//
//nolint:cyclop
func (m *PacketFactoryCopy) NewPacket(
	header *rtp.Header, payload []byte, rtxSsrc uint32, rtxPayloadType uint8,
) (*RetainablePacket, error) {
	if len(payload) > maxPayloadLen {
		return nil, io.ErrShortBuffer
	}

	retainablePacket := &RetainablePacket{
		onRelease:      m.release,
		sequenceNumber: header.SequenceNumber,
		// new packets have retain count of 1
		count: 1,
	}

	var ok bool
	retainablePacket.header, ok = m.headerPool.Get().(*rtp.Header)
	if !ok {
		return nil, errFailedToCastHeaderPool
	}

	*retainablePacket.header = header.Clone()

	if payload != nil {
		need := len(payload)
		if rtxSsrc != 0 && rtxPayloadType != 0 {
			need += rtxSsrcByteLength
		}
		retainablePacket.buffer, ok = m.poolFor(need).Get().(*[]byte)
		if !ok {
			return nil, errFailedToCastPayloadPool
		}
		if rtxSsrc != 0 && rtxPayloadType != 0 {
			size := copy((*retainablePacket.buffer)[rtxSsrcByteLength:], payload)
			retainablePacket.payload = (*retainablePacket.buffer)[:size+rtxSsrcByteLength]
		} else {
			size := copy(*retainablePacket.buffer, payload)
			retainablePacket.payload = (*retainablePacket.buffer)[:size]
		}
	}

	if rtxSsrc != 0 && rtxPayloadType != 0 { //nolint:nestif
		if payload == nil {
			retainablePacket.buffer, ok = m.smallPool.Get().(*[]byte)
			if !ok {
				return nil, errFailedToCastPayloadPool
			}
			retainablePacket.payload = (*retainablePacket.buffer)[:rtxSsrcByteLength]
		}
		// Write the original sequence number at the beginning of the payload.
		binary.BigEndian.PutUint16(retainablePacket.payload, retainablePacket.header.SequenceNumber)

		// Rewrite the SSRC.
		retainablePacket.header.SSRC = rtxSsrc
		// Rewrite the payload type.
		retainablePacket.header.PayloadType = rtxPayloadType
		// Remove padding if present.
		if retainablePacket.header.Padding {
			// Older versions of pion/rtp didn't have the Header.PaddingSize field and as a workaround
			// users had to add padding to the payload. We need to handle this case here.
			if retainablePacket.header.PaddingSize == 0 && len(retainablePacket.payload) > 0 {
				paddingLength := int(retainablePacket.payload[len(retainablePacket.payload)-1])
				if paddingLength > len(retainablePacket.payload) {
					return nil, errPaddingOverflow
				}
				retainablePacket.payload = (*retainablePacket.buffer)[:len(retainablePacket.payload)-paddingLength]
			}

			retainablePacket.header.Padding = false
			retainablePacket.header.PaddingSize = 0
		}
	}

	return retainablePacket, nil
}

func (m *PacketFactoryCopy) releasePacket(header *rtp.Header, payload *[]byte) {
	*header = rtp.Header{}
	m.headerPool.Put(header)
	if payload != nil {
		m.poolFor(cap(*payload)).Put(payload)
	}
}

// PacketFactoryNoOp is a PacketFactory implementation that doesn't copy packets.
type PacketFactoryNoOp struct{}

// NewPacket constructs a new RetainablePacket that can be added to the RTPBuffer.
func (f *PacketFactoryNoOp) NewPacket(
	header *rtp.Header, payload []byte, _ uint32, _ uint8,
) (*RetainablePacket, error) {
	return &RetainablePacket{
		onRelease:      f.releasePacket,
		count:          1,
		header:         header,
		payload:        payload,
		sequenceNumber: header.SequenceNumber,
	}, nil
}

func (f *PacketFactoryNoOp) releasePacket(_ *rtp.Header, _ *[]byte) {
	// no-op
}

// PacketFactorySharedPayload clones only the RTP header and retains the
// caller's immutable payload slice without copying. RTX encapsulation is
// deferred to actual retransmissions.
type PacketFactorySharedPayload struct {
	headerPool *sync.Pool
	release    func(*rtp.Header, *[]byte)
}

// NewPacketFactorySharedPayload constructs a PacketFactory for immutable payloads.
func NewPacketFactorySharedPayload() *PacketFactorySharedPayload {
	m := &PacketFactorySharedPayload{
		headerPool: &sync.Pool{New: func() any { return &rtp.Header{} }},
	}
	m.release = m.releasePacket
	return m
}

// NewPacket retains the immutable payload slice and copies the RTP header
// while reusing the pooled header's Extensions backing array.
func (m *PacketFactorySharedPayload) NewPacket(
	header *rtp.Header, payload []byte, _ uint32, _ uint8,
) (*RetainablePacket, error) {
	if len(payload) > maxPayloadLen {
		return nil, io.ErrShortBuffer
	}

	hdr, ok := m.headerPool.Get().(*rtp.Header)
	if !ok {
		return nil, errFailedToCastHeaderPool
	}
	exts := hdr.Extensions[:0]
	csrc := hdr.CSRC[:0]
	*hdr = *header
	if len(header.CSRC) != 0 {
		hdr.CSRC = append(csrc, header.CSRC...)
	} else {
		hdr.CSRC = csrc
	}
	if len(header.Extensions) != 0 {
		hdr.Extensions = append(exts, header.Extensions...)
	} else {
		hdr.Extensions = exts
	}

	return &RetainablePacket{
		onRelease:      m.release,
		count:          1,
		header:         hdr,
		payload:        payload,
		sequenceNumber: header.SequenceNumber,
	}, nil
}

func (m *PacketFactorySharedPayload) releasePacket(header *rtp.Header, _ *[]byte) {
	clear(header.Extensions)
	exts := header.Extensions[:0]
	csrc := header.CSRC[:0]
	*header = rtp.Header{
		CSRC:       csrc,
		Extensions: exts,
	}
	m.headerPool.Put(header)
}
