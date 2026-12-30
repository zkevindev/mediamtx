//go:build gb35114

package main

import (
	"bytes"
	"crypto/ecdsa"
	"encoding/base64"
	"errors"
	"hash"

	"github.com/emmansun/gmsm/sm2"
)

type verifier struct {
	key      *ecdsa.PublicKey
	digest   hash.Hash
	embedded bool

	params         *parameters
	hasSlice       bool
	encryptedSlice []byte
}

func (v *verifier) matches(encoded []byte) bool {
	sig, err := base64.StdEncoding.Strict().DecodeString(string(encoded))
	return err == nil && sm2.VerifyASN1WithSM2(v.key, nil, v.digest.Sum(nil), sig)
}

// A lab group is exactly one parameter set, optional signed extensions,
// one signed slice and an immediately following non-spatial signature.
// Never guess picture boundaries, match delayed signatures or trust frameNum.
func (v *verifier) embeddedUnit(s *securityDetails, typ byte, encrypted, marked bool, rbsp []byte) error {
	if s == nil || s.Truncated {
		return errors.New("embedded check requires a complete nangbd layout (at most 128 groups)")
	}
	switch typ {
	case 9:
		if v.params != nil || encrypted {
			return errors.New("expected a new clear security parameter set")
		}
		p := &s.Parameters[len(s.Parameters)-1]
		if !p.Authentication || p.HashType != 0 || p.SignatureType != 0 || p.HashPictures != 1 || p.DiscardP {
			return errors.New("expected single-picture SM3/SM2 parameters without P-picture exclusion")
		}
		v.params = p
	case 5:
		if v.params == nil || v.hasSlice || !marked {
			return errors.New("expected a signed extension before the slice")
		}
	case 1, 2, 3, 4:
		if v.params == nil || v.hasSlice || !marked || encrypted != v.params.Encryption {
			return errors.New("expected one signed slice matching the security parameters")
		}
		v.hasSlice = true
		if encrypted {
			v.encryptedSlice = rbsp
		}
	case 10:
		if !v.hasSlice || marked || encrypted {
			return errors.New("expected unmarked authentication data immediately after the slice")
		}
		// securityDetails.parse already checked both length and RBSP padding.
		n := s.Authentication[len(s.Authentication)-1].Bytes
		encoded := rbsp[2 : 2+n]
		if bytes.ContainsAny(encoded, "\r\n") || !v.matches(encoded) {
			return errors.New("embedded SM2 signature mismatch or invalid Base64 DER")
		}
		v.digest.Reset()
		v.params, v.hasSlice = nil, false
	default:
		return errors.New("unsupported unit in embedded signature group")
	}
	return nil
}
