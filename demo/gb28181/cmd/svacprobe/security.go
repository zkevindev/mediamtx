//go:build gb35114

package main

import (
	"errors"
	"fmt"
)

// Optional experimental layout based on NanGBD-Android's gm_codec.cpp.
// Only the non-spatial authentication form is supported. Do not retain
// opaque fields, key material, certificate or camera identifiers.
type securityDetails struct {
	Layout         string           `json:"layout"`
	Parameters     []parameters     `json:"parameters,omitempty"`
	Authentication []authentication `json:"authentication,omitempty"`
	Truncated      bool             `json:"truncated,omitempty"`
}

type parameters struct {
	NAL               int  `json:"nal"`
	Encryption        bool `json:"encryption"`
	Authentication    bool `json:"authentication"`
	EncryptionType    int  `json:"encryptionType"`
	VEKEncryptionType int  `json:"vekEncryptionType"`
	EncryptedVEKBytes int  `json:"encryptedVEKBytes"`
	VKEKVersionBytes  int  `json:"vkekVersionBytes"`
	IVBytes           int  `json:"ivBytes"`
	HashType          int  `json:"hashType"`
	DiscardP          bool `json:"discardP"`
	SignatureType     int  `json:"signatureType"`
	HashPictures      int  `json:"hashPictures"`
}

type authentication struct {
	NAL   int `json:"nal"`
	Frame int `json:"frameNum"`
	Bytes int `json:"authDataBytes"`
}

type bits struct {
	data []byte
	pos  int
}

func (b *bits) read(n int) int {
	var v int
	for range n {
		if b.pos >= len(b.data)*8 {
			b.pos++
			return 0
		}
		v = v<<1 | int((b.data[b.pos/8]>>(7-b.pos%8))&1)
		b.pos++
	}
	return v
}

// Eight-bit length_minus1, followed by an opaque byte string.
func (b *bits) skipField() int {
	n := b.read(8) + 1
	b.pos += n * 8
	return n
}

func (b *bits) finish() error {
	left := len(b.data)*8 - b.pos
	if left < 0 {
		return errors.New("truncated security fields")
	}
	if left == 0 {
		return nil
	}
	// Accept only byte alignment padding or the RBSP stop bit and zeros.
	if left <= 8 {
		v := b.read(left)
		if v == 1<<(left-1) || (left < 8 && v == 0) {
			return nil
		}
	}
	return errors.New("unexpected trailing security data")
}

func (s *securityDetails) parse(typ byte, index int, rbsp []byte) error {
	const maxDetails = 256
	b := bits{data: rbsp}
	full := len(s.Parameters)+len(s.Authentication) >= maxDetails
	switch typ {
	case 9:
		p := parameters{NAL: index, Encryption: b.read(1) != 0, Authentication: b.read(1) != 0}
		if p.Encryption {
			p.EncryptionType = b.read(4)
			key, iv := b.read(1) != 0, b.read(1) != 0
			if key {
				p.VEKEncryptionType = b.read(4)
				p.EncryptedVEKBytes = b.skipField()
				p.VKEKVersionBytes = b.skipField()
			}
			if iv {
				p.IVBytes = b.skipField()
			}
		}
		if p.Authentication {
			p.HashType = b.read(2)
			p.DiscardP = b.read(1) != 0
			p.SignatureType = b.read(2)
			p.HashPictures = b.read(8) + 1
			b.pos += 19 * 8 // camera_idc
		}
		if p.EncryptedVEKBytes > 0 || p.Authentication {
			b.pos += 20 * 8 // camera_id
		}
		if !full {
			s.Parameters = append(s.Parameters, p)
		}
	case 10:
		a := authentication{NAL: index, Frame: b.read(8), Bytes: b.skipField()}
		if !full {
			s.Authentication = append(s.Authentication, a)
		}
	default:
		return nil
	}
	s.Truncated = full
	if err := b.finish(); err != nil {
		return fmt.Errorf("NAL %d (%s): %w", index, s.Layout, err)
	}
	return nil
}
