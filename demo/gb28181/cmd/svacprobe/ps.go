//go:build gb35114

package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
)

// GB/T 28181-2022 Annex C. Use the PSM, never the PES stream ID alone,
// to decide whether a sample contains SVAC video.
func svacID(b []byte) (byte, error) {
	if len(b) < 10 || b[0]&0x80 == 0 {
		return 0, errors.New("missing current program stream map")
	}
	b = b[:len(b)-4] // CRC is outside the descriptor list
	pos := 4 + int(binary.BigEndian.Uint16(b[2:]))
	if pos+2 > len(b) || int(binary.BigEndian.Uint16(b[pos:])) != len(b)-pos-2 {
		return 0, errors.New("invalid program stream map length")
	}
	var id byte
	for b = b[pos+2:]; len(b) != 0; {
		if len(b) < 4 {
			return 0, errors.New("incomplete stream descriptor")
		}
		size := 4 + int(binary.BigEndian.Uint16(b[2:]))
		if size > len(b) {
			return 0, errors.New("invalid stream descriptor length")
		}
		if b[1] >= 0xe0 && b[1] <= 0xef {
			if id != 0 || b[0] != 0x80 {
				return 0, errors.New("expected one SVAC video track (stream_type 0x80)")
			}
			id = b[1]
		}
		b = b[size:]
	}
	if id == 0 {
		return 0, errors.New("missing SVAC video track")
	}
	return id, nil
}

// Extract only length-delimited video PES payloads. An SVAC start code
// can look like a PS packet boundary, so never guess a missing PES length.
func extractPS(b []byte) ([]byte, error) {
	if !bytes.HasPrefix(b, []byte{0, 0, 1, 0xba}) {
		return nil, errors.New("expected MPEG-2 PS pack start")
	}
	var video byte
	var es []byte
	for len(b) != 0 {
		if len(b) < 4 || !bytes.HasPrefix(b, startCode) {
			return nil, errors.New("invalid PS start code")
		}
		id := b[3]
		switch id {
		case 0xba:
			if len(b) < 14 || b[4]&0xc0 != 0x40 || 14+int(b[13]&7) > len(b) {
				return nil, errors.New("invalid MPEG-2 pack header")
			}
			b = b[14+int(b[13]&7):]
			continue
		case 0xb9:
			if len(b) != 4 {
				return nil, errors.New("unexpected data after program end")
			}
			return es, nil
		}
		if id < 0xbb || len(b) < 6 {
			return nil, errors.New("invalid PS packet header")
		}
		n := int(binary.BigEndian.Uint16(b[4:]))
		if n == 0 || n > len(b)-6 {
			return nil, fmt.Errorf("missing or invalid length for PS packet 0x%02x", id)
		}
		payload := b[6 : 6+n]
		b = b[6+n:]
		switch {
		case id == 0xbc:
			next, err := svacID(payload)
			if err != nil {
				return nil, err
			}
			if video != 0 && next != video {
				return nil, errors.New("video stream ID changed during sample")
			}
			video = next
		case id >= 0xe0 && id <= 0xef:
			if id != video {
				return nil, errors.New("video PES without matching SVAC map")
			}
			if len(payload) < 3 || payload[0]&0xf0 != 0x80 || int(payload[2])+3 > len(payload) {
				return nil, errors.New("invalid or scrambled PES header")
			}
			es = append(es, payload[3+int(payload[2]):]...)
		}
	}
	return es, nil
}
