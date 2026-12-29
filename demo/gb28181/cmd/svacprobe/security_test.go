//go:build gb35114

package main

import (
	"bytes"
	"testing"
)

func TestSecurityLayout(t *testing.T) {
	// Encryption only, IV present, two opaque IV bytes, trailing stop bit.
	security := []byte{0, 0, 1, 0xe4, 0x85, 1, 0x66, 0x77, 0x80}
	slice := []byte{0, 0, 1, 0xcb, 0x80}
	auth := []byte{0, 0, 1, 0xa8, 0xfe, 1, 0x65, 0x66}
	sample := bytes.Join([][]byte{security, slice, auth}, nil)
	r, err := inspect(sample, nil, "nangbd")
	if err != nil || r.MediaVerified || len(r.Security.Parameters) != 1 || len(r.Security.Authentication) != 1 {
		t.Fatalf("security report %+v, %v", r, err)
	}
	p := r.Security.Parameters[0]
	a := r.Security.Authentication[0]
	if !p.Encryption || p.EncryptionType != 1 || p.Authentication || p.IVBytes != 2 ||
		p.EncryptedVEKBytes != 0 || a.NAL != 3 || a.Frame != 254 || a.Bytes != 2 {
		t.Fatalf("parameters %+v auth %+v", p, a)
	}
	for _, invalid := range [][]byte{
		{0xe4, 0x85, 255}, {0xe4, 0x86, 1}, {0xe4, 0x40}, {0xe4, 0x20, 1},
		{0xa8, 0x80}, {0xa8, 2, 1, 1}, {0xa8, 2, 0, 1, 2},
	} {
		es := bytes.Join([][]byte{slice, startCode, invalid}, nil)
		if _, err = inspect(es, nil, "nangbd"); err == nil {
			t.Errorf("accepted malformed security unit %x", invalid)
		}
	}
	if _, err = inspect(slice, nil, "unknown"); err == nil {
		t.Fatal("accepted unspecified layout")
	}
	r, err = inspect(append(bytes.Clone(slice), bytes.Repeat(auth, 300)...), nil, "nangbd")
	if err != nil || r.AuthenticationData != 300 || !r.Security.Truncated || len(r.Security.Authentication) != 256 {
		t.Fatal("unbounded security output or incorrect total")
	}
}
