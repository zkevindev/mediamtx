//go:build gb35114

package main

import (
	"bytes"
	"errors"
	"fmt"
)

var startCode = []byte{0, 0, 1}

type report struct {
	Security                  *securityDetails `json:"security,omitempty"`
	NALUnits                  int              `json:"nalUnits"`
	VideoSlices               int              `json:"videoSlices"`
	MarkedSlices              int              `json:"authenticationMarkedSlices"`
	EncryptedSlices           int              `json:"encryptionMarkedSlices"`
	Extensions                int              `json:"surveillanceExtensions"`
	SecurityParameters        int              `json:"securityParameterSets"`
	AuthenticationData        int              `json:"authenticationDataUnits"`
	EncryptedBeforeParameters int              `json:"encryptedSlicesBeforeParameters"`
	AuthDataBeforeParameters  int              `json:"authDataBeforeParameters"`
	DetachedSignatureMatched  bool             `json:"detachedSignatureMatched,omitempty"`
	EmbeddedSignaturesMatched int              `json:"embeddedSignaturesMatched,omitempty"`
	LabPlaintextMatched       bool             `json:"labPlaintextMatched,omitempty"`
	MediaVerified             bool             `json:"mediaVerified"`
}

// Remove emulation-prevention bytes in place after splitting the byte stream.
func unescape(b []byte) ([]byte, error) {
	out := b[:0]
	zeros := 0
	for i, v := range b {
		if zeros == 2 {
			if v < 3 {
				return nil, errors.New("unescaped start-code sequence")
			}
			if v == 3 {
				if i+1 == len(b) || b[i+1] > 3 {
					return nil, errors.New("invalid emulation-prevention byte")
				}
				zeros = 0
				continue
			}
		}
		out = append(out, v)
		if v == 0 {
			zeros++
		} else {
			zeros = 0
		}
	}
	return out, nil
}

// Probe the SVAC 2.0 byte-stream header, not the codec payload. For the
// optional detached test vector, the caller supplies exactly one group of
// NAL units in decoding order. No picture boundaries are inferred here.
func inspect(es []byte, check *verifier, layout string) (report, error) {
	var r report
	if layout != "" {
		if layout != "nangbd" {
			return r, errors.New("unknown security layout")
		}
		r.Security = &securityDetails{Layout: layout}
	}
	leading, es, found := bytes.Cut(es, startCode)
	if !found || len(bytes.Trim(leading, "\x00")) != 0 {
		return r, errors.New("expected SVAC byte-stream start code")
	}
	for {
		nal, rest, more := bytes.Cut(es, startCode)
		nal = bytes.TrimRight(nal, "\x00")
		r.NALUnits++
		if len(nal) < 2 || nal[0]&0x80 == 0 {
			return r, fmt.Errorf("NAL %d: incomplete unit or wrong SVAC version", r.NALUnits)
		}
		// version (1), nal_ref_idc (1), nal_unit_type (4),
		// encryption_idc (1), authentication_idc (1).
		typ := (nal[0] >> 2) & 15
		encrypted, marked := nal[0]&2 != 0, nal[0]&1 != 0
		switch typ {
		case 1, 2, 3, 4:
			r.VideoSlices++
			if marked {
				r.MarkedSlices++
			}
			if encrypted {
				r.EncryptedSlices++
				if r.SecurityParameters == 0 {
					r.EncryptedBeforeParameters++
				}
			}
		case 5:
			r.Extensions++
		case 7, 8, 15: // sequence, picture and enhancement-layer picture parameter sets
		case 9:
			r.SecurityParameters++
		case 10:
			r.AuthenticationData++
			if r.SecurityParameters == 0 {
				r.AuthDataBeforeParameters++
			}
		case 6, 11: // supplemental information and end of stream
		default:
			return r, fmt.Errorf("NAL %d: unsupported SVAC video unit type %d", r.NALUnits, typ)
		}

		rbsp, err := unescape(nal[1:])
		if err != nil {
			return r, fmt.Errorf("NAL %d: %w", r.NALUnits, err)
		}
		if r.Security != nil {
			if err = r.Security.parse(typ, r.NALUnits, rbsp); err != nil {
				return r, err
			}
		}
		if check != nil && check.embedded {
			if err = check.embeddedUnit(r.Security, typ, encrypted, marked, rbsp); err != nil {
				return r, fmt.Errorf("NAL %d: %w", r.NALUnits, err)
			}
		}
		if check != nil && marked {
			if typ == 10 || typ == 11 {
				return r, errors.New("unexpected marked authentication or end unit")
			}
			check.digest.Write(nal[:1])
			check.digest.Write(rbsp)
		}
		if !more {
			break
		}
		es = rest
	}
	if r.VideoSlices == 0 {
		return r, errors.New("no SVAC video slices")
	}
	if check != nil && r.MarkedSlices != r.VideoSlices {
		return r, errors.New("signature check requires all video slices to be marked for authentication")
	}
	return r, nil
}
